package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"icaro/internal/config"
	"icaro/internal/container/docker"
)

// TestDesktopSession: a desktop profile's session runs the desktop
// launcher with a large /dev/shm, and its agent gets the browser MCP
// server and a preamble naming the browser and the vault tools.
func TestDesktopSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 4)
	ctx := context.Background()
	e.cfg.Profiles["browser"] = config.ProfileConfig{Agent: "claude", Image: config.DefaultBrowserImage, Egress: []string{},
		Desktop: &config.DesktopConfig{Enabled: true, Resolution: "1280x800"}}
	s, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "browse", Profile: "browser"})
	if err != nil || s.Status != StatusRunning {
		t.Fatalf("%+v %v", s, err)
	}
	spec := e.eng.spec(s.ContainerID)
	if strings.Join(spec.Entrypoint, " ") != "icaro-desktop" || spec.HostConfig.ShmSize != config.DefaultDesktopShmMB<<20 ||
		!contains(spec.Env, "ICARO_DESKTOP_RESOLUTION=1280x800") {
		t.Fatalf("%v %d %v", spec.Entrypoint, spec.HostConfig.ShmSize, spec.Env)
	}
	cj, _, _ := e.m.o.Homes.Read("browser", s.ID, ".claude.json")
	if !strings.Contains(string(cj), "playwright-mcp") || !strings.Contains(string(cj), "/icaro/mcp.sock") {
		t.Fatalf("%s", cj)
	}
	md, _, _ := e.m.o.Homes.Read("browser", s.ID, ".claude/CLAUDE.md")
	if !strings.Contains(string(md), "vault_get") || !strings.Contains(string(md), e.cfg.Memory.Preamble[:20]) {
		t.Fatalf("%s", md)
	}

	plain, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if ps := e.eng.spec(plain.ContainerID); ps.HostConfig.ShmSize != 0 || strings.Join(ps.Entrypoint, " ") == "icaro-desktop" {
		t.Fatalf("%+v", ps)
	}
	pj, _, _ := e.m.o.Homes.Read("claude", plain.ID, ".claude.json")
	if strings.Contains(string(pj), "playwright-mcp") {
		t.Fatalf("%s", pj)
	}
}

// TestDesktopStream: the viewer's bytes go through `icaro tcp-relay` to
// the container's VNC port, only for a running desktop session.
func TestDesktopStream(t *testing.T) {
	t.Parallel()
	fx := &fakeExecer{execs: make(chan docker.ExecOptions, 4)}
	e := newEnv(t, 4, func(o *Options) { o.Execer = fx })
	ctx := context.Background()
	e.cfg.Profiles["browser"] = config.ProfileConfig{Agent: "claude", Image: config.DefaultBrowserImage, Egress: []string{},
		Desktop: &config.DesktopConfig{Enabled: true}}
	s, err := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "browse", Profile: "browser"})
	if err != nil {
		t.Fatal(err)
	}
	fx.run = func(o docker.ExecOptions, stdout, _ io.Writer) (int, error) {
		in, _ := io.ReadAll(o.StdinStream)
		_, _ = stdout.Write(append([]byte("vnc:"), in...))
		return 0, nil
	}
	var out bytes.Buffer
	if err := e.m.DesktopStream(ctx, s.ID, strings.NewReader("RFB"), &out); err != nil || out.String() != "vnc:RFB" {
		t.Fatalf("%q %v", out.String(), err)
	}
	if o := <-fx.execs; strings.Join(o.Cmd, " ") != "icaro tcp-relay 127.0.0.1:5900" || o.User != "1234:1234" {
		t.Fatalf("%+v", o)
	}
	tgt, err := e.m.Desktop(ctx, s.ID)
	if err != nil || tgt.Profile != "browser" || tgt.ProjectID == "" {
		t.Fatalf("%+v %v", tgt, err)
	}

	fx.run = func(docker.ExecOptions, io.Writer, io.Writer) (int, error) { return 0, errors.New("exec failed") }
	if err := e.m.DesktopStream(ctx, s.ID, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("exec error")
	}
	fx.run = func(_ docker.ExecOptions, _, stderr io.Writer) (int, error) {
		_, _ = stderr.Write([]byte("connection refused"))
		return 1, nil
	}
	var inv *ErrInvalid
	if err := e.m.DesktopStream(ctx, s.ID, strings.NewReader(""), io.Discard); !errors.As(err, &inv) || !strings.Contains(err.Error(), "connection refused") {
		t.Fatal(err)
	}

	plain, _ := e.m.Create(ctx, CreateRequest{RepoPath: e.repo, Name: "plain"})
	if _, err := e.m.Desktop(ctx, plain.ID); !errors.As(err, &inv) {
		t.Fatalf("no desktop: %v", err)
	}
	if _, err := e.m.Desktop(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := e.m.Stop(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.m.DesktopStream(ctx, s.ID, strings.NewReader(""), io.Discard); !errors.As(err, &inv) {
		t.Fatalf("stopped: %v", err)
	}
}
