// Command spike-s16 runs spike S16 (ADR 0051) against a running Ícaro
// daemon: does each agent CLI resume a bot's conversation by id from the
// bot's kept home layer after its container was stopped and started,
// after a daemon upgrade, and after `icaro login` re-seeded the profile?
// It also lists the files each CLI keeps in the bot's layer, so the
// credential files `icaro bot reset-login` removes can be checked per CLI.
//
// Run it on the machine the daemon runs on, with each profile signed in
// (`icaro login <profile>`) and listed in bots.profiles. The daemon must
// run from a binary, not as the login service, which would start the old
// binary again when the upgrade case stops it:
//
//	go build -o /tmp/icaro-next ./cmd/icaro   # the version to upgrade to
//	go run ./hack/spike-s16 -profiles claude,codex -upgrade /tmp/icaro-next -out s16.json
//
// For each profile it creates a bot named s16-<profile>-<random>, teaches
// it a word on the bot's main thread and asks for the word back after
// each case, in the same conversation:
//
//   - same-container: the next turn, in the running container;
//   - container-restart: after `icaro session stop` stops the container;
//   - daemon-upgrade: after the daemon stops and the -upgrade binary
//     starts (without -upgrade, the same binary: a restart only);
//   - re-seed: after `icaro login <profile>` runs in this terminal (sign
//     in again when it asks). A turn that reports an expired login gets
//     `icaro bot reset-login` and one more try, which the case notes;
//   - reset-login: after `icaro bot reset-login` removes the catalog's
//     credential files from the layer, so the profile's login shows
//     through.
//
// A case passes when the turn completes, its reply names the word, and
// the thread kept its conversation id. The report lists the layer's files
// that differ from the seed (paths and sizes, never contents), marking
// the catalog's credential files and the names that look like
// credentials, for a person to check the catalog against. It exits 1 if
// a case failed.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"icaro/internal/apiclient"
	"icaro/internal/clientconfig"
	"icaro/internal/config"
	"icaro/internal/creds"
	"icaro/internal/paths"
)

// Report is the JSON the spike writes.
type Report struct {
	Started        time.Time       `json:"started"`
	Icaro          string          `json:"icaro"`
	IcaroVersion   string          `json:"icaro_version"`
	Upgrade        string          `json:"upgrade"`
	UpgradeVersion string          `json:"upgrade_version"`
	Profiles       []ProfileReport `json:"profiles"`
}

// ProfileReport is one profile's bot through every case.
type ProfileReport struct {
	Profile      string `json:"profile"`
	Agent        string `json:"agent"`
	Bot          string `json:"bot"`
	BotID        string `json:"bot_id,omitempty"`
	Word         string `json:"word"`
	Home         string `json:"home,omitempty"`
	Conversation string `json:"conversation,omitempty"`
	// Credentials are the files the agent catalog lists for reset-login.
	Credentials []string    `json:"credentials"`
	Cases       []Case      `json:"cases"`
	Layer       []LayerFile `json:"layer,omitempty"`
	Error       string      `json:"error,omitempty"`
	Pass        bool        `json:"pass"`
}

// Case is one turn of the spike and how it went.
type Case struct {
	Name         string  `json:"name"`
	Pass         bool    `json:"pass"`
	Skipped      bool    `json:"skipped,omitempty"`
	Status       string  `json:"status,omitempty"`
	Error        string  `json:"error,omitempty"`
	Reply        string  `json:"reply,omitempty"`
	Conversation string  `json:"conversation,omitempty"`
	Seconds      float64 `json:"seconds"`
	Note         string  `json:"note,omitempty"`
}

// LayerFile is a file the bot's layer holds over the profile's seed.
type LayerFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	// Removed is an overlay whiteout: the layer hides the seed's file.
	Removed bool `json:"removed,omitempty"`
	// Credential is a file the catalog removes on reset-login.
	Credential bool `json:"credential,omitempty"`
	// Suspect is a name that looks like a credential the catalog does
	// not list.
	Suspect bool `json:"suspect,omitempty"`
}

// words are what the bots are asked to remember: plain, unlikely to be
// guessed, and one token each.
var words = []string{"kumquat", "quince", "tamarind", "loquat", "persimmon", "rambutan", "mangosteen", "feijoa"}

