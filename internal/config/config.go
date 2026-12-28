// Package config holds the daemon's settings. It reads them from the same
// defaults, YAML file and ICARO_* environment variables as the client's
// settings (internal/clientconfig, ADR 0047), which own the layering and
// the keys clients read: version, home, daemon.url and daemon.token.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"icaro/internal/clientconfig"
	"icaro/internal/netguard"
	"icaro/internal/paths"
	"icaro/internal/workflow"
)

// CurrentVersion is the config schema version this binary understands.
const CurrentVersion = clientconfig.CurrentVersion

// DefaultAgentImage is the agent base image (architecture §5).
const DefaultAgentImage = "ghcr.io/ggrocco/icaro-agent-base:latest"

// RetiredBrowserImage is the agent image with Chrome and a light desktop
// of ADR 0050. A desktop is now a computer (ADR 0053, settled question
// 3): a profile that still names this image runs it as an ordinary agent
// image for one release, and doctor warns about it.
const RetiredBrowserImage = "ghcr.io/ggrocco/icaro-agent-browser:latest"

// IsRetiredBrowserImage reports whether image is the agent-browser image,
// under any registry, tag or digest.
func IsRetiredBrowserImage(image string) bool {
	ref, _, _ := strings.Cut(strings.TrimSpace(image), "@")
	name := ref[strings.LastIndex(ref, "/")+1:]
	name, _, _ = strings.Cut(name, ":")
	return name == "icaro-agent-browser"
}

// DefaultComputerImage is the computer image (ADR 0053): the browser and
// desktop that `icaro computer-host` supervises, and nothing else.
const DefaultComputerImage = "ghcr.io/ggrocco/icaro-computer:latest"

// Config is the daemon's configuration. The client's keys (daemon.url,
// daemon.token) are in clientconfig.Settings.
type Config struct {
	Version   int                      `yaml:"version"`
	Home      string                   `yaml:"home"`
	Daemon    DaemonConfig             `yaml:"daemon"`
	Database  DatabaseConfig           `yaml:"database"`
	Docker    DockerConfig             `yaml:"docker"`
	Limits    Limits                   `yaml:"limits"`
	Sessions  SessionsConfig           `yaml:"sessions"`
	Profiles  map[string]ProfileConfig `yaml:"profiles"`
	Mounts    MountsConfig             `yaml:"mounts"`
	Workflows WorkflowsConfig          `yaml:"workflows"`
	Previews  PreviewsConfig           `yaml:"previews"`
	Memory    MemoryConfig             `yaml:"memory"`
	Assistant AssistantConfig          `yaml:"assistant"`
	Webhooks  WebhooksConfig           `yaml:"webhooks"`
	// Integrations holds user-owned per-integration settings; a pack can
	// never grant itself these.
	Integrations map[string]IntegrationConfig `yaml:"integrations"`
	Usage        UsageConfig                  `yaml:"usage"`
	Update       UpdateConfig                 `yaml:"update"`
	Vault        VaultConfig                  `yaml:"vault"`
	Bots         BotsConfig                   `yaml:"bots"`
	Computers    ComputersConfig              `yaml:"computers"`
	Auth         AuthConfig                   `yaml:"auth"`
}

// Auth modes (ADR 0062).
const (
	AuthToken    = "token"
	AuthAccounts = "accounts"
)

// AuthConfig selects how people sign in to the web UI (ADR 0062).
type AuthConfig struct {
	// Mode is token (API tokens and `icaro ui` links open browser
	// sessions) or accounts (named users sign in with a passkey, or a
	// one-time code plus TOTP; tokens stay for the API only).
	Mode string `yaml:"mode"`
	// RPID is the WebAuthn relying party ID passkeys are bound to: a
	// domain name, never an IP address. Changing it invalidates every
	// passkey.
	RPID string `yaml:"rp_id"`
	// RPName is the name authenticators show.
	RPName string `yaml:"rp_name"`
	// Origins are the browser origins passkey ceremonies may come from.
	// Empty means http://localhost:<daemon.ui_listen port>. Origins other
	// than localhost must be https.
	Origins []string `yaml:"origins"`
	// OIDC are OpenID providers, such as Okta, that may sign in accounts
	// an admin linked to them (ADR 0064).
	OIDC []OIDCProvider `yaml:"oidc"`
}

// OIDCProvider is an OpenID provider and this daemon's client
// registration with it (ADR 0064).
type OIDCProvider struct {
	// Name is the short name in URLs, links and `icaro user link`.
	Name string `yaml:"name"`
	// Label is the sign-in button's text; empty is Name.
	Label string `yaml:"label"`
	// Issuer is the provider's issuer URL, exactly as its tokens name it
	// (Okta: https://<org>.okta.com, or https://<org>.okta.com/oauth2/default
	// for a custom authorization server).
	Issuer   string `yaml:"issuer"`
	ClientID string `yaml:"client_id"`
	// ClientSecret names the secret (icaro secret set NAME --host
	// <issuer host>) holding the client secret. Empty is a public client,
	// protected by PKCE alone.
	ClientSecret string `yaml:"client_secret"`
	// Scopes asked for; empty is openid email profile.
	Scopes []string `yaml:"scopes"`
	// MFA are the amr values that count as multi-factor; empty is mfa, hwk
	// and swk. A sign-in without one also needs the account's passkey.
	MFA []string `yaml:"mfa"`
}

// Accounts reports whether auth.mode is accounts.
func (a AuthConfig) Accounts() bool { return a.Mode == AuthAccounts }

// AuthOrigins returns auth.origins, or the UI listener's localhost origin.
func (c *Config) AuthOrigins() []string {
	if len(c.Auth.Origins) > 0 {
		return c.Auth.Origins
	}
	_, port, err := net.SplitHostPort(c.Daemon.UIListen)
	if err != nil || port == "" {
		return []string{"http://localhost"}
	}
	return []string{"http://localhost:" + port}
}

func isLocalhostName(h string) bool { return h == "localhost" || strings.HasSuffix(h, ".localhost") }

