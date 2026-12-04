package cli

import (
	"context"
	"icaro/internal/daemon"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// clientOnly makes the CLI behave as it does on Windows (ADR 0039).
func clientOnly(t *testing.T) {
	t.Helper()
	old := daemonSupported
	daemonSupported = func() bool { return false }
	t.Cleanup(func() { daemonSupported = old })
	t.Setenv("ICARO_HOME", t.TempDir())
	t.Setenv("ICARO_CONFIG", "")
}

// stubCmd is a command that only reports it ran.
func stubCmd(use string, children ...*cobra.Command) func(*Options) *cobra.Command {
	return func(*Options) *cobra.Command {
		c := &cobra.Command{Use: use, RunE: func(*cobra.Command, []string) error { return nil }}
		c.AddCommand(children...)
		return c
	}
}

func clientOnlyTree() *cobra.Command {
	return newRootCmd(
		Command{New: stubCmd("hostcmd"), HostOnly: true},
		Command{New: stubCmd("hostgroup", &cobra.Command{Use: "list", RunE: func(*cobra.Command, []string) error { return nil }}), HostOnly: true},
		Command{Parent: "session", New: stubCmd("hostsub"), HostOnly: true},
		Command{New: stubCmd("offline")},
	)
}

func TestClientOnlyRefusesHostCommands(t *testing.T) {
	clientOnly(t)
	for _, tc := range []struct{ args, refused string }{
		{"hostcmd", "icaro hostcmd"},
		{"hostgroup list", "icaro hostgroup"},
		{"session hostsub", "icaro session hostsub"},
	} {
		cmd := clientOnlyTree()
		cmd.SetArgs(strings.Fields(tc.args))
		err := cmd.ExecuteContext(context.Background())
		if err == nil || !strings.Contains(err.Error(), "on Windows icaro is a client") || !strings.Contains(err.Error(), `run "`+tc.refused+`"`) {
			t.Errorf("icaro %s: err = %v", tc.args, err)
		}
	}
}

func TestClientOnlyKeepsLocalCommands(t *testing.T) {
	clientOnly(t)
	for _, args := range [][]string{{"version"}, {"offline"}} {
		cmd := clientOnlyTree()
		cmd.SetArgs(args)
		cmd.SetOut(new(strings.Builder))
		if err := cmd.ExecuteContext(context.Background()); err != nil {
			t.Errorf("icaro %s: %v", strings.Join(args, " "), err)
		}
	}
}

func TestExtraCommandNeedsItsGroup(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "no command group nope") {
			t.Fatalf("recover = %v", r)
		}
	}()
	newRootCmd(Command{Parent: "nope", New: stubCmd("x")})
}

func TestClientOnlyNeedsDaemonURL(t *testing.T) {
	clientOnly(t)
	o := &Options{}
	if _, err := o.Client(context.Background()); err == nil || !strings.Contains(err.Error(), "set daemon.url and daemon.token") {
		t.Fatalf("client without daemon.url: %v", err)
	}
	t.Setenv("ICARO_DAEMON__URL", "http://127.0.0.1:1")
	t.Setenv("ICARO_DAEMON__TOKEN", "t")
	if c, err := o.Client(context.Background()); err != nil || c == nil {
		t.Fatalf("client with daemon.url: %v", err)
	}
}

// The helpers internal/localcmd builds on.
func TestOptionsHelpersForLocalCommands(t *testing.T) {
	tree := clientOnlyTree()
	sub, _, err := tree.Find([]string{"hostgroup", "list"})
	if err != nil || !HostOnly(sub) {
		t.Fatalf("hostgroup list is host-only through its group: %v", err)
	}
	if off, _, _ := tree.Find([]string{"offline"}); HostOnly(off) {
		t.Fatal("offline is not host-only")
	}
	o := &Options{configPath: "/etc/icaro.toml"}
	if o.ConfigPath() != "/etc/icaro.toml" {
		t.Fatalf("ConfigPath = %q", o.ConfigPath())
	}

	// With no daemon running, ReloadIfRunning starts none.
	daemonEnv(t)
	cfg, err := (&Options{}).LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	(&Options{}).ReloadIfRunning(context.Background(), cfg)
	if daemon.Ping(context.Background(), cfg.Layout()) == nil {
		t.Fatal("ReloadIfRunning started a daemon")
	}
	// With one running, it reloads the packs.
	startDaemon(t)
	cfg, _ = (&Options{}).LoadConfig()
	(&Options{}).ReloadIfRunning(context.Background(), cfg)
}

func TestConfigShowRedactsTheToken(t *testing.T) {
	daemonEnv(t)
	t.Setenv("ICARO_DAEMON__TOKEN", "s3cret-token")
	out, err := runCLI(t, "", "config", "show")
	if err != nil || strings.Contains(out, "s3cret-token") || !strings.Contains(out, "home:") {
		t.Fatalf("config show: %v\n%s", err, out)
	}
}