func main() {
	var (
		bin      = flag.String("icaro", "icaro", "icaro binary that runs every command")
		upgrade  = flag.String("upgrade", "", "icaro binary the daemon is upgraded to (default: -icaro, which only restarts it)")
		profiles = flag.String("profiles", "", "comma-separated profiles to test, each listed in bots.profiles")
		out      = flag.String("out", "s16.json", "report file")
		reseed   = flag.Bool("reseed", true, "run the re-seed case (icaro login in this terminal)")
		keep     = flag.Bool("keep", false, "keep the bots afterwards")
		timeout  = flag.Duration("turn-timeout", 10*time.Minute, "how long one turn may take")
	)
	flag.Parse()
	if *profiles == "" {
		fail(errors.New("-profiles is required"))
	}
	if *upgrade == "" {
		*upgrade = *bin
	}
	s, err := newSpike(*bin, *upgrade, *timeout)
	if err != nil {
		fail(err)
	}
	rep := Report{Started: time.Now().UTC(), Icaro: *bin, Upgrade: *upgrade,
		IcaroVersion: s.version(*bin), UpgradeVersion: s.version(*upgrade)}
	pass := true
	for _, p := range strings.Split(*profiles, ",") {
		pr := s.profile(strings.TrimSpace(p), *reseed, *keep)
		pass = pass && pr.Pass
		rep.Profiles = append(rep.Profiles, pr)
		// Each profile writes the report, so an interrupted spike keeps
		// what it found.
		if err := writeReport(*out, rep); err != nil {
			fail(err)
		}
	}
	printReport(os.Stdout, rep)
	fmt.Printf("report: %s\n", *out)
	if !pass {
		os.Exit(1)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "spike-s16:", err)
	os.Exit(2)
}

// spike drives one daemon through the icaro CLI.
type spike struct {
	bin, upgrade string
	timeout      time.Duration
	cfg          *config.Config
	layout       paths.Layout
}

func newSpike(bin, upgrade string, timeout time.Duration) (*spike, error) {
	client, err := clientconfig.Load("")
	if err != nil {
		return nil, err
	}
	if client.Remote() {
		return nil, errors.New("daemon.url names a remote daemon; run the spike on the daemon's machine")
	}
	cfg, err := config.Load("")
	if err != nil {
		return nil, err
	}
	return &spike{bin: bin, upgrade: upgrade, timeout: timeout, cfg: cfg, layout: cfg.Layout()}, nil
}

// profile runs every case for one profile.
func (s *spike) profile(name string, reseed, keep bool) (pr ProfileReport) {
	pr = ProfileReport{Profile: name, Word: words[randInt(len(words))], Bot: "s16-" + slug(name) + "-" + randHex(3)}
	defer func() { pr.Pass = pr.Error == "" && allPass(pr.Cases) }()
	prof, ok := s.cfg.Profiles[name]
	if !ok {
		pr.Error = "no profile " + name
		return pr
	}
	pr.Agent = prof.Agent
	agent, err := creds.LookupAgent(prof.Agent)
	if err != nil {
		pr.Error = err.Error()
		return pr
	}
	pr.Credentials = agent.Credentials()
	if _, err := s.icaro("bot", "create", pr.Bot, "--profile", name,
		"--instructions", "You are a test bot for Ícaro's spike S16. Answer in one short line."); err != nil {
		pr.Error = err.Error()
		return pr
	}
	if !keep {
		defer func() {
			if _, err := s.icaro("bot", "rm", pr.Bot, "--yes"); err != nil && pr.Error == "" {
				pr.Error = "remove the bot: " + err.Error()
			}
		}()
	}
	var bot apiclient.Bot
	if err := s.icaroJSON(&bot, "bot", "show", pr.Bot, "--json"); err != nil {
		pr.Error = err.Error()
		return pr
	}
	pr.BotID = bot.ID

	first := s.turn("first-turn", pr.Bot, "Remember the word "+pr.Word+". Reply with one word: Noted.", "")
	pr.Cases = append(pr.Cases, first)
	pr.Conversation = first.Conversation
	if !first.Pass {
		return pr
	}
	// With the home layer made, say which form it took.
	pr.Home = "overlay"
	if _, err := os.Stat(filepath.Join(s.layout.Bot(bot.ID), "home", "home")); err == nil {
		pr.Home = "copy"
	}
	recall := func(name string) Case {
		c := s.turn(name, pr.Bot, "Which word did I ask you to remember? Reply with that word only.", pr.Word)
		if c.Pass && c.Conversation != pr.Conversation {
			c.Pass, c.Note = false, "a new conversation: "+c.Conversation
		}
		return c
	}
	pr.Cases = append(pr.Cases, recall("same-container"))

	if err := s.stopBot(bot.ID); err != nil {
		pr.Cases = append(pr.Cases, Case{Name: "container-restart", Error: err.Error()})
	} else {
		pr.Cases = append(pr.Cases, recall("container-restart"))
	}

	if err := s.restartDaemon(); err != nil {
		pr.Cases = append(pr.Cases, Case{Name: "daemon-upgrade", Error: err.Error()})
		return pr
	}
	c := recall("daemon-upgrade")
	if s.upgrade == s.bin {
		c.Note = strings.TrimSpace(c.Note + " the same binary: a restart, not an upgrade")
	}
	pr.Cases = append(pr.Cases, c)

	if !reseed {
		pr.Cases = append(pr.Cases, Case{Name: "re-seed", Pass: true, Skipped: true})
	} else {
		pr.Cases = append(pr.Cases, s.reseed(pr.Bot, bot.ID, name, recall))
	}

	if _, err := s.icaro("bot", "reset-login", pr.Bot, "--yes"); err != nil {
		pr.Cases = append(pr.Cases, Case{Name: "reset-login", Error: err.Error()})
	} else {
		pr.Cases = append(pr.Cases, recall("reset-login"))
	}

	layer, err := s.layer(bot.ID, name, pr.Credentials)
	if err != nil {
		pr.Error = "list the layer: " + err.Error()
	}
	pr.Layer = layer
	return pr
}

