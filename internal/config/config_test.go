package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"icaro/internal/clientconfig"
)

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("ICARO_HOME", home)
	t.Setenv("ICARO_CONFIG", "")
	return home
}

func TestLoadDefaultsAndEnvOverride(t *testing.T) {
	home := isolate(t)
	t.Setenv("ICARO_DATABASE__DRIVER", "postgres")
	t.Setenv("ICARO_DATABASE__DSN", "postgres://x")
	t.Setenv("ICARO_WORKFLOWS__CONCURRENCY", "7")

	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Home != home {
		t.Fatalf("home = %s", cfg.Home)
	}
	if cfg.Database.Driver != "postgres" || cfg.Database.DSN != "postgres://x" {
		t.Fatalf("env override not applied: %+v", cfg.Database)
	}
	if cfg.Workflows.Concurrency != 7 || cfg.Limits.Timeout != 30*time.Minute {
		t.Fatalf("workflows=%+v limits=%+v", cfg.Workflows, cfg.Limits)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles["claude"].Egress) == 0 {
		t.Fatal("claude profile must ship an egress allowlist")
	}
	// Shared ingest services anyone can send data to stay off the
	// default allowlists.
	for name, p := range DefaultProfiles() {
		if slices.Contains(p.Egress, "sentry.io") {
			t.Errorf("profile %s allows sentry.io by default", name)
		}
	}
}

