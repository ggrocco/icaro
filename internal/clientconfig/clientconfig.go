// Package clientconfig holds the settings a client of the daemon reads:
// where Ícaro's home is, and how to reach the daemon (its socket, or
// daemon.url with a token). The CLI, the desktop app and the MCP bridge
// load only these (ADR 0047); the daemon's own settings are in
// internal/config, which reads the same file.
//
// The package also owns the layering both share: defaults, then an
// optional YAML file, then ICARO_* environment variables (nested keys
// joined with "__"). The file is versioned: `version` names the config
// schema, and a file written for a newer schema is rejected instead of
// half-applied.
package clientconfig

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"

	"icaro/internal/paths"
)

const envPrefix = "ICARO_"

// CurrentVersion is the config schema version this binary understands.
const CurrentVersion = 1

// Settings are the client's settings.
type Settings struct {
	Version int    `yaml:"version"`
	Home    string `yaml:"home"`
	Daemon  Daemon `yaml:"daemon"`
}

// Daemon says how clients reach the daemon.
type Daemon struct {
	// URL makes clients use TCP instead of the local socket.
	URL string `yaml:"url"`
	// Token is the API token clients send over TCP.
	Token string `yaml:"token"`
}

// ErrNoToken reports daemon.url without a token.
var ErrNoToken = errors.New("daemon.url is set but no token: set daemon.token or ICARO_DAEMON__TOKEN")

// Defaults returns the client's baseline as flat keys.
func Defaults() map[string]any {
	return map[string]any{
		"version": CurrentVersion,
		"home":    paths.Default().Root,
	}
}

// Open loads the settings the way the CLI's global flags ask: path is
// --config and home is --home (both empty for the defaults). The home
// flag also decides where the default config file lives, so Open exports
// it as ICARO_HOME for this process and the daemon it may start.
func Open(path, home string) (*Settings, error) {
	if home != "" {
		_ = os.Setenv(paths.RootEnv, home)
	}
	s, err := Load(path)
	if err != nil {
		return nil, err
	}
	if home != "" {
		s.Home = home
	}
	return s, s.Validate()
}

// Load builds the settings from defaults, the config file and the
// environment. The file is the explicit path, else $ICARO_CONFIG, else
// <home>/config/icaro.yaml when it exists.
func Load(path string) (*Settings, error) {
	var s Settings
	if err := Decode(path, Defaults(), &s); err != nil {
		return nil, err
	}
	s.Home = ExpandHome(s.Home)
	return &s, nil
}

// Validate checks the settings.
func (s *Settings) Validate() error {
	var errs []error
	if err := CheckVersion(s.Version); err != nil {
		errs = append(errs, err)
	}
	if s.Home == "" {
		errs = append(errs, errors.New("home is required"))
	}
	if s.Daemon.URL != "" && s.Daemon.Token == "" {
		errs = append(errs, ErrNoToken)
	}
	return errors.Join(errs...)
}

// CheckVersion rejects a config schema this binary does not know.
func CheckVersion(v int) error {
	if v > CurrentVersion || v < 1 {
		return fmt.Errorf("config version %d is not supported by this binary (supports %d); upgrade icaro", v, CurrentVersion)
	}
	return nil
}

// Remote reports whether clients reach the daemon over TCP (daemon.url).
func (s *Settings) Remote() bool { return s.Daemon.URL != "" }

// Layout returns the on-disk layout for these settings.
func (s *Settings) Layout() paths.Layout { return paths.New(s.Home) }

// Decode layers defaults (flat dotted keys), the config file and the
// environment, and decodes the result into out. Keys out does not have
// are ignored, so the client and the daemon each read their own part of
// one file.
func Decode(path string, defaults map[string]any, out any) error {
	tree := map[string]any{}
	for key, v := range defaults {
		setKey(tree, key, v)
	}
	resolved, err := resolveConfigPath(path)
	if err != nil {
		return err
	}
	if resolved != "" {
		data, err := os.ReadFile(resolved) //nolint:gosec // the user's own config file
		if err != nil {
			return fmt.Errorf("config %s: %w", resolved, err)
		}
		var file map[string]any
		if err := yaml.Unmarshal(data, &file); err != nil {
			return fmt.Errorf("config %s: %w", resolved, err)
		}
		merge(tree, file)
	}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(name, envPrefix) {
			continue
		}
		if key := envKey(name); key != "" {
			setKey(tree, key, envValue(value))
		}
	}
	// The merged tree is decoded as YAML, so every layer gets the same
	// typing: durations parse from "30m", and an environment value is
	// typed by the field it lands in.
	data, err := yaml.Marshal(tree)
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, out); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

// setKey sets a dotted key (daemon.listen) in a nested tree.
func setKey(tree map[string]any, key string, v any) {
	parts := strings.Split(key, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := tree[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			tree[p] = next
		}
		tree = next
	}
	tree[parts[len(parts)-1]] = v
}

// merge lays src over dst: maps merge key by key, anything else (lists
// included) replaces.
func merge(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				merge(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

// envValue is an environment value, emitted as an untagged scalar so it
// decodes as the field's type: "7" into an int, "true" into a bool, and
// "2s" into a duration.
type envValue string

func (v envValue) MarshalYAML() (any, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Value: string(v)}, nil
}

// envKey maps ICARO_DAEMON__LISTEN to daemon.listen. ICARO_CONFIG,
// ICARO_MASTER_KEY and a few others are not config keys.
func envKey(s string) string {
	s = strings.TrimPrefix(s, envPrefix)
	switch s {
	case "CONFIG", "MASTER_KEY", "PASSWORD", "TEST_POSTGRES_DSN", "SESSION", "DOCKER_TESTS":
		return ""
	}
	return strings.ReplaceAll(strings.ToLower(s), "__", ".")
}

// ResolvedPath returns the config file Load would read, or "".
func ResolvedPath(explicit string) string {
	p, _ := resolveConfigPath(explicit)
	return p
}

func resolveConfigPath(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", fmt.Errorf("config file: %w", err)
		}
		return explicit, nil
	}
	if v := os.Getenv("ICARO_CONFIG"); v != "" {
		if _, err := os.Stat(v); err != nil {
			return "", fmt.Errorf("ICARO_CONFIG: %w", err)
		}
		return v, nil
	}
	p := paths.Default().ConfigFile()
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	return "", nil
}

// ExpandHome expands a leading ~/ to the user's home directory.
func ExpandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return home + p[1:]
		}
	}
	return p
}