// reseed stops the bot, runs `icaro login` in this terminal, and asks for
// the word back. A turn that reports an expired login, as a bot whose
// layer kept the old login's token would, gets reset-login and one more
// try.
func (s *spike) reseed(bot, botID, profile string, recall func(string) Case) Case {
	if err := s.stopBot(botID); err != nil {
		return Case{Name: "re-seed", Error: err.Error()}
	}
	fmt.Fprintf(os.Stderr, "\nspike-s16: signing profile %s in again; follow the agent's login.\n", profile)
	cmd := exec.Command(s.bin, "login", profile) //nolint:gosec // the operator's own binary and profile
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return Case{Name: "re-seed", Error: "icaro login: " + err.Error()}
	}
	c := recall("re-seed")
	if c.Pass || !strings.Contains(c.Error, "reset-login") {
		return c
	}
	if _, err := s.icaro("bot", "reset-login", bot, "--yes"); err != nil {
		c.Note = "reset-login: " + err.Error()
		return c
	}
	again := recall("re-seed")
	again.Note = strings.TrimSpace("needed reset-login after: " + c.Error + " " + again.Note)
	again.Seconds += c.Seconds
	return again
}

// turn sends text to the bot's main thread and waits for the reply. It
// passes when the delivery completes and, when want is set, the reply
// names it.
func (s *spike) turn(name, bot, text, want string) Case {
	c := Case{Name: name}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	stdout, stderr, err := s.run(ctx, s.bin, "bot", "send", bot, text, "--wait", "--json")
	c.Seconds = time.Since(start).Round(time.Millisecond).Seconds()
	var d apiclient.BotDelivery
	if jerr := json.Unmarshal(stdout, &d); jerr != nil {
		c.Error = strings.TrimSpace(firstNonEmpty(string(stderr), fmt.Sprint(err), jerr.Error()))
		return c
	}
	c.Status, c.Error = d.Status, d.Error
	if d.Reply != nil {
		c.Reply = strings.TrimSpace(d.Reply.Body)
	}
	var threads []apiclient.BotThread
	if err := s.icaroJSON(&threads, "bot", "threads", bot, "--json"); err == nil {
		for _, th := range threads {
			if th.Kind == "main" {
				c.Conversation = th.ConversationID
			}
		}
	}
	c.Pass = d.Status == apiclient.DeliveryCompleted && strings.Contains(strings.ToLower(c.Reply), strings.ToLower(want))
	if !c.Pass && c.Error == "" && d.Status == apiclient.DeliveryCompleted {
		c.Error = "the reply does not name " + want
	}
	return c
}

// stopBot stops the bot's container through its session, as an idle-out
// does, and waits until the session says so.
func (s *spike) stopBot(botID string) error {
	var sessions []apiclient.Session
	if err := s.icaroJSON(&sessions, "session", "list", "--kind", "bot", "--json"); err != nil {
		return err
	}
	for _, se := range sessions {
		if se.BotID != botID || se.Status == "stopped" {
			continue
		}
		if _, err := s.icaro("session", "stop", se.ID); err != nil {
			return err
		}
	}
	return nil
}