func (a AuthConfig) validate() []error {
	var errs []error
	switch a.Mode {
	case "", AuthToken:
		if len(a.OIDC) > 0 {
			return []error{errors.New("auth.oidc needs auth.mode: accounts: an OpenID provider signs in accounts")}
		}
		return nil
	case AuthAccounts:
	default:
		return []error{fmt.Errorf("auth.mode must be token or accounts, got %q", a.Mode)}
	}
	id := a.RPID
	if id == "" || net.ParseIP(id) != nil || strings.ContainsAny(id, ":/ ") || strings.ToLower(id) != id {
		errs = append(errs, fmt.Errorf("auth.rp_id %q must be a lowercase domain name, not an IP address (passkeys cannot bind to an IP)", id))
	}
	for _, o := range a.Origins {
		u, err := url.Parse(o)
		if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			errs = append(errs, fmt.Errorf("auth.origins: %q must be a scheme and host, like https://icaro.example.com", o))
			continue
		}
		h := u.Hostname()
		switch {
		case u.Scheme == "http" && !isLocalhostName(h):
			errs = append(errs, fmt.Errorf("auth.origins: %q must be https; passkeys need a secure context outside localhost", o))
		case u.Scheme != "http" && u.Scheme != "https":
			errs = append(errs, fmt.Errorf("auth.origins: %q must be http(s)", o))
		case h != id && !strings.HasSuffix(h, "."+id):
			errs = append(errs, fmt.Errorf("auth.origins: %q is not on auth.rp_id %q or a subdomain of it", o, id))
		}
	}
	errs = append(errs, validateOIDC(a.OIDC)...)
	return errs
}

var oidcNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func validateOIDC(ps []OIDCProvider) []error {
	var errs []error
	seen := map[string]bool{}
	for i, p := range ps {
		at := fmt.Sprintf("auth.oidc[%d]", i)
		if !oidcNameRe.MatchString(p.Name) {
			errs = append(errs, fmt.Errorf("%s.name %q must match %s", at, p.Name, oidcNameRe))
		} else if seen[p.Name] {
			errs = append(errs, fmt.Errorf("%s.name %q is used twice", at, p.Name))
		}
		seen[p.Name] = true
		if err := checkIssuer(p.Issuer); err != nil {
			errs = append(errs, fmt.Errorf("%s.issuer: %w", at, err))
		}
		if p.ClientID == "" {
			errs = append(errs, fmt.Errorf("%s.client_id is required", at))
		}
		if p.ClientSecret != "" && !secretNameRe.MatchString(p.ClientSecret) {
			errs = append(errs, fmt.Errorf("%s.client_secret: %q is not a secret name (set one with icaro secret set NAME --host <issuer host>)", at, p.ClientSecret))
		}
		if len(p.Scopes) > 0 && !slices.Contains(p.Scopes, "openid") {
			errs = append(errs, fmt.Errorf("%s.scopes must include openid", at))
		}
	}
	return errs
}

// checkIssuer accepts an https URL, or http on a loopback host (a provider
// on this machine).
func checkIssuer(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%q must be an absolute URL without a query", raw)
	}
	h := u.Hostname()
	ip := net.ParseIP(h)
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && (h == "localhost" || (ip != nil && ip.IsLoopback())):
		return nil
	}
	return fmt.Errorf("%q must be https", raw)
}

// OIDCProvider returns the provider named name.
func (a AuthConfig) OIDCProvider(name string) (OIDCProvider, bool) {
	for _, p := range a.OIDC {
		if p.Name == name {
			return p, true
		}
	}
	return OIDCProvider{}, false
}

// ComputersConfig tunes computers: a desktop and browser in their own
// container, network and egress proxy, driven through the daemon's
// browser tools (ADR 0053).
type ComputersConfig struct {
	// MaxActive caps computers running at once; a browser call over the
	// cap waits for a slot.
	MaxActive int `yaml:"max_active"`
	// IdleTimeout stops a computer this long after its last use; its
	// browser profile stays.
	IdleTimeout time.Duration `yaml:"idle_timeout"`
	// HandoffTimeout ends a person's control lease after this long with no
	// input (ADR 0056). A handoff nobody has taken waits, like an approval.
	HandoffTimeout time.Duration `yaml:"handoff_timeout"`
	// Image is the computer image. A computer pins the digest it resolves
	// to when it first starts, and keeps it until it is reset.
	Image string `yaml:"image"`
	// MaxFileMB caps each file a computer downloads into a workspace, or
	// uploads from one.
	MaxFileMB int64 `yaml:"max_file_mb"`
	// Profiles are the computer profiles a bot or an agent profile names.
	Profiles map[string]ComputerProfile `yaml:"profiles"`
}

// ComputerProfile is one computer profile (ADR 0053).
type ComputerProfile struct {
	// Egress lists the hosts the browser reaches through the computer's
	// proxy, in ParseComputerRule's grammar. Empty reaches no website;
	// "*" (any public host) is written here explicitly, never implied.
	Egress []string `yaml:"egress"`
	// Runtime is the OCI runtime. Empty picks Kata where its doctor check
	// passes, else runsc where Docker has it; runc only when set.
	Runtime string `yaml:"runtime"`
	// Resolution is the screen size, WIDTHxHEIGHT (default 1920x1080).
	Resolution string `yaml:"resolution,omitempty"`
	// ShmMB sizes /dev/shm, which Chrome needs to be large (default 2048).
	ShmMB int `yaml:"shm_mb,omitempty"`
	// Limits override the top-level limits for this profile's computers;
	// a zero field keeps the top-level value.
	Limits ComputerLimits `yaml:"limits"`
}

// ComputerLimits are a computer profile's resource ceilings.
type ComputerLimits struct {
	MemoryMB int64   `yaml:"memory_mb"`
	CPUs     float64 `yaml:"cpus"`
	Pids     int64   `yaml:"pids"`
}

// ScreenResolution is the profile's screen size, or the default.
func (p ComputerProfile) ScreenResolution() string {
	if p.Resolution == "" {
		return DefaultDesktopResolution
	}
	return p.Resolution
}

// ShmBytes is the size of the profile's /dev/shm, or the default.
func (p ComputerProfile) ShmBytes() int64 {
	mb := DefaultDesktopShmMB
	if p.ShmMB != 0 {
		mb = p.ShmMB
	}
	return int64(mb) << 20
}

// ComputerLimits are the ceilings of a computer of the named profile:
// the profile's own where it sets them, else the top-level limits.
func (c *Config) ComputerLimits(profile string) Limits {
	l := c.Limits
	p, _ := c.ComputerProfile(profile)
	o := p.Limits
	if o.MemoryMB > 0 {
		l.MemoryMB = o.MemoryMB
	}
	if o.CPUs > 0 {
		l.CPUs = o.CPUs
	}
	if o.Pids > 0 {
		l.Pids = o.Pids
	}
	return l
}

