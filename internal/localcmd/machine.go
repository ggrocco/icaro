package localcmd

import (
	"context"
	"io"
	"os"
	"os/exec"
	"time"

	"icaro/internal/autostart"
	"icaro/internal/cli"
	"icaro/internal/container"
	"icaro/internal/container/docker"
	"icaro/internal/paths"
	"icaro/internal/platform"
	"icaro/internal/update"
)

// machine is this computer as the local commands reach it: the edges a
// unit test cannot cross (AGENTS.md: mock only the edges). Commands call
// host's fields instead of the packages behind them, and tests swap host
// with withMachine. Everything else a local command does (loading
// settings, talking to the daemon, opening the store, building docker
// arguments) runs for real in the unit tests.
type machine struct {
	// run starts a program attached to this process's stdio (docker exec
	// into a session, docker run for a login) and waits for it.
	run func(ctx context.Context, name string, args, env []string) error
	// isTerminal reports whether f is a terminal.
	isTerminal func(f *os.File) bool
	// readSecret reads a line from the terminal without echo.
	readSecret func(prompt string, stderr io.Writer) (string, error)
	// executable is the installed icaro binary with symlinks resolved
	// (update replaces it, the login service runs it).
	executable func() (string, error)
	// self is the running binary's path as invoked: skill install writes
	// it into agent configs, so a Homebrew symlink keeps working after an
	// upgrade.
	self func() (string, error)
	// userHome is the user's home directory.
	userHome func() (string, error)
	// services runs the service manager (launchctl, systemctl).
	services autostart.Runner
	// images opens the image engine setup pins profile images with.
	images func(ctx context.Context, dockerHost string, pins container.PinStore) (imagePinner, error)
	// watch runs an update handoff (update.Watch); startDaemon,
	// stopDaemon and locked are the daemon edges it is given.
	watch       func(ctx context.Context, cfg update.WatchConfig) error
	startDaemon func(ctx context.Context, exe string, globalArgs []string) error
	stopDaemon  func(ctx context.Context, l paths.Layout, grace time.Duration) error
	locked      func(path string) (bool, error)
	// proc is the process filesystem, where `icaro mcp` inside a bot's
	// container finds the turn it runs under.
	proc string
}

// imagePinner pulls and pins images by digest (container.Images over the
// Docker engine).
type imagePinner interface {
	Ping(ctx context.Context) error
	Pin(ctx context.Context, ref string, pull bool) (string, error)
	Close() error
}

// host is the real machine.
var host = machine{
	run:         runAttached,
	isTerminal:  cli.IsTerminal,
	readSecret:  cli.ReadSecret,
	executable:  update.Executable,
	self:        os.Executable,
	userHome:    os.UserHomeDir,
	services:    autostart.ExecRunner,
	images:      dockerImages,
	watch:       update.Watch,
	startDaemon: update.StartDaemon,
	stopDaemon:  update.StopDaemon,
	locked:      platform.IsLocked,
	proc:        "/proc",
}

// runAttached runs name with this process's stdio and env appended to the
// environment.
func runAttached(ctx context.Context, name string, args, env []string) error {
	c := exec.CommandContext(ctx, name, args...) //nolint:gosec // argv built by the commands (docker exec/run)
	c.Env = append(os.Environ(), env...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c.Run()
}

// dockerPinner is container.Images over a Docker engine.
type dockerPinner struct {
	eng  *docker.Engine
	imgs *container.Images
}

func (d *dockerPinner) Ping(ctx context.Context) error { return d.eng.Ping(ctx) }

func (d *dockerPinner) Pin(ctx context.Context, ref string, pull bool) (string, error) {
	return d.imgs.Pin(ctx, ref, pull)
}

func (d *dockerPinner) Close() error { return d.eng.Close() }

func dockerImages(_ context.Context, dockerHost string, pins container.PinStore) (imagePinner, error) {
	eng, err := docker.New(dockerHost)
	if err != nil {
		return nil, err
	}
	return &dockerPinner{eng: eng, imgs: &container.Images{Engine: eng, Pins: pins}}, nil
}