// restartDaemon stops the daemon and starts the upgrade binary in its
// place. No icaro command runs in between: one would start the old
// binary again.
func (s *spike) restartDaemon() error {
	raw, err := os.ReadFile(s.layout.PID())
	if err != nil {
		return fmt.Errorf("read the daemon's pid: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		return fmt.Errorf("the pid file holds %q", raw)
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop the daemon: %w", err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			return fmt.Errorf("the daemon (pid %d) did not stop in 60s", pid)
		}
		time.Sleep(200 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, stderr, err := s.run(ctx, s.upgrade, "serve", "--background"); err != nil {
		return fmt.Errorf("start %s: %v: %s", s.upgrade, err, stderr)
	}
	return nil
}

// layer lists what the bot's layer holds over the seed: on an overlay,
// everything in its upper directory; on a copy, the files that are not
// the seed's.
func (s *spike) layer(botID, profile string, credentials []string) ([]LayerFile, error) {
	dir := filepath.Join(s.layout.Bot(botID), "home")
	seed := s.layout.Home(profile)
	upper := filepath.Join(dir, "upper")
	isCopy := false
	if _, err := os.Stat(upper); err != nil {
		upper, isCopy = filepath.Join(dir, "home"), true
	}
	cred := map[string]bool{}
	for _, c := range credentials {
		cred[filepath.ToSlash(c)] = true
	}
	var out []LayerFile
	err := filepath.WalkDir(upper, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(upper, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		f := LayerFile{Path: rel, Size: info.Size(), Credential: cred[rel], Suspect: !cred[rel] && looksSecret(rel)}
		switch {
		case info.Mode()&fs.ModeCharDevice != 0:
			f.Removed, f.Size = true, 0
		case !info.Mode().IsRegular():
			return nil
		case isCopy && sameFile(p, filepath.Join(seed, filepath.FromSlash(rel))):
			return nil
		}
		out = append(out, f)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

// looksSecret reports a file name that may hold a login.
func looksSecret(rel string) bool {
	low := strings.ToLower(rel)
	for _, s := range []string{"cred", "auth", "token", "oauth", "secret", "session", "key", "login", "account"} {
		if strings.Contains(filepath.Base(low), s) {
			return true
		}
	}
	return false
}

// sameFile reports whether two regular files have the same contents.
func sameFile(a, b string) bool {
	ha, err := hashFile(a)
	if err != nil {
		return false
	}
	hb, err := hashFile(b)
	return err == nil && ha == hb
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // the operator's own home
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// icaro runs an icaro command and returns its output, or an error with
// it.
func (s *spike) icaro(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	stdout, stderr, err := s.run(ctx, s.bin, args...)
	if err != nil {
		return "", fmt.Errorf("icaro %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(stderr)+string(stdout)))
	}
	return string(stdout), nil
}

func (s *spike) icaroJSON(v any, args ...string) error {
	out, err := s.icaro(args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("icaro %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func (s *spike) run(ctx context.Context, bin string, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // the operator's own binary
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.Bytes(), e.Bytes(), err
}

func (s *spike) version(bin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, _, err := s.run(ctx, bin, "version")
	if err != nil {
		return "unknown: " + err.Error()
	}
	return strings.TrimSpace(string(out))
}

func writeReport(path string, rep Report) error {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// printReport writes a table of the cases and the layer's credential
// files.
func printReport(w io.Writer, rep Report) {
	fmt.Fprintf(w, "\nicaro %s, upgraded to %s\n", rep.IcaroVersion, rep.UpgradeVersion)
	for _, p := range rep.Profiles {
		verdict := "PASS"
		if !p.Pass {
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "\n%s  profile %s (%s), bot %s, home %s, word %q, conversation %s\n",
			verdict, p.Profile, p.Agent, p.Bot, orDash(p.Home), p.Word, orDash(p.Conversation))
		if p.Error != "" {
			fmt.Fprintf(w, "  error: %s\n", p.Error)
		}
		for _, c := range p.Cases {
			mark := "ok  "
			switch {
			case c.Skipped:
				mark = "skip"
			case !c.Pass:
				mark = "FAIL"
			}
			fmt.Fprintf(w, "  %s %-18s %6.1fs  %s\n", mark, c.Name, c.Seconds, clip(firstNonEmpty(c.Error, c.Reply), 100))
			if c.Note != "" {
				fmt.Fprintf(w, "       %s\n", c.Note)
			}
		}
		fmt.Fprintf(w, "  the catalog's credential files: %s\n", strings.Join(p.Credentials, ", "))
		var others int
		for _, f := range p.Layer {
			switch {
			case f.Credential:
				fmt.Fprintf(w, "    in the layer, credential: %s%s\n", f.Path, removed(f))
			case f.Suspect:
				fmt.Fprintf(w, "    in the layer, check: %s%s\n", f.Path, removed(f))
			default:
				others++
			}
		}
		fmt.Fprintf(w, "    and %d other files in the layer (all in the report)\n", others)
	}
}

func removed(f LayerFile) string {
	if f.Removed {
		return " (removed)"
	}
	return fmt.Sprintf(" (%d bytes)", f.Size)
}

func allPass(cs []Case) bool {
	for _, c := range cs {
		if !c.Pass {
			return false
		}
	}
	return len(cs) > 0
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" && s != "<nil>" {
			return s
		}
	}
	return ""
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// slug keeps a profile name within a bot name's characters.
func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randInt(n int) int {
	b := make([]byte, 1)
	_, _ = rand.Read(b)
	return int(b[0]) % n
}