// DesktopComputerPrefix starts the name of the computer a desktop
// profile implies, "desktop:<profile>". No computer profile's name has a
// colon.
const DesktopComputerPrefix = "desktop:"

// SessionComputer is the computer profile a coding session of agent
// profile name gets (ADR 0053, settled questions 2 and 3): the one the
// profile names, or, for a desktop profile that names none, the computer
// its desktop implies; "" for none.
func (c *Config) SessionComputer(profile string) string {
	p, ok := c.Profiles[profile]
	switch {
	case !ok:
		return ""
	case p.Computer != "":
		return p.Computer
	case p.HasDesktop():
		return DesktopComputerPrefix + profile
	}
	return ""
}

// ComputerProfile returns computer profile name: one of
// computers.profiles, or the computer a desktop profile implies. That one
// is what the desktop's browser had in the agent's container (ADR 0050):
// the profile's own egress list and runtime, at the desktop's screen size
// and /dev/shm. With no runtime set, it runs on the strongest the host
// has, as any computer does.
func (c *Config) ComputerProfile(name string) (ComputerProfile, bool) {
	if p, ok := c.Computers.Profiles[name]; ok {
		return p, true
	}
	profile, ok := strings.CutPrefix(name, DesktopComputerPrefix)
	if !ok || c.SessionComputer(profile) != name {
		return ComputerProfile{}, false
	}
	p := c.Profiles[profile]
	return ComputerProfile{Egress: slices.Clone(p.Egress), Runtime: p.Runtime, Resolution: p.Desktop.Resolution, ShmMB: p.Desktop.ShmMB}, true
}

// BotsConfig tunes bots (ADR 0051).
type BotsConfig struct {
	// Profiles are the profiles bots may run under, empty by default:
	// bots are off until the operator lists one, and a bot can name no
	// other profile.
	Profiles []string `yaml:"profiles"`
	// MaxActive caps bot containers running at once: a constant, 2 by
	// default, not derived from RAM, since bots idle most of the time. A
	// bot over the cap waits as queued. Bots take no session or workflow
	// slots, and those take no bot slots.
	MaxActive int `yaml:"max_active"`
	// IdleTimeout stops a bot's container after this long without a turn;
	// the next delivery starts it again.
	IdleTimeout time.Duration `yaml:"idle_timeout"`
	// MaxThreads caps the turns one bot runs at once, each in its own
	// thread (ADR 0052); more wait queued.
	MaxThreads int `yaml:"max_threads"`
	// TurnTimeout bounds one bot turn: a CLI that runs longer is stopped
	// and its delivery fails, so a hung turn cannot hold a thread.
	TurnTimeout time.Duration `yaml:"turn_timeout"`
	// ThreadIdleClose closes a bot's task thread after this long without
	// a delivery (ADR 0052); its main thread never closes.
	ThreadIdleClose time.Duration `yaml:"thread_idle_close"`
	// MaxDelegationDepth caps how deep a chain of send_message calls goes
	// (ADR 0052): a person's message is depth 0, and each bot it reaches
	// through another bot is one deeper. A send past it posts nothing.
	MaxDelegationDepth int `yaml:"max_delegation_depth"`
	// MaxDeliveriesPerRoot caps the deliveries one chain makes, across
	// every bot it reaches, its messages and the answers posted back
	// alike. A send past it posts nothing.
	MaxDeliveriesPerRoot int `yaml:"max_deliveries_per_root"`
}

// VaultConfig tunes the vault (ADR 0049).
type VaultConfig struct {
	// AuditRetention prunes audit rows older than this, once an hour.
	// Zero (the default) keeps the audit trail forever.
	AuditRetention time.Duration `yaml:"audit_retention"`
}

// DaemonConfig controls `icaro serve`. How clients reach it
// (daemon.url, daemon.token) is clientconfig.Daemon.
type DaemonConfig struct {
	// Listen adds a TCP listener (token required). Empty means Unix socket
	// only. It must be a loopback address unless AllowRemote is set: the
	// daemon speaks plain HTTP, so remote access belongs behind a
	// TLS-terminating reverse proxy on the same host.
	Listen string `yaml:"listen"`
	// AllowRemote lets Listen bind a non-loopback address (plain HTTP,
	// tokens in clear on the wire). Off by default (MVP cut 2).
	AllowRemote bool `yaml:"allow_remote"`
	// UIListen is the loopback address `icaro ui` opens for the browser
	// (ADR 0023). It must be a loopback address.
	UIListen string `yaml:"ui_listen"`
	// UITrustLoopback lets the browser use the UI listener without signing
	// in (ADR 0034). Every process and OS user on this machine can then
	// act as you, so it is off by default; Host, Origin and CSRF checks
	// still refuse cross-site and DNS-rebinding requests.
	UITrustLoopback bool `yaml:"ui_trust_loopback"`
	// Pprof serves net/http/pprof under /debug/pprof on the Unix socket
	// only (never TCP), for profiling (ADR 0024).
	Pprof bool `yaml:"pprof"`
	// PublicURL is the externally reachable base URL (webhook URLs).
	PublicURL string `yaml:"public_url"`
}

// DatabaseConfig selects the storage backend.
type DatabaseConfig struct {
	Driver string `yaml:"driver"` // sqlite | postgres
	DSN    string `yaml:"dsn"`    // empty for sqlite => <home>/config/icaro.db
}

// DockerConfig points at the engine.
type DockerConfig struct {
	Host string `yaml:"host"` // empty => DOCKER_HOST / default socket
	// HelperImage contains /icaro and runs Ícaro's helper containers (the
	// egress proxy). Empty: on Linux, built from the running binary.
	HelperImage string `yaml:"helper_image"`
}

// Limits are the resource ceilings applied to every container Ícaro
// creates. Nothing in a workflow can raise them.
type Limits struct {
	Timeout  time.Duration `yaml:"timeout"`
	MemoryMB int64         `yaml:"memory_mb"`
	CPUs     float64       `yaml:"cpus"`
	Pids     int64         `yaml:"pids"`
	NoFile   int64         `yaml:"nofile"`
}

// SessionsConfig governs the session spine.
type SessionsConfig struct {
	// MaxActive caps concurrently running sessions (O1); 0 derives it from RAM.
	MaxActive      int    `yaml:"max_active"`
	DefaultProfile string `yaml:"default_profile"`
	// HomeMode picks how profile homes are layered: auto | overlay | copy.
	HomeMode string `yaml:"home_mode"`
}