func TestLoadFileFromHome(t *testing.T) {
	home := isolate(t)
	if err := os.MkdirAll(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "version: 1\ndaemon:\n  listen: 127.0.0.1:1\nprofiles:\n  claude:\n    egress: [api.anthropic.com]\n  web:\n    egress: ['*.npmjs.org']\n"
	if err := os.WriteFile(filepath.Join(home, "config", "icaro.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Daemon.Listen != "127.0.0.1:1" {
		t.Fatalf("file not applied: %+v", cfg.Daemon)
	}
	if got := cfg.Profiles["claude"]; got.Agent != "claude" || len(got.Egress) != 1 || got.Image == "" {
		t.Fatalf("profile merge: %+v", got)
	}
	if cfg.Profiles["web"].Image != DefaultAgentImage {
		t.Fatal("new profile gets the default image")
	}
	if cfg.SQLitePath() != filepath.Join(home, "config", "icaro.db") {
		t.Fatalf("sqlite path = %s", cfg.SQLitePath())
	}
}

// The client's keys are not the daemon's: a file or environment that sets
// them loads, and the daemon's settings do not carry them.
func TestClientKeysAreNotTheDaemons(t *testing.T) {
	home := isolate(t)
	p := filepath.Join(home, "icaro.yaml")
	if err := os.WriteFile(p, []byte("version: 1\ndaemon:\n  url: http://127.0.0.1:1\n  listen: 127.0.0.1:2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_DAEMON__TOKEN", "t")
	cfg, err := Load(p)
	if err != nil || cfg.Daemon.Listen != "127.0.0.1:2" {
		t.Fatalf("%+v %v", cfg, err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if CurrentVersion != clientconfig.CurrentVersion {
		t.Fatal("one schema version")
	}
}

func TestValidate(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Version = 99
	cfg.Profiles["bad name"] = ProfileConfig{}
	cfg.Profiles["noegress"] = ProfileConfig{}
	cfg.Profiles["url"] = ProfileConfig{Egress: []string{"https://x"}}
	cfg.Profiles["noprivatehost"] = ProfileConfig{Egress: []string{"private:"}}
	cfg.Profiles["badport"] = ProfileConfig{Egress: []string{"registry.lan:0", "git.example:ssh"}}
	cfg.Profiles["star"] = ProfileConfig{Egress: []string{"*"}}
	cfg.Profiles["lan"] = ProfileConfig{Egress: []string{"api.anthropic.com", "private:registry.lan", "private:*.corp.example", "private:10.0.0.5",
		"private:registry.lan:5000", "alt.example:8443", "[2606:4700::1111]:443", "Private:[FD00::1]"}}
	cfg.Profiles["inj"] = ProfileConfig{Egress: []string{}, Inject: map[string]string{"gemini": "k", "openai": "bad name", "anthropic": "ok-key"}}
	cfg.Sessions.DefaultProfile = "nope"
	cfg.Database.Driver = "mysql"
	cfg.Profiles["desk"] = ProfileConfig{Agent: "claude", Egress: []string{}, Desktop: &DesktopConfig{Enabled: true}}
	cfg.Bots.Profiles = []string{"claude", "claude", "missing", "inj", "desk"}
	cfg.Bots.MaxActive, cfg.Bots.IdleTimeout, cfg.Bots.MaxThreads, cfg.Bots.TurnTimeout, cfg.Bots.ThreadIdleClose = 0, 0, 0, 0, 0
	cfg.Bots.MaxDelegationDepth, cfg.Bots.MaxDeliveriesPerRoot = 0, 1
	err = cfg.Validate()
	for _, want := range []string{"version 99", "bad name", "noegress.egress is mandatory", "hostname", "default_profile", "mysql",
		`noprivatehost.egress: "private:"`, `badport.egress: "registry.lan:0"`, `badport.egress: "git.example:ssh"`, `star.egress: "*" (any public host) is accepted only in computers.profiles`, ":port",
		"inj.inject: unknown provider \"gemini\"", "inj.inject.openai: \"bad name\" is not a secret name",
		`bots.profiles: "claude" is listed twice`, `bots.profiles: "missing" is not a profile`, `bots.profiles: profile "inj" runs agent ""; bots need claude or codex`,
		`bots.profiles: profile "desk" has a desktop`, "bots.max_active must be >= 1", "bots.idle_timeout must be > 0",
		"bots.max_threads must be >= 1", "bots.turn_timeout must be > 0", "bots.thread_idle_close must be > 0",
		"bots.max_delegation_depth must be >= 1", "bots.max_deliveries_per_root must be >= 2"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "profiles.lan.") {
		t.Fatalf("private: and host:port entries are valid egress entries: %v", err)
	}
}

// TestLoadInject: profiles.<name>.inject loads from the file and from the
// environment, and a valid block passes validation.
func TestLoadInject(t *testing.T) {
	home := isolate(t)
	if err := os.MkdirAll(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := "version: 1\nprofiles:\n  claude:\n    inject:\n      anthropic: anthropic-key\n"
	if err := os.WriteFile(filepath.Join(home, "config", "icaro.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_PROFILES__CODEX__INJECT__OPENAI", "openai-key")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Profiles["claude"]; got.Inject["anthropic"] != "anthropic-key" || got.Agent != "claude" || len(got.Egress) == 0 {
		t.Fatalf("%+v", got)
	}
	if got := cfg.Profiles["codex"].Inject["openai"]; got != "openai-key" {
		t.Fatalf("env inject: %q", got)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if cfg.Profiles["shell"].Inject != nil {
		t.Fatal("profiles without inject keep ADR 0005 behaviour")
	}
}

func TestExplicitMissingFile(t *testing.T) {
	isolate(t)
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml")); err == nil {
		t.Fatal("missing explicit config must fail")
	}
}

func TestValidateRanges(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Version = 0
	cfg.Home = ""
	cfg.Database.Driver = "postgres"
	cfg.Database.DSN = ""
	cfg.Daemon.UIListen = "0.0.0.0:8787"
	cfg.Workflows.Concurrency = 0
	cfg.Workflows.MaxRuns = -1
	cfg.Workflows.RunParallelism = -2
	cfg.Limits.Timeout = 0
	cfg.Sessions.MaxActive = -1
	cfg.Workflows.Profile = "ghost"
	cfg.Vault.AuditRetention = -time.Hour
	err = cfg.Validate()
	for _, want := range []string{"vault.audit_retention", "version 0", "home is required", "database.dsn is required", "daemon.ui_listen", "workflows.concurrency", "workflows.max_runs", "workflows.run_parallelism", "limits.timeout", "sessions.max_active", `workflows.profile "ghost"`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
}

// TestValidateRemoteListen is the regression test for daemon.listen
// accepting any address with plain HTTP (MVP cut 2).
func TestValidateRemoteListen(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"0.0.0.0:8787", ":8787", "10.0.0.1:80"} {
		cfg.Daemon.Listen, cfg.Daemon.AllowRemote = addr, false
		if !cfg.Daemon.RemoteListen() {
			t.Errorf("%s: not remote", addr)
		}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "daemon.allow_remote") {
			t.Errorf("%s accepted without allow_remote: %v", addr, err)
		}
		cfg.Daemon.AllowRemote = true
		if err := cfg.Validate(); err != nil {
			t.Errorf("%s with allow_remote: %v", addr, err)
		}
	}
	for _, addr := range []string{"", "127.0.0.1:8787", "localhost:0"} {
		cfg.Daemon.Listen, cfg.Daemon.AllowRemote = addr, false
		if cfg.Daemon.RemoteListen() || cfg.Validate() != nil {
			t.Errorf("%s: refused: %v", addr, cfg.Validate())
		}
	}
}

func TestIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8787": true,
		"[::1]:8787":     true,
		"localhost:1":    true,
		"0.0.0.0:8787":   false,
		"10.0.0.1:80":    false,
		"example.com:80": false,
		"127.0.0.1":      false, // no port
	} {
		if got := isLoopback(addr); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

func TestPathsAndConfigFile(t *testing.T) {
	home := isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogsDir() != cfg.Layout().Logs() || !strings.HasPrefix(cfg.LogsDir(), home) {
		t.Fatalf("logs dir: %s", cfg.LogsDir())
	}
	cfg.Database.DSN = "/srv/icaro.db"
	if cfg.SQLitePath() != "/srv/icaro.db" {
		t.Fatal("an explicit sqlite DSN wins")
	}

	// ICARO_CONFIG names the file; a missing one is an error.
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("workflows:\n  concurrency: 3\n  max_runs: 2\n  run_parallelism: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_CONFIG", p)
	cfg, err = Load("")
	if err != nil || cfg.Workflows.Concurrency != 3 || cfg.Workflows.MaxRuns != 2 || cfg.Workflows.RunParallelism != 1 {
		t.Fatalf("ICARO_CONFIG: %v %+v", err, cfg)
	}
	t.Setenv("ICARO_CONFIG", p+".missing")
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "ICARO_CONFIG") {
		t.Fatalf("missing ICARO_CONFIG: %v", err)
	}

	// A malformed file names itself in the error.
	if err := os.WriteFile(p, []byte("workflows: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("bad yaml: %v", err)
	}
	// A value of the wrong type fails to unmarshal.
	if err := os.WriteFile(p, []byte("workflows:\n  concurrency: lots\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("non-numeric concurrency must fail")
	}
}

// Every layer is typed by the field it lands in: an environment value
// that looks like a number stays a string where the field is a string,
// and a file overrides one key of a map without dropping the defaults.
func TestLoadTypesEveryLayer(t *testing.T) {
	home := isolate(t)
	p := filepath.Join(home, "icaro.yaml")
	if err := os.WriteFile(p, []byte("version: 1\nlimits:\n  cpus: 1.5\npreviews:\n  debounce: 750ms\nprofiles:\n  claude:\n    runtime: runsc\n  codex:\n    egress: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICARO_DAEMON__PUBLIC_URL", "12345")
	t.Setenv("ICARO_PREVIEWS__ENABLED", "false")
	t.Setenv("ICARO_WEBHOOKS__MAX_SKEW", "90s")
	t.Setenv("ICARO_USAGE__DAILY_LIMIT_USD", "2.5")
	t.Setenv("ICARO_MEMORY__PREAMBLE", "a: b # not a comment")
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Daemon.PublicURL != "12345" || cfg.Previews.Enabled || cfg.Webhooks.MaxSkew != 90*time.Second || cfg.Usage.DailyLimit != 2.5 {
		t.Fatalf("env: %+v %+v %+v %+v", cfg.Daemon, cfg.Previews, cfg.Webhooks, cfg.Usage)
	}
	if cfg.Memory.Preamble != "a: b # not a comment" {
		t.Fatalf("a value with YAML syntax stays a string: %q", cfg.Memory.Preamble)
	}
	if cfg.Limits.CPUs != 1.5 || cfg.Limits.MemoryMB != 2048 || cfg.Previews.Debounce != 750*time.Millisecond || cfg.Previews.HTTPPort != 8780 {
		t.Fatalf("file over defaults: %+v %+v", cfg.Limits, cfg.Previews)
	}
	claude := cfg.Profiles["claude"]
	if claude.Runtime != "runsc" || claude.Agent != "claude" || len(claude.Egress) == 0 {
		t.Fatalf("a profile set in the file keeps its defaults: %+v", claude)
	}
	if codex := cfg.Profiles["codex"]; codex.Egress == nil || len(codex.Egress) != 0 {
		t.Fatalf("an explicit empty allowlist denies all, not the default list: %#v", codex.Egress)
	}

	t.Setenv("ICARO_WORKFLOWS__CONCURRENCY", "many")
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "many") {
		t.Fatalf("a mistyped value is an error naming it: %v", err)
	}
}

func TestAssistantConfig(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Assistant.MaxActive != 2 || cfg.Assistant.IdleTimeout != 15*time.Minute || cfg.Assistant.TurnTimeout != 10*time.Minute || cfg.Assistant.ApprovalTimeout != 5*time.Minute {
		t.Fatalf("defaults %+v", cfg.Assistant)
	}
	if cfg.Bots.MaxActive != 2 || cfg.Bots.IdleTimeout != 15*time.Minute || cfg.Bots.MaxThreads != 2 || cfg.Bots.TurnTimeout != time.Hour || cfg.Bots.ThreadIdleClose != 7*24*time.Hour || len(cfg.Bots.Profiles) != 0 ||
		cfg.Bots.MaxDelegationDepth != 3 || cfg.Bots.MaxDeliveriesPerRoot != 32 {
		t.Fatalf("bot defaults %+v", cfg.Bots)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	// The first claude profile by name wins, then codex.
	cfg.Profiles = map[string]ProfileConfig{"zed": {Agent: "claude", Egress: []string{}}, "alpha": {Agent: "codex", Egress: []string{}}, "beta": {Agent: "claude", Egress: []string{}}}
	if got := cfg.AssistantProfile(); got != "beta" {
		t.Fatalf("auto profile %q", got)
	}
	cfg.Profiles = map[string]ProfileConfig{"alpha": {Agent: "codex"}, "sh": {}}
	if got := cfg.AssistantProfile(); got != "alpha" {
		t.Fatalf("codex fallback %q", got)
	}
	cfg.Profiles = map[string]ProfileConfig{"sh": {}}
	if got := cfg.AssistantProfile(); got != "" {
		t.Fatalf("no chat agent %q", got)
	}
	cfg.Assistant.Profile = "pinned"
	if got := cfg.AssistantProfile(); got != "pinned" {
		t.Fatalf("explicit %q", got)
	}
	cfg.Profiles = map[string]ProfileConfig{"sub": {Agent: "claude"}, "api": {Agent: "claude", Inject: map[string]string{"anthropic": "k"}}}
	if got := cfg.InjectProfiles(); len(got) != 1 || !got["api"] {
		t.Fatalf("inject profiles %v", got)
	}

	cfg, _ = Load("")
	cfg.Assistant = AssistantConfig{Profile: "ghost"}
	err = cfg.Validate()
	for _, want := range []string{`assistant.profile "ghost" is not a profile`, "assistant.max_active", "assistant.idle_timeout", "assistant.turn_timeout", "assistant.approval_timeout"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	cfg, _ = Load("")
	cfg.Profiles["plain"] = ProfileConfig{Egress: []string{}}
	cfg.Assistant.Profile = "plain"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "needs claude or codex") {
		t.Errorf("shell profile accepted: %v", err)
	}
}

func TestAgentProfilesConfig(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Workflows.AgentProfiles) != 0 {
		t.Fatalf("agent steps are on by default: %v", cfg.Workflows.AgentProfiles)
	}
	cfg.Profiles["plain"] = ProfileConfig{Egress: []string{}}
	cfg.Workflows.AgentProfiles = []string{"claude", "claude", "plain", "ghost"}
	err = cfg.Validate()
	for _, want := range []string{`"claude" is listed twice`, `profile "plain" runs agent ""`, `"ghost" is not a profile`} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	cfg.Workflows.AgentProfiles = []string{"claude"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDistillConfig(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Memory.Distill
	if !d.Enabled || d.Model != "auto" || d.CPUs != 2 || d.TTL != 90*24*time.Hour || d.Timeout != 10*time.Minute || cfg.Assistant.MemoryBudget != 2000 {
		t.Fatalf("defaults %+v %d", d, cfg.Assistant.MemoryBudget)
	}
	cfg.Memory.Distill = DistillConfig{Endpoint: "localhost:11434"}
	cfg.Assistant.MemoryBudget = -1
	err = cfg.Validate()
	for _, want := range []string{"memory.distill.cpus", "must be an http(s) URL", "assistant.memory_budget"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestCallBrakesConfig(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workflows.MaxCallDepth != 4 || cfg.Workflows.MaxRunsPerRoot != 64 {
		t.Fatalf("defaults %+v", cfg.Workflows)
	}
	for _, c := range []struct {
		depth, runs int
		want        string
	}{{0, 64, "workflows.max_call_depth"}, {33, 64, "workflows.max_call_depth"}, {4, 0, "workflows.max_runs_per_root"}, {4, 10001, "workflows.max_runs_per_root"}} {
		cfg.Workflows.MaxCallDepth, cfg.Workflows.MaxRunsPerRoot = c.depth, c.runs
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	cfg.Workflows.MaxCallDepth, cfg.Workflows.MaxRunsPerRoot = 32, 10000
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestComputersConfig: computers.* defaults, a profile loaded from the
// file, and the rules Validate applies (ADR 0053).
func TestComputersConfig(t *testing.T) {
	home := isolate(t)
	if err := os.MkdirAll(filepath.Join(home, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `version: 1
computers:
  profiles:
    web:
      egress: ["*"]
      runtime: runsc
      resolution: 1280x800
      shm_mb: 1024
      limits: {memory_mb: 3072, pids: 1024}
    portal:
      egress: ["portal.vendor.com", "*.vendor-cdn.com", "private:billing.lan:443"]
    closed: {}
profiles:
  claude:
    computer: web
`
	if err := os.WriteFile(filepath.Join(home, "config", "icaro.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	// A coding profile names a computer profile (ADR 0053, settled
	// question 2), merged over the built-in profile.
	if p := cfg.Profiles["claude"]; p.Computer != "web" || p.Agent != "claude" || len(p.Egress) == 0 {
		t.Fatalf("claude profile %+v", p)
	}
	c := cfg.Computers
	if c.MaxActive != 2 || c.IdleTimeout != 15*time.Minute || c.HandoffTimeout != 30*time.Minute || len(c.Profiles) != 3 ||
		c.Image != DefaultComputerImage || c.MaxFileMB != 512 {
		t.Fatalf("defaults %+v", c)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	web, closed := c.Profiles["web"], c.Profiles["closed"]
	if web.Runtime != "runsc" || web.ScreenResolution() != "1280x800" || web.ShmBytes() != 1024<<20 {
		t.Fatalf("web %+v", web)
	}
	// An unset egress list reaches nothing; nothing implies "*".
	if len(closed.Egress) != 0 || closed.ScreenResolution() != DefaultDesktopResolution || closed.ShmBytes() != DefaultDesktopShmMB<<20 {
		t.Fatalf("closed %+v", closed)
	}
	if l := cfg.ComputerLimits("web"); l.MemoryMB != 3072 || l.Pids != 1024 || l.CPUs != cfg.Limits.CPUs {
		t.Fatalf("web limits %+v", l)
	}
	if l := cfg.ComputerLimits("closed"); l != cfg.Limits {
		t.Fatalf("closed limits %+v, want the top-level %+v", l, cfg.Limits)
	}

	c.MaxActive, c.IdleTimeout, c.HandoffTimeout, c.Image, c.MaxFileMB = 0, 0, -time.Second, " ", 0
	c.Profiles = map[string]ComputerProfile{
		"Bad Name": {},
		"wide":     {Egress: []string{"private:*", "*:8443", "https://x"}, Resolution: "10x10", ShmMB: 1},
		"neg":      {Limits: ComputerLimits{Pids: -1}},
	}
	cfg.Computers = c
	claude := cfg.Profiles["claude"]
	claude.Computer = "gone"
	cfg.Profiles["claude"] = claude
	err = cfg.Validate()
	for _, want := range []string{"computers.max_active must be >= 1", `profiles.claude.computer: "gone" is not in computers.profiles`, "computers.image must name an image", "computers.max_file_mb must be >= 1", "computers.idle_timeout must be > 0", "computers.handoff_timeout must be > 0",
		`computer profile name "Bad Name"`, `computers.profiles.wide.egress: "private:*"`, `computers.profiles.wide.egress: "*:8443"`,
		`computers.profiles.wide.egress: "https://x"`, "computers.profiles.wide.resolution", "computers.profiles.wide.shm_mb",
		"computers.profiles.neg.limits must not be negative"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
}

func TestUpdateConfig(t *testing.T) {
	t.Setenv("ICARO_HOME", t.TempDir())
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	u := cfg.Update
	if !u.Check || u.Auto != UpdateNotify || u.Channel != "stable" || u.CheckInterval != 24*time.Hour || u.MaxDefer != 72*time.Hour || u.Window != "" {
		t.Fatalf("defaults: %+v", u)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if !u.Checks() {
		t.Fatal("checks are on by default")
	}
	u.Auto = UpdateOff
	if u.Checks() {
		t.Fatal("auto: off makes no check")
	}

	cfg.Update = UpdateConfig{Auto: "always", Channel: "beta", CheckInterval: time.Minute, Window: "late"}
	err = cfg.Validate()
	for _, want := range []string{
		`update.auto must be off, notify or install, got "always"`, `update.channel must be stable or prerelease, got "beta"`,
		"update.check_interval must be at least 1h0m0s", "update.max_defer must be > 0", `update.window: "late" is not HH:MM-HH:MM`,
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
}

func TestParseWindow(t *testing.T) {
	for w, want := range map[string][2]int{"02:00-05:30": {120, 330}, "22:00-04:00": {1320, 240}, " 9:05 - 10:00 ": {545, 600}} {
		s, e, err := ParseWindow(w)
		if err != nil || s != want[0] || e != want[1] {
			t.Fatalf("%q: %d %d %v", w, s, e, err)
		}
	}
	for _, w := range []string{"02:00", "25:00-03:00", "02:00-xx", "03:00-03:00"} {
		if _, _, err := ParseWindow(w); err == nil {
			t.Fatalf("%q must be refused", w)
		}
	}
}

func TestGitHubStepPermissions(t *testing.T) {
	isolate(t)
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.GitHubStepPermissions(); len(p) != 2 || p["contents"] != "read" || p["metadata"] != "read" {
		t.Fatalf("default ceiling: %v", p)
	}
	cfg.Integrations = map[string]IntegrationConfig{"github": {StepPermissions: map[string]string{"contents": "write", "pull_requests": "write"}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if p := cfg.GitHubStepPermissions(); p["contents"] != "write" || len(p) != 2 {
		t.Fatal(p)
	}
	cfg.Integrations = map[string]IntegrationConfig{
		"github": {StepPermissions: map[string]string{"members": "read"}},
		"gitlab": {StepPermissions: map[string]string{"contents": "read"}},
		"slack":  {AllowPrivate: true},
	}
	err = cfg.Validate()
	for _, want := range []string{`integrations.github.step_permissions: "members" is not a GitHub repository permission`, "integrations.gitlab.step_permissions: only the github integration"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
}
