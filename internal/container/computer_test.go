package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"icaro/internal/container/docker"
	"icaro/internal/container/sandbox"
)

// computerFake is fakeEngine with networks that keep their labels, exec,
// and an error injected at the nth call of a method ("StartContainer#2").
type computerFake struct {
	*fakeEngine
	netLabels map[string]map[string]string
	calls     map[string]int
	fail      map[string]error
	removed   []string
	exec      func(o docker.ExecOptions, stdout, stderr io.Writer) (int, error)
}

func newComputerFake() *computerFake {
	return &computerFake{fakeEngine: newFake(), netLabels: map[string]map[string]string{}, calls: map[string]int{}, fail: map[string]error{}}
}

// failed counts a call of method and returns the error injected for it.
func (f *computerFake) failed(method string) error {
	f.calls[method]++
	if err := f.fail[method]; err != nil {
		return err
	}
	return f.fail[fmt.Sprintf("%s#%d", method, f.calls[method])]
}

func (f *computerFake) EnsureImage(ctx context.Context, ref string) error {
	if err := f.failed("EnsureImage"); err != nil {
		return err
	}
	return f.fakeEngine.EnsureImage(ctx, ref)
}
func (f *computerFake) ImageDigest(ctx context.Context, ref string) (string, error) {
	if err := f.failed("ImageDigest"); err != nil {
		return "", err
	}
	return f.fakeEngine.ImageDigest(ctx, ref)
}
func (f *computerFake) CreateNetwork(ctx context.Context, name string, internal bool, l map[string]string) error {
	if err := f.failed("CreateNetwork"); err != nil {
		return err
	}
	f.netLabels[name] = l
	return f.fakeEngine.CreateNetwork(ctx, name, internal, l)
}
func (f *computerFake) ConnectNetwork(ctx context.Context, network, id string, aliases []string) error {
	if err := f.failed("ConnectNetwork"); err != nil {
		return err
	}
	return f.fakeEngine.ConnectNetwork(ctx, network, id, aliases)
}
func (f *computerFake) CreateContainerOn(ctx context.Context, spec docker.Spec, n docker.NetSpec) (string, error) {
	if err := f.failed("CreateContainerOn"); err != nil {
		return "", err
	}
	return f.fakeEngine.CreateContainerOn(ctx, spec, n)
}
func (f *computerFake) StartContainer(ctx context.Context, id string) error {
	if err := f.failed("StartContainer"); err != nil {
		return err
	}
	return f.fakeEngine.StartContainer(ctx, id)
}
func (f *computerFake) Inspect(ctx context.Context, id string) (docker.State, error) {
	if err := f.failed("Inspect"); err != nil {
		return docker.State{}, err
	}
	return f.fakeEngine.Inspect(ctx, id)
}
func (f *computerFake) RemoveContainer(ctx context.Context, id string) error {
	f.removed = append(f.removed, id)
	return f.fakeEngine.RemoveContainer(ctx, id)
}
func (f *computerFake) ListByLabel(ctx context.Context, labels map[string]string) ([]string, error) {
	if err := f.failed("ListByLabel"); err != nil {
		return nil, err
	}
	return f.fakeEngine.ListByLabel(ctx, labels)
}
func (f *computerFake) RemoveNetwork(_ context.Context, name string) error {
	if err := f.failed("RemoveNetwork"); err != nil {
		return err
	}
	delete(f.networks, name)
	delete(f.netLabels, name)
	return nil
}
func (f *computerFake) ListNetworks(_ context.Context, prefix string) ([]docker.NetworkInfo, error) {
	if err := f.failed("ListNetworks"); err != nil {
		return nil, err
	}
	var out []docker.NetworkInfo
	for name, internal := range f.networks {
		if strings.HasPrefix(name, prefix) {
			out = append(out, docker.NetworkInfo{Name: name, Internal: internal, Labels: f.netLabels[name]})
		}
	}
	slices.SortFunc(out, func(a, b docker.NetworkInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
func (f *computerFake) Exec(_ context.Context, _ string, o docker.ExecOptions, stdout, stderr io.Writer) (int, error) {
	return f.exec(o, stdout, stderr)
}

var _ ComputerEngine = (*computerFake)(nil)

func computerSpec() ComputerSpec {
	return ComputerSpec{ID: "c_ABC", Image: "computer@sha256:1", Runtime: "runsc", Resolution: "1280x800", ShmBytes: 1 << 30,
		Limits: sandbox.Limits{MemoryBytes: 2 << 30, Pids: 1024}, Egress: []string{"*", "private:portal.lan:8443"},
		Browser: "/h/bots/b1/browser", Downloads: "/h/bots/b1/downloads", Uploads: "/h/bots/b1/uploads", User: "1000:1000"}
}

// TestDockerComputersStart checks what a computer is made of (ADR 0053):
// its own internal network, a computer-mode proxy that alone reaches the
// outside, and a baseline container on that network only.
func TestDockerComputersStart(t *testing.T) {
	f := newComputerFake()
	d := &DockerComputers{Engine: f, HelperImage: "helper:1", Namespace: "ns1"}
	ctx := context.Background()
	att, err := d.Start(ctx, computerSpec())
	if err != nil {
		t.Fatal(err)
	}
	if att.Network != "icaro-computer-ns1-c_abc" || !f.networks[att.Network] || f.netLabels[att.Network][LabelComputer] != "ns1/c_ABC" {
		t.Fatalf("network %+v %v", att, f.netLabels)
	}
	if len(f.created) != 2 {
		t.Fatalf("created %d containers", len(f.created))
	}
	proxy, comp := f.created[0], f.created[1]
	if att.Proxy != proxy.Name || att.Container != comp.Name {
		t.Fatalf("attachment %+v", att)
	}
	entry := strings.Join(proxy.Entrypoint, " ")
	if !strings.Contains(entry, "egress-proxy --computer") || !strings.Contains(entry, "--allow *,private:portal.lan:8443") ||
		proxy.User != "65534:65534" || proxy.HostConfig.NetworkMode != "bridge" || proxy.Labels[LabelComputerRole] != "proxy" {
		t.Fatalf("proxy %+v", proxy)
	}
	if !slices.Equal(f.connected, []string{att.Network + "=" + ProxyAlias}) {
		t.Fatalf("the proxy joins the computer's network as %s: %v", ProxyAlias, f.connected)
	}
	hc := comp.HostConfig
	switch {
	case comp.Image != "computer@sha256:1" || comp.User != "1000:1000" || comp.Labels[LabelComputerNS] != "ns1":
		t.Fatalf("computer %+v", comp)
	case string(hc.NetworkMode) != att.Network || hc.Runtime != "runsc" || hc.ShmSize != 1<<30 || !hc.ReadonlyRootfs:
		t.Fatalf("computer host config %+v", hc)
	case hc.Init == nil || *hc.Init || !slices.Contains(hc.CapDrop, "ALL") || hc.Memory != 2<<30:
		t.Fatalf("computer baseline %+v", hc)
	case !slices.Equal(hc.ExtraHosts, []string{"icaro-egress:" + f.containers[att.Proxy].IPs[att.Network]}):
		t.Fatalf("the proxy is named in /etc/hosts: %v", hc.ExtraHosts)
	case !strings.Contains(hc.Tmpfs[computerHome], "mode=1777"):
		t.Fatalf("home tmpfs %v", hc.Tmpfs)
	}
	// The computer cannot change what is staged for it to upload.
	if len(hc.Mounts) != 3 || hc.Mounts[0].Source != "/h/bots/b1/browser" || hc.Mounts[0].Target != ComputerBrowserPath ||
		hc.Mounts[1].Target != ComputerDownloadsPath || hc.Mounts[0].ReadOnly || hc.Mounts[1].ReadOnly ||
		hc.Mounts[2].Source != "/h/bots/b1/uploads" || hc.Mounts[2].Target != ComputerUploadsPath || !hc.Mounts[2].ReadOnly {
		t.Fatalf("mounts %+v", hc.Mounts)
	}
	if got := strings.Join(comp.Cmd, " "); got != "--proxy icaro-egress:3128 --resolution 1280x800 --profile /computer/browser --downloads /computer/downloads" {
		t.Fatalf("cmd %q", got)
	}
	if !f.containers[att.Proxy].Running || !f.containers[att.Container].Running {
		t.Fatal("both are started")
	}

	// A microVM computer tells its supervisor; a closed profile's proxy
	// sits on the computer's network only.
	s := computerSpec()
	s.ID, s.Runtime, s.Egress = "c_vm", KataRuntime, nil
	f.connected = nil
	att, err = d.Start(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	proxy, comp = f.created[2], f.created[3]
	if !slices.Contains(comp.Cmd, "--microvm") || string(proxy.HostConfig.NetworkMode) != att.Network || len(f.connected) != 0 ||
		!strings.HasSuffix(strings.Join(proxy.Entrypoint, " "), "--allow ") {
		t.Fatalf("closed microVM computer: %+v %+v %v", proxy, comp, f.connected)
	}

	// A coding session's computer with a preview: its proxy also joins
	// the preview network, with no alias, and holds the route (ADR 0053,
	// settled question 2).
	d.PreviewNetwork = "icaro-preview"
	r := computerSpec()
	r.ID, r.Route = "c_sess", "app.localhost:8780=icaro-app-1a2b3c4d-web:3000"
	f.connected = nil
	ratt, err := d.Start(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	proxy = f.created[len(f.created)-2]
	if !strings.HasSuffix(strings.Join(proxy.Entrypoint, " "), "--route app.localhost:8780=icaro-app-1a2b3c4d-web:3000") ||
		!slices.Equal(f.connected, []string{ratt.Network + "=" + ProxyAlias, "icaro-preview="}) {
		t.Fatalf("routed proxy: %v %v", proxy.Entrypoint, f.connected)
	}
	d.PreviewNetwork = ""
	if _, err := d.Start(ctx, r); err == nil || !strings.Contains(err.Error(), "no preview network") {
		t.Fatalf("a route without a preview network: %v", err)
	}

	// A start removes what a crash left of the same computer first.
	before := len(f.removed)
	if _, err := d.Start(ctx, s); err != nil {
		t.Fatal(err)
	}
	if len(f.removed)-before != 2 {
		t.Fatalf("stale containers not removed: %v", f.removed[before:])
	}

	// Stop removes the containers and the network, and tolerates what
	// is gone.
	d.Stop(ctx, att)
	if _, ok := f.containers[att.Container]; ok || f.networks[att.Network] {
		t.Fatal("not stopped")
	}
	d.Stop(ctx, ComputerAttachment{})
}

func TestDockerComputersStartFailures(t *testing.T) {
	ctx := context.Background()
	if _, err := (&DockerComputers{Engine: newComputerFake()}).Start(ctx, ComputerSpec{ID: "c_1"}); err == nil {
		t.Fatal("an incomplete spec is refused")
	}
	noUploads := computerSpec()
	noUploads.Uploads = ""
	if _, err := (&DockerComputers{Engine: newComputerFake()}).Start(ctx, noUploads); err == nil {
		t.Fatal("a spec with no uploads directory is refused")
	}
	boom := errors.New("boom")
	for method, want := range map[string]string{
		"ListByLabel":         "boom",
		"CreateNetwork":       "computer network: boom",
		"EnsureImage":         "boom",
		"CreateContainerOn#1": "create computer proxy: boom",
		"ConnectNetwork":      "attach computer proxy: boom",
		"StartContainer#1":    "start computer proxy: boom",
		"Inspect#1":           "inspect computer proxy: boom",
		"CreateContainerOn#2": "create computer: boom",
		"StartContainer#2":    "start computer: boom",
	} {
		f := newComputerFake()
		f.fail[method] = boom
		d := &DockerComputers{Engine: f, HelperImage: "helper:1", Log: discard()}
		if _, err := d.Start(ctx, computerSpec()); err == nil || err.Error() != want {
			t.Fatalf("%s: %v", method, err)
		}
		if len(f.containers) != 0 || len(f.networks) != 0 {
			t.Fatalf("%s: a failed start leaves %v %v", method, f.containers, f.networks)
		}
	}
	// A routed proxy that cannot join the preview network is removed.
	routed := computerSpec()
	routed.Route = "app.localhost:8780=svc:3000"
	f := newComputerFake()
	f.fail["ConnectNetwork#2"] = boom
	if _, err := (&DockerComputers{Engine: f, HelperImage: "helper:1", PreviewNetwork: "icaro-preview"}).Start(ctx, routed); err == nil ||
		err.Error() != "attach computer proxy to the preview network: boom" || len(f.containers) != 0 {
		t.Fatalf("preview network: %v %v", err, f.containers)
	}
	// A proxy with no address on the computer's network cannot be named.
	d := &DockerComputers{Engine: &noIPEngine{computerFake: newComputerFake()}, HelperImage: "helper:1"}
	if _, err := d.Start(ctx, computerSpec()); err == nil || !strings.Contains(err.Error(), "no address") {
		t.Fatalf("no proxy address: %v", err)
	}
	// A network that cannot be removed is logged, not fatal.
	f = newComputerFake()
	f.fail["RemoveNetwork"] = boom
	f.networks["n"] = true
	(&DockerComputers{Engine: f, Log: discard()}).Stop(ctx, ComputerAttachment{Network: "n"})
}

// noIPEngine reports containers with no addresses.
type noIPEngine struct{ *computerFake }

func (n *noIPEngine) Inspect(ctx context.Context, id string) (docker.State, error) {
	st, err := n.computerFake.Inspect(ctx, id)
	st.IPs = nil
	return st, err
}

func TestDockerComputersPinAliveSweepBridge(t *testing.T) {
	ctx := context.Background()
	f := newComputerFake()
	d := &DockerComputers{Engine: f, HelperImage: "helper:1", Namespace: "ns1"}
	if ref, err := d.Pin(ctx, "computer:latest"); err != nil || ref != "computer:latest@sha256:1" {
		t.Fatalf("pin %q %v", ref, err)
	}
	f.fail["EnsureImage"] = errors.New("pull denied")
	if _, err := d.Pin(ctx, "other:1"); err == nil || !strings.Contains(err.Error(), "computer image other:1: pull denied") {
		t.Fatalf("pin pull: %v", err)
	}
	delete(f.fail, "EnsureImage")
	f.fail["ImageDigest"] = errors.New("gone")
	if _, err := d.Pin(ctx, "computer:latest"); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("pin digest: %v", err)
	}
	delete(f.fail, "ImageDigest")

	keep, err := d.Start(ctx, computerSpec())
	if err != nil {
		t.Fatal(err)
	}
	s := computerSpec()
	s.ID = "c_old"
	stale, err := d.Start(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := d.Alive(ctx, keep.Container); !ok || err != nil {
		t.Fatalf("alive %v %v", ok, err)
	}
	if ok, err := d.Alive(ctx, "missing"); ok || err != nil {
		t.Fatalf("missing is not alive: %v %v", ok, err)
	}
	f.fail["Inspect"] = errors.New("down")
	if _, err := d.Alive(ctx, keep.Container); err == nil {
		t.Fatal("inspect error")
	}
	delete(f.fail, "Inspect")

	// Another home's computer, and a network outside the namespace, are
	// never touched.
	other := &DockerComputers{Engine: f, HelperImage: "helper:1", Namespace: "ns2"}
	foreign, err := other.Start(ctx, computerSpec())
	if err != nil {
		t.Fatal(err)
	}
	f.networks["icaro-computer-ns1-unlabelled"] = true
	if err := d.Sweep(ctx, map[string]bool{"c_ABC": true}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{keep.Container, keep.Proxy, foreign.Container, foreign.Proxy} {
		if _, ok := f.containers[id]; !ok {
			t.Fatalf("%s was swept", id)
		}
	}
	if _, ok := f.containers[stale.Container]; ok || f.networks[stale.Network] || !f.networks[keep.Network] ||
		!f.networks[foreign.Network] || !f.networks["icaro-computer-ns1-unlabelled"] {
		t.Fatalf("sweep left %v %v", f.containers, f.networks)
	}
	f.fail["ListByLabel"] = errors.New("x")
	if err := d.Sweep(ctx, nil); err == nil {
		t.Fatal("list containers error")
	}
	delete(f.fail, "ListByLabel")
	f.fail["ListNetworks"] = errors.New("x")
	if err := d.Sweep(ctx, nil); err == nil {
		t.Fatal("list networks error")
	}
	delete(f.fail, "ListNetworks")
	// An unnamespaced home names its networks plainly.
	if (&DockerComputers{}).NetworkName("c_X") != "icaro-computer-c_x" {
		t.Fatal("bare network name")
	}

	// The bridge runs as the computer's user and relays stdio.
	f.exec = func(o docker.ExecOptions, stdout, stderr io.Writer) (int, error) {
		if strings.Join(o.Cmd, " ") != "icaro computer-bridge" || o.User != "1000:1000" || o.StdinStream == nil {
			t.Errorf("exec %+v", o)
		}
		b, _ := io.ReadAll(o.StdinStream)
		_, _ = stdout.Write(b)
		return 0, nil
	}
	var out strings.Builder
	if err := d.Bridge(ctx, keep.Container, "1000:1000", strings.NewReader("frame"), &out); err != nil || out.String() != "frame" {
		t.Fatalf("bridge %q %v", out.String(), err)
	}
	f.exec = func(_ docker.ExecOptions, _, stderr io.Writer) (int, error) {
		_, _ = stderr.Write([]byte(strings.Repeat("e", 5000)))
		return 1, nil
	}
	if err := d.Bridge(ctx, keep.Container, "u", strings.NewReader(""), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "exited 1") || len(err.Error()) > 4200 {
		t.Fatalf("bridge exit: %v", err)
	}
	f.exec = func(docker.ExecOptions, io.Writer, io.Writer) (int, error) { return -1, errors.New("exec failed") }
	if err := d.Bridge(ctx, keep.Container, "u", strings.NewReader(""), io.Discard); err == nil || err.Error() != "exec failed" {
		t.Fatalf("bridge error: %v", err)
	}
	// The screen is reached the same way, through tcp-relay to x11vnc on
	// the computer's loopback.
	f.exec = func(o docker.ExecOptions, stdout, _ io.Writer) (int, error) {
		if strings.Join(o.Cmd, " ") != "icaro tcp-relay 127.0.0.1:5900" || o.User != "1000:1000" || o.StdinStream == nil {
			t.Errorf("exec %+v", o)
		}
		b, _ := io.ReadAll(o.StdinStream)
		_, _ = stdout.Write(b)
		return 0, nil
	}
	out.Reset()
	if err := d.Desktop(ctx, keep.Container, "1000:1000", strings.NewReader("RFB 003.008\n"), &out); err != nil || out.String() != "RFB 003.008\n" {
		t.Fatalf("desktop %q %v", out.String(), err)
	}
	f.exec = func(docker.ExecOptions, io.Writer, io.Writer) (int, error) { return 2, nil }
	if err := d.Desktop(ctx, keep.Container, "u", strings.NewReader(""), io.Discard); err == nil || !strings.HasPrefix(err.Error(), "the desktop relay exited 2") {
		t.Fatalf("desktop exit: %v", err)
	}
}

// TestComputerRuntime checks the runtime order of ADR 0053, invariant 3.
func TestComputerRuntime(t *testing.T) {
	ctx := context.Background()
	oldDev, oldKata := kvmDevice, kataCheck
	t.Cleanup(func() { kvmDevice, kataCheck = oldDev, oldKata })
	dev := t.TempDir() + "/kvm"
	if err := os.WriteFile(dev, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := &runtimeFake{runtimes: []string{"runc", "runsc"}}
	if rt, err := ComputerRuntime(ctx, e, "runc", false); rt != "runc" || err != nil {
		t.Fatalf("a named runtime is kept: %q %v", rt, err)
	}
	kvmDevice, kataCheck = dev, func(context.Context) error { return nil }
	if rt, _ := ComputerRuntime(ctx, e, "", false); rt != KataRuntime {
		t.Fatalf("Kata first: %q", rt)
	}
	kataCheck = func(context.Context) error { return errors.New("no VT-x") }
	if rt, _ := ComputerRuntime(ctx, e, "", false); rt != "runsc" {
		t.Fatalf("then runsc: %q", rt)
	}
	e.runtimes = []string{"runc"}
	if rt, _ := ComputerRuntime(ctx, e, "", true); rt != "runc" {
		t.Fatalf("Docker Desktop has neither: %q", rt)
	}
	if _, err := ComputerRuntime(ctx, e, "", false); !errors.Is(err, ErrNoComputerRuntime) {
		t.Fatalf("elsewhere runc is never implied: %v", err)
	}
	e.list = errors.New("down")
	if _, err := ComputerRuntime(ctx, e, "", false); err == nil || err.Error() != "down" {
		t.Fatalf("info error: %v", err)
	}
}

func TestLimitWriter(t *testing.T) {
	var b strings.Builder
	w := &limitWriter{w: &b, n: 3}
	for _, s := range []string{"ab", "cd", "ef"} {
		if n, err := w.Write([]byte(s)); n != 2 || err != nil {
			t.Fatal(n, err)
		}
	}
	if b.String() != "abc" {
		t.Fatalf("%q", b.String())
	}
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