// ProfileConfig is one agent profile: image, agent CLI, egress allowlist
// and extra mounts. The egress allowlist is mandatory (ADR 0005).
type ProfileConfig struct {
	Agent   string   `yaml:"agent"`
	Image   string   `yaml:"image"`
	Egress  []string `yaml:"egress"`
	Mounts  []string `yaml:"mounts"`
	Runtime string   `yaml:"runtime"`
	// Tools are asdf plugin@version pairs materialized during setup.
	Tools []string `yaml:"tools"`
	// Inject maps a provider (InjectProviders) to the name of the secret
	// holding its API key. The key never enters the container: the agent
	// gets a base URL on the profile's egress proxy and a per-session
	// placeholder, and the daemon adds the key host-side (ADR 0028).
	Inject map[string]string `yaml:"inject,omitempty"`
	// Desktop gives the profile's coding sessions a computer, shown on
	// the session's desktop page (ADR 0050, ADR 0053 settled question 3):
	// the one Computer names, or else one with the profile's egress list
	// and runtime, at the desktop's screen size.
	Desktop *DesktopConfig `yaml:"desktop,omitempty"`
	// Computer names a computer profile (computers.profiles): each of the
	// profile's coding sessions then gets its own computer, driven
	// through the browser tools on the session's MCP socket (ADR 0053,
	// settled question 2).
	Computer string `yaml:"computer,omitempty"`
}

// DesktopConfig is a profile's desktop (ADR 0050): its sessions' computer.
type DesktopConfig struct {
	Enabled bool `yaml:"enabled"`
	// Resolution is the computer's screen size, WIDTHxHEIGHT (default
	// 1920x1080), when the profile names no computer profile.
	Resolution string `yaml:"resolution,omitempty"`
	// ShmMB sizes the computer's /dev/shm, which Chrome needs to be large
	// (default 2048), when the profile names no computer profile.
	ShmMB int `yaml:"shm_mb,omitempty"`
}

// Desktop defaults and bounds.
const (
	DefaultDesktopResolution = "1920x1080"
	DefaultDesktopShmMB      = 2048
	minDesktopShmMB          = 64
	maxDesktopShmMB          = 16384
)

var resolutionRe = regexp.MustCompile(`^([0-9]{3,5})x([0-9]{3,5})$`)

// HasDesktop reports whether the profile's coding sessions get a desktop.
func (p ProfileConfig) HasDesktop() bool { return p.Desktop != nil && p.Desktop.Enabled }

// DesktopResolution is the profile's screen size, or the default.
func (p ProfileConfig) DesktopResolution() string {
	if p.Desktop == nil || p.Desktop.Resolution == "" {
		return DefaultDesktopResolution
	}
	return p.Desktop.Resolution
}

// DesktopShmBytes is the size of the profile's /dev/shm, or the default.
func (p ProfileConfig) DesktopShmBytes() int64 {
	mb := DefaultDesktopShmMB
	if p.Desktop != nil && p.Desktop.ShmMB != 0 {
		mb = p.Desktop.ShmMB
	}
	return int64(mb) << 20
}

func validateDesktop(name string, d *DesktopConfig) []error {
	if d == nil {
		return nil
	}
	return validateScreen("profiles."+name+".desktop", d.Resolution, d.ShmMB)
}

// validateScreen checks a desktop's or a computer's resolution and
// /dev/shm size under key; zero values take the defaults.
func validateScreen(key, resolution string, shmMB int) []error {
	var errs []error
	if resolution != "" {
		m := resolutionRe.FindStringSubmatch(resolution)
		w, h := 0, 0
		if m != nil {
			w, _ = strconv.Atoi(m[1])
			h, _ = strconv.Atoi(m[2])
		}
		if m == nil || w < 640 || h < 480 || w > 7680 || h > 4320 {
			errs = append(errs, fmt.Errorf("%s.resolution: %q must be WIDTHxHEIGHT, from 640x480 to 7680x4320", key, resolution))
		}
	}
	if shmMB != 0 && (shmMB < minDesktopShmMB || shmMB > maxDesktopShmMB) {
		errs = append(errs, fmt.Errorf("%s.shm_mb must be between %d and %d", key, minDesktopShmMB, maxDesktopShmMB))
	}
	return errs
}

// validateComputers checks computers.* (ADR 0053).
func validateComputers(c ComputersConfig) []error {
	var errs []error
	if c.MaxActive < 1 {
		errs = append(errs, errors.New("computers.max_active must be >= 1"))
	}
	if strings.TrimSpace(c.Image) == "" {
		errs = append(errs, errors.New("computers.image must name an image"))
	}
	if c.MaxFileMB < 1 {
		errs = append(errs, errors.New("computers.max_file_mb must be >= 1"))
	}
	for key, d := range map[string]time.Duration{"idle_timeout": c.IdleTimeout, "handoff_timeout": c.HandoffTimeout} {
		if d <= 0 {
			errs = append(errs, fmt.Errorf("computers.%s must be > 0", key))
		}
	}
	for name, p := range c.Profiles {
		key := "computers.profiles." + name
		if !profileNameRe.MatchString(name) {
			errs = append(errs, fmt.Errorf("computer profile name %q must match %s", name, profileNameRe))
		}
		// The computer's egress proxy reads entries with the same parser.
		for _, h := range p.Egress {
			if _, err := netguard.ParseComputerRule(h); err != nil {
				errs = append(errs, fmt.Errorf("%s.egress: %w", key, err))
			}
		}
		errs = append(errs, validateScreen(key, p.Resolution, p.ShmMB)...)
		if l := p.Limits; l.MemoryMB < 0 || l.CPUs < 0 || l.Pids < 0 {
			errs = append(errs, fmt.Errorf("%s.limits must not be negative (0 keeps the top-level limit)", key))
		}
	}
	return errs
}

// InjectProviders are the providers profiles.<name>.inject accepts.
var InjectProviders = []string{"anthropic", "openai"}

// secretNameRe mirrors secrets.ValidName (config cannot import secrets).
var secretNameRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,127}$`)

// MountsConfig is the allowlist of host directories that may be mounted.
type MountsConfig struct {
	Allow []string `yaml:"allow"`
}

// WorkflowsConfig tunes the workflow engine.
type WorkflowsConfig struct {
	// Concurrency caps step containers running at once across all runs.
	Concurrency int `yaml:"concurrency"`
	// MaxRuns caps runs executing at once (0 = Concurrency); RunParallelism
	// caps parallel steps within one run (0 = only the global cap).
	MaxRuns        int    `yaml:"max_runs"`
	RunParallelism int    `yaml:"run_parallelism"`
	Profile        string `yaml:"profile"`
	// AllowHost permits image steps to run on the host (MVP cut 4: off).
	AllowHost bool `yaml:"allow_host"`
	// AgentProfiles are the profiles agent steps may run under (ADR 0037),
	// empty by default: agent steps are off until the operator lists one.
	// A step that names no profile uses the first entry.
	AgentProfiles []string `yaml:"agent_profiles"`
	// MaxCallDepth bounds how deep call steps nest (ADR 0038): a run's
	// depth is its caller's plus one, and a call past it fails its step.
	MaxCallDepth int `yaml:"max_call_depth"`
	// MaxRunsPerRoot bounds the runs, retries included, that share one
	// root run: a call past it fails its step.
	MaxRunsPerRoot int `yaml:"max_runs_per_root"`
}

// Call-step brakes (ADR 0038): their defaults and the largest values the
// config accepts.
const (
	DefaultMaxCallDepth   = 4
	DefaultMaxRunsPerRoot = 64
	maxCallDepthCeiling   = 32
	maxRunsPerRootCeiling = 10000
)

// PreviewsConfig governs per-worktree previews.
type PreviewsConfig struct {
	Enabled      bool          `yaml:"enabled"`
	Domain       string        `yaml:"domain"` // e.g. "test" for slug.test; empty => localhost:<port>
	HTTPPort     int           `yaml:"http_port"`
	TraefikImage string        `yaml:"traefik_image"`
	Debounce     time.Duration `yaml:"debounce"`
	// Roots are extra directories watched for compose projects, in
	// addition to the session worktrees.
	Roots []string `yaml:"roots"`
}

// MemoryConfig tunes shared memory.
type MemoryConfig struct {
	Preamble string        `yaml:"preamble"`
	Distill  DistillConfig `yaml:"distill"`
}

// DistillConfig tunes the memory distiller of assistant chats (ADR 0036).
type DistillConfig struct {
	// Enabled turns stage 2 (the local model) on when a model is pulled
	// or an endpoint is set; stage 1 (exact facts) always runs.
	Enabled bool `yaml:"enabled"`
	// Model is a catalog name, or auto for the machine's tier.
	Model string `yaml:"model"`
	// Endpoint is an OpenAI-compatible server the user runs (llama-server
	// or Ollama, e.g. for a GPU); empty uses the managed CPU container.
	Endpoint string `yaml:"endpoint"`
	// EndpointModel names the model on Endpoint (Ollama needs it).
	EndpointModel string `yaml:"endpoint_model"`
	// CPUs bounds the managed container.
	CPUs float64 `yaml:"cpus"`
	// TTL is how long model-written memories live.
	TTL time.Duration `yaml:"ttl"`
	// Timeout bounds one chat's summary.
	Timeout time.Duration `yaml:"timeout"`
}

// AssistantConfig tunes the workflow assistant chat (ADR 0035).
type AssistantConfig struct {
	// Profile runs the assistant's agent CLI; empty picks the first
	// profile (by name) whose agent is claude, then codex.
	Profile string `yaml:"profile"`
	// MaxActive caps assistant containers running at once; a chat over
	// the cap waits as queued.
	MaxActive int `yaml:"max_active"`
	// IdleTimeout stops a chat's container after this long without a turn.
	IdleTimeout time.Duration `yaml:"idle_timeout"`
	// TurnTimeout bounds one turn.
	TurnTimeout time.Duration `yaml:"turn_timeout"`
	// ApprovalTimeout is how long a gated call waits for a person.
	ApprovalTimeout time.Duration `yaml:"approval_timeout"`
	// MemoryBudget caps, in tokens, the notes from earlier chats a new
	// conversation starts with (ADR 0036).
	MemoryBudget int `yaml:"memory_budget"`
}

// InjectProfiles returns the profiles that inject a provider API key
// (profiles.<name>.inject). Only their agents' own cost figures are shown
// as estimates of a bill; a subscription login reports one too, but
// nothing is billed for it (ADR 0022).
func (c *Config) InjectProfiles() map[string]bool {
	out := map[string]bool{}
	for name, p := range c.Profiles {
		if len(p.Inject) > 0 {
			out[name] = true
		}
	}
	return out
}

// AssistantProfile returns the profile the assistant runs under, or ""
// when no profile has an agent with a headless chat mode.
func (c *Config) AssistantProfile() string {
	if c.Assistant.Profile != "" {
		return c.Assistant.Profile
	}
	names := make([]string, 0, len(c.Profiles))
	for n := range c.Profiles {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, agent := range []string{"claude", "codex"} {
		for _, n := range names {
			if c.Profiles[n].Agent == agent {
				return n
			}
		}
	}
	return ""
}

// WebhooksConfig bounds inbound webhooks.
type WebhooksConfig struct {
	MaxBodyBytes int64         `yaml:"max_body_bytes"`
	MaxSkew      time.Duration `yaml:"max_skew"`
	RatePerMin   int           `yaml:"rate_per_min"`
	// Retention is how long delivery records are kept; it is also the
	// window in which a replayed delivery is recognized as a duplicate.
	Retention time.Duration `yaml:"retention"`
	// MaxRejected caps how many rejected (unverified) deliveries are kept.
	MaxRejected int `yaml:"max_rejected"`
}

// IntegrationConfig holds user opt-ins for one integration.
type IntegrationConfig struct {
	// AllowPrivate lets actions reach private-range addresses (self-hosted).
	AllowPrivate bool `yaml:"allow_private"`
	// BaseURL overrides a manifest's base URL for self-hosted services.
	BaseURL string `yaml:"base_url"`
	// StepPermissions is the most an image step's github field may ask
	// for (ADR 0041), as GitHub App permission names and read or write.
	// Only the github integration takes it; unset means contents: read
	// and metadata: read.
	StepPermissions map[string]string `yaml:"step_permissions"`
}

// GitHubStepPermissions is integrations.github.step_permissions, or the
// default ceiling when it is unset.
func (c *Config) GitHubStepPermissions() map[string]string {
	if p := c.Integrations["github"].StepPermissions; len(p) > 0 {
		return p
	}
	return workflow.DefaultGitHubStepPermissions()
}

// validateIntegrations checks the per-integration settings: only github
// takes step_permissions, and its names and levels must be GitHub's.
func validateIntegrations(m map[string]IntegrationConfig) []error {
	var errs []error
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		p := m[n].StepPermissions
		if len(p) == 0 {
			continue
		}
		if n != "github" {
			errs = append(errs, fmt.Errorf("integrations.%s.step_permissions: only the github integration gives steps access (ADR 0041)", n))
			continue
		}
		if err := workflow.CheckGitHubPermissions(p); err != nil {
			errs = append(errs, fmt.Errorf("integrations.github.step_permissions: %w", err))
		}
	}
	return errs
}

// UsageConfig governs Phase 9 usage tracking.
type UsageConfig struct {
	Timezone   string  `yaml:"timezone"`
	DailyLimit float64 `yaml:"daily_limit_usd"`
}

// UpdateConfig controls self-update (ADR 0021) and automatic updates
// (ADR 0060).
type UpdateConfig struct {
	BaseURL   string `yaml:"base_url"`
	PublicKey string `yaml:"public_key"` // base64 ed25519 release key
	// Check turns the daemon's release check on; false makes no request
	// to the release source.
	Check bool `yaml:"check"`
	// Auto is the policy: off (no check), notify (default) or install.
	Auto string `yaml:"auto"`
	// Channel is stable (default) or prerelease.
	Channel string `yaml:"channel"`
	// CheckInterval is the time between checks, at least an hour.
	CheckInterval time.Duration `yaml:"check_interval"`
	// Window, "HH:MM-HH:MM" in local time, limits when an automatic
	// install may run; empty means any time.
	Window string `yaml:"window"`
	// MaxDefer is how long a staged install waits for a quiet moment
	// before it becomes a notice.
	MaxDefer time.Duration `yaml:"max_defer"`
}

// Update policies (update.auto).
const (
	UpdateOff     = "off"
	UpdateNotify  = "notify"
	UpdateInstall = "install"
)

// MinUpdateInterval is the shortest update.check_interval.
const MinUpdateInterval = time.Hour

// Checks reports whether the daemon asks the release source at all.
func (u UpdateConfig) Checks() bool { return u.Check && u.Auto != UpdateOff }

// ParseWindow reads an update.window, "HH:MM-HH:MM", into minutes after
// midnight. The window may wrap past midnight (22:00-04:00).
func ParseWindow(w string) (start, end int, err error) {
	from, to, ok := strings.Cut(w, "-")
	if !ok {
		return 0, 0, fmt.Errorf("%q is not HH:MM-HH:MM", w)
	}
	if start, err = parseClock(from); err == nil {
		end, err = parseClock(to)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("%q is not HH:MM-HH:MM: %w", w, err)
	}
	if start == end {
		return 0, 0, fmt.Errorf("%q is empty: start and end are the same", w)
	}
	return start, end, nil
}

func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("bad time %q", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

// DefaultProfiles are the built-in profiles. Their egress allowlists are
// locked to the agent provider's endpoints.
func DefaultProfiles() map[string]ProfileConfig {
	return map[string]ProfileConfig{
		"claude": {Agent: "claude", Image: DefaultAgentImage, Egress: []string{
			"api.anthropic.com", "console.anthropic.com", "claude.ai", "statsig.anthropic.com",
		}},
		"codex": {Agent: "codex", Image: DefaultAgentImage, Egress: []string{
			"api.openai.com", "auth.openai.com", "chatgpt.com",
		}},
		"gemini": {Agent: "gemini", Image: DefaultAgentImage, Egress: []string{
			"generativelanguage.googleapis.com", "cloudcode-pa.googleapis.com", "oauth2.googleapis.com",
			"accounts.google.com", "www.googleapis.com",
		}},
		"shell":    {Agent: "", Image: DefaultAgentImage, Egress: []string{}},
		"workflow": {Agent: "", Image: DefaultAgentImage, Egress: []string{}},
	}
}

// Defaults returns the baseline configuration as flat keys.
func Defaults() map[string]any {
	return map[string]any{
		"version":                      CurrentVersion,
		"home":                         paths.Default().Root,
		"database.driver":              "sqlite",
		"daemon.ui_listen":             "127.0.0.1:8787",
		"auth.mode":                    AuthToken,
		"auth.rp_id":                   "localhost",
		"auth.rp_name":                 "Ícaro",
		"limits.timeout":               "30m",
		"limits.memory_mb":             2048,
		"limits.cpus":                  2.0,
		"limits.pids":                  512,
		"limits.nofile":                4096,
		"sessions.max_active":          0,
		"sessions.default_profile":     "claude",
		"workflows.concurrency":        4,
		"workflows.profile":            "workflow",
		"workflows.max_call_depth":     DefaultMaxCallDepth,
		"workflows.max_runs_per_root":  DefaultMaxRunsPerRoot,
		"previews.enabled":             true,
		"previews.http_port":           8780,
		"previews.traefik_image":       "traefik:v3.1",
		"previews.debounce":            "2s",
		"memory.preamble":              DefaultPreamble,
		"assistant.max_active":         2,
		"assistant.idle_timeout":       "15m",
		"assistant.turn_timeout":       "10m",
		"assistant.approval_timeout":   "5m",
		"assistant.memory_budget":      2000,
		"bots.max_active":              2,
		"bots.idle_timeout":            "15m",
		"bots.max_threads":             2,
		"bots.turn_timeout":            "1h",
		"bots.thread_idle_close":       "168h",
		"bots.max_delegation_depth":    3,
		"bots.max_deliveries_per_root": 32,
		"computers.max_active":         2,
		"computers.idle_timeout":       "15m",
		"computers.handoff_timeout":    "30m",
		"computers.image":              DefaultComputerImage,
		"computers.max_file_mb":        512,
		"memory.distill.enabled":       true,
		"memory.distill.model":         "auto",
		"memory.distill.cpus":          2.0,
		"memory.distill.ttl":           "2160h",
		"memory.distill.timeout":       "10m",
		"webhooks.max_body_bytes":      1 << 20,
		"webhooks.max_skew":            "5m",
		"webhooks.rate_per_min":        120,
		"webhooks.retention":           "720h",
		"webhooks.max_rejected":        1000,
		"usage.timezone":               "Local",
		"update.check":                 true,
		"update.auto":                  UpdateNotify,
		"update.channel":               "stable",
		"update.check_interval":        "24h",
		"update.max_defer":             "72h",
	}
}

// DefaultPreamble asks agents to honor handoffs (architecture §8).
const DefaultPreamble = "Before you start, call the icaro memory tool `memory_query` with kind=handoff to accept any pending handoff for this branch. When you finish or stop, call `memory_write` with kind=handoff summarizing state, decisions and next steps."

// Load builds a Config from defaults, the config file and the
// environment, layered as clientconfig.Decode does. The file is the
// explicit path, else $ICARO_CONFIG, else <home>/config/icaro.yaml when
// it exists.
func Load(path string) (*Config, error) {
	var cfg Config
	if err := clientconfig.Decode(path, Defaults(), &cfg); err != nil {
		return nil, err
	}
	cfg.Home = clientconfig.ExpandHome(cfg.Home)
	profiles := DefaultProfiles()
	for name, p := range cfg.Profiles {
		base, ok := profiles[name]
		if ok {
			if p.Agent == "" {
				p.Agent = base.Agent
			}
			if p.Image == "" {
				p.Image = base.Image
			}
			if p.Egress == nil {
				p.Egress = base.Egress
			}
		}
		if p.Image == "" {
			// A desktop is a computer, so the agent's image is the
			// ordinary one (ADR 0053, settled question 3).
			p.Image = DefaultAgentImage
		}
		profiles[name] = p
	}
	cfg.Profiles = profiles
	return &cfg, nil
}

var profileNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Validate checks invariants that cannot be expressed structurally.
func (c *Config) Validate() error {
	var errs []error
	if err := clientconfig.CheckVersion(c.Version); err != nil {
		errs = append(errs, err)
	}
	if c.Home == "" {
		errs = append(errs, errors.New("home is required"))
	}
	errs = append(errs, c.Update.validate()...)
	errs = append(errs, c.Auth.validate()...)
	errs = append(errs, validateIntegrations(c.Integrations)...)
	if c.Vault.AuditRetention < 0 {
		errs = append(errs, errors.New("vault.audit_retention must not be negative (0 keeps the audit forever)"))
	}
	switch c.Database.Driver {
	case "sqlite", "postgres":
	default:
		errs = append(errs, fmt.Errorf("database.driver must be sqlite or postgres, got %q", c.Database.Driver))
	}
	if c.Database.Driver == "postgres" && c.Database.DSN == "" {
		errs = append(errs, errors.New("database.dsn is required for postgres"))
	}
	if c.Daemon.RemoteListen() && !c.Daemon.AllowRemote {
		errs = append(errs, fmt.Errorf("daemon.listen %q is not a loopback address; the daemon speaks plain HTTP, so listen on 127.0.0.1 behind a TLS-terminating reverse proxy, or set daemon.allow_remote: true (--allow-remote) to accept the risk", c.Daemon.Listen))
	}
	if c.Daemon.UIListen != "" && !isLoopback(c.Daemon.UIListen) {
		errs = append(errs, fmt.Errorf("daemon.ui_listen %q must be a loopback address (use --listen for anything else)", c.Daemon.UIListen))
	}
	if c.Workflows.Concurrency < 1 {
		errs = append(errs, errors.New("workflows.concurrency must be >= 1"))
	}
	if c.Workflows.MaxRuns < 0 {
		errs = append(errs, errors.New("workflows.max_runs must be >= 0 (0 = workflows.concurrency)"))
	}
	if c.Workflows.RunParallelism < 0 {
		errs = append(errs, errors.New("workflows.run_parallelism must be >= 0 (0 = no per-run cap)"))
	}
	if d := c.Workflows.MaxCallDepth; d < 1 || d > maxCallDepthCeiling {
		errs = append(errs, fmt.Errorf("workflows.max_call_depth must be between 1 and %d", maxCallDepthCeiling))
	}
	if n := c.Workflows.MaxRunsPerRoot; n < 1 || n > maxRunsPerRootCeiling {
		errs = append(errs, fmt.Errorf("workflows.max_runs_per_root must be between 1 and %d", maxRunsPerRootCeiling))
	}
	if c.Limits.Timeout <= 0 {
		errs = append(errs, errors.New("limits.timeout must be > 0"))
	}
	if c.Sessions.MaxActive < 0 {
		errs = append(errs, errors.New("sessions.max_active must be >= 0"))
	}
	for name, p := range c.Profiles {
		if !profileNameRe.MatchString(name) {
			errs = append(errs, fmt.Errorf("profile name %q must match %s", name, profileNameRe))
		}
		if p.Egress == nil {
			errs = append(errs, fmt.Errorf("profiles.%s.egress is mandatory (use [] for no network)", name))
		}
		// The egress proxy reads entries with the same parser (ADR 0057,
		// ADR 0058).
		for _, h := range p.Egress {
			if _, err := netguard.ParseRule(h); err != nil {
				if strings.TrimSpace(h) == netguard.AnyPublic {
					err = fmt.Errorf("%q (any public host) is accepted only in computers.profiles", h)
				}
				errs = append(errs, fmt.Errorf("profiles.%s.egress: %w", name, err))
			}
		}
		errs = append(errs, validateDesktop(name, p.Desktop)...)
		if p.Computer != "" {
			if _, ok := c.Computers.Profiles[p.Computer]; !ok {
				errs = append(errs, fmt.Errorf("profiles.%s.computer: %q is not in computers.profiles", name, p.Computer))
			}
			if d := p.Desktop; d != nil && (d.Resolution != "" || d.ShmMB != 0) {
				// The desktop is the named computer, whose profile sets
				// its screen.
				errs = append(errs, fmt.Errorf("profiles.%s.desktop: set resolution and shm_mb in computers.profiles.%s, the computer the profile names", name, p.Computer))
			}
		}
		for prov, secret := range p.Inject {
			if !slices.Contains(InjectProviders, prov) {
				errs = append(errs, fmt.Errorf("profiles.%s.inject: unknown provider %q (known: %s)", name, prov, strings.Join(InjectProviders, ", ")))
			}
			if !secretNameRe.MatchString(secret) {
				errs = append(errs, fmt.Errorf("profiles.%s.inject.%s: %q is not a secret name (set one with icaro secret set)", name, prov, secret))
			}
		}
	}
	if _, ok := c.Profiles[c.Sessions.DefaultProfile]; !ok {
		errs = append(errs, fmt.Errorf("sessions.default_profile %q is not a profile", c.Sessions.DefaultProfile))
	}
	if _, ok := c.Profiles[c.Workflows.Profile]; !ok {
		errs = append(errs, fmt.Errorf("workflows.profile %q is not a profile", c.Workflows.Profile))
	}
	errs = append(errs, validateAgentProfiles("bots.profiles", "bots", c.Profiles, c.Bots.Profiles)...)
	for _, p := range c.Bots.Profiles {
		if c.Profiles[p].HasDesktop() {
			// A bot's browser is its computer, in another container (ADR 0053).
			errs = append(errs, fmt.Errorf("bots.profiles: profile %q has a desktop; a bot profile has none (a bot's browser is its computer)", p))
		}
	}
	if c.Bots.MaxActive < 1 {
		errs = append(errs, errors.New("bots.max_active must be >= 1"))
	}
	if c.Bots.IdleTimeout <= 0 {
		errs = append(errs, errors.New("bots.idle_timeout must be > 0"))
	}
	if c.Bots.MaxThreads < 1 {
		errs = append(errs, errors.New("bots.max_threads must be >= 1"))
	}
	if c.Bots.TurnTimeout <= 0 {
		errs = append(errs, errors.New("bots.turn_timeout must be > 0"))
	}
	if c.Bots.ThreadIdleClose <= 0 {
		errs = append(errs, errors.New("bots.thread_idle_close must be > 0"))
	}
	if c.Bots.MaxDelegationDepth < 1 {
		errs = append(errs, errors.New("bots.max_delegation_depth must be >= 1"))
	}
	if c.Bots.MaxDeliveriesPerRoot < 2 {
		// A chain's first delivery counts, so 1 would let no bot delegate.
		errs = append(errs, errors.New("bots.max_deliveries_per_root must be >= 2"))
	}
	errs = append(errs, validateComputers(c.Computers)...)
	seen := map[string]bool{}
	for _, p := range c.Workflows.AgentProfiles {
		prof, ok := c.Profiles[p]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("workflows.agent_profiles: %q is not a profile", p))
		case prof.Agent != "claude" && prof.Agent != "codex":
			errs = append(errs, fmt.Errorf("workflows.agent_profiles: profile %q runs agent %q; agent steps need claude or codex", p, prof.Agent))
		case seen[p]:
			errs = append(errs, fmt.Errorf("workflows.agent_profiles: %q is listed twice", p))
		}
		seen[p] = true
	}
	if p := c.Assistant.Profile; p != "" {
		if prof, ok := c.Profiles[p]; !ok {
			errs = append(errs, fmt.Errorf("assistant.profile %q is not a profile", p))
		} else if prof.Agent != "claude" && prof.Agent != "codex" {
			errs = append(errs, fmt.Errorf("assistant.profile %q runs agent %q; the assistant needs claude or codex", p, prof.Agent))
		}
	}
	if c.Assistant.MemoryBudget < 0 {
		errs = append(errs, errors.New("assistant.memory_budget must be >= 0 (0 = no notes)"))
	}
	if d := c.Memory.Distill; d.CPUs <= 0 || d.TTL <= 0 || d.Timeout <= 0 {
		errs = append(errs, errors.New("memory.distill.cpus, ttl and timeout must be > 0"))
	}
	if e := c.Memory.Distill.Endpoint; e != "" && !strings.HasPrefix(e, "http://") && !strings.HasPrefix(e, "https://") {
		errs = append(errs, fmt.Errorf("memory.distill.endpoint %q must be an http(s) URL", e))
	}
	if c.Assistant.MaxActive < 1 {
		errs = append(errs, errors.New("assistant.max_active must be >= 1"))
	}
	for key, d := range map[string]time.Duration{"idle_timeout": c.Assistant.IdleTimeout, "turn_timeout": c.Assistant.TurnTimeout, "approval_timeout": c.Assistant.ApprovalTimeout} {
		if d <= 0 {
			errs = append(errs, fmt.Errorf("assistant.%s must be > 0", key))
		}
	}
	return errors.Join(errs...)
}

// Layout returns the on-disk layout for this config.
func (c *Config) Layout() paths.Layout { return paths.New(c.Home) }

// SQLitePath is the database file used when the driver is sqlite.
func (c *Config) SQLitePath() string {
	if c.Database.DSN != "" {
		return c.Database.DSN
	}
	return c.Layout().DB()
}

// LogsDir is where step logs are written.
func (c *Config) LogsDir() string { return c.Layout().Logs() }

// RemoteListen reports whether Listen binds something other than a
// loopback address (":8787" binds every interface).
func (d DaemonConfig) RemoteListen() bool {
	return d.Listen != "" && !isLoopback(d.Listen)
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateAgentProfiles checks a list of profiles that run an agent CLI
// headless (bots, ADR 0051): each must exist, run claude or codex, and
// appear once.
func validateAgentProfiles(key, what string, profiles map[string]ProfileConfig, list []string) []error {
	var errs []error
	seen := map[string]bool{}
	for _, p := range list {
		prof, ok := profiles[p]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("%s: %q is not a profile", key, p))
		case prof.Agent != "claude" && prof.Agent != "codex":
			errs = append(errs, fmt.Errorf("%s: profile %q runs agent %q; %s need claude or codex", key, p, prof.Agent, what))
		case seen[p]:
			errs = append(errs, fmt.Errorf("%s: %q is listed twice", key, p))
		}
		seen[p] = true
	}
	return errs
}

func (u UpdateConfig) validate() []error {
	var errs []error
	switch u.Auto {
	case UpdateOff, UpdateNotify, UpdateInstall:
	default:
		errs = append(errs, fmt.Errorf("update.auto must be off, notify or install, got %q", u.Auto))
	}
	switch u.Channel {
	case "stable", "prerelease":
	default:
		errs = append(errs, fmt.Errorf("update.channel must be stable or prerelease, got %q", u.Channel))
	}
	if u.CheckInterval < MinUpdateInterval {
		errs = append(errs, fmt.Errorf("update.check_interval must be at least %s, got %s", MinUpdateInterval, u.CheckInterval))
	}
	if u.MaxDefer <= 0 {
		errs = append(errs, errors.New("update.max_defer must be > 0"))
	}
	if u.Window != "" {
		if _, _, err := ParseWindow(u.Window); err != nil {
			errs = append(errs, fmt.Errorf("update.window: %w", err))
		}
	}
	return errs
}
