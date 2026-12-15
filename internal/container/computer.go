package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/mount"

	"icaro/internal/container/docker"
	"icaro/internal/container/sandbox"
)

// Computer labels and paths (ADR 0053). Every container and network of a
// computer carries LabelComputer, whose value is the namespace and the
// computer's id, and LabelComputerNS, the namespace alone, so one Ícaro
// home finds what it left behind and never touches another's.
const (
	LabelComputer   = "icaro.computer"
	LabelComputerNS = "icaro.computer.ns"
	// LabelComputerRole is "computer" or "proxy".
	LabelComputerRole = "icaro.computer.role"

	// ComputerBrowserPath and ComputerDownloadsPath are where a computer
	// sees its browser profile and its downloads (internal/computer/host),
	// and ComputerUploadsPath the files staged for it to upload, which it
	// cannot change.
	ComputerBrowserPath   = "/computer/browser"
	ComputerDownloadsPath = "/computer/downloads"
	ComputerUploadsPath   = "/computer/uploads"
	// computerHome is the image user's home: a tmpfs, so nothing Chrome
	// writes outside its profile survives a stop.
	computerHome = "/home/computer"
)

// ComputerEngine is the Docker surface a computer needs.
type ComputerEngine interface {
	Engine
	RemoveNetwork(ctx context.Context, name string) error
	ListNetworks(ctx context.Context, prefix string) ([]docker.NetworkInfo, error)
	Exec(ctx context.Context, id string, o docker.ExecOptions, stdout, stderr io.Writer) (int, error)
}

// ComputerSpec is one computer to start.
type ComputerSpec struct {
	// ID is the computer's id (store.ComputerRow.ID).
	ID string
	// Image is the pinned image reference.
	Image   string
	Runtime string
	// Resolution is WIDTHxHEIGHT; ShmBytes sizes /dev/shm.
	Resolution string
	ShmBytes   int64
	Limits     sandbox.Limits
	// Egress is the computer profile's allowlist, in
	// netguard.ParseComputerRule's grammar; empty reaches no website.
	Egress []string
	// Browser, Downloads and Uploads are the host directories of the
	// browser profile, of finished downloads and of staged uploads.
	Browser, Downloads, Uploads string
	// User is the uid:gid the computer runs as, which owns Browser and
	// Downloads.
	User string
	// Route, for a coding session's computer, maps its preview's address
	// to the preview's service, "host:port=service:port" (ADR 0053,
	// settled question 2): the proxy also joins the preview network and
	// dials that service, and only it, for that address.
	Route string
}

// ComputerAttachment is what a started computer holds.
type ComputerAttachment struct {
	Container string
	Proxy     string
	Network   string
}

// DockerComputers starts computers (ADR 0053): for each, an internal
// network, an egress proxy in computer mode with the address guard and the
// port policy, and the computer container under the baseline. The
// computer joins its own network only, so it reaches nothing but its
// proxy: not its bot's agent container, other computers, previews or the
// daemon.
type DockerComputers struct {
	Engine ComputerEngine
	// HelperImage and HelperBinary give the image that runs the proxy, as
	// for DockerEgress.
	HelperImage  string
	HelperBinary string
	// OutsideNetwork is the network a proxy reaches the world on.
	OutsideNetwork string
	// PreviewNetwork is the network previews' services join
	// (preview.Network), which the proxy of a computer with a route joins.
	PreviewNetwork string
	// Namespace scopes names and labels (see Namespace).
	Namespace string
	Log       *slog.Logger
}

// prefix starts the name of every network and container of this home's
// computers.
func (d *DockerComputers) prefix() string {
	if d.Namespace == "" {
		return "icaro-computer-"
	}
	return "icaro-computer-" + d.Namespace + "-"
}

// NetworkName is the internal network of computer id.
func (d *DockerComputers) NetworkName(id string) string { return d.prefix() + strings.ToLower(id) }

// key is the LabelComputer value of computer id.
func (d *DockerComputers) key(id string) string { return d.Namespace + "/" + id }

func (d *DockerComputers) labels(id, role string) map[string]string {
	return map[string]string{LabelComputer: d.key(id), LabelComputerNS: d.Namespace, LabelComputerRole: role}
}

// Pin pulls ref when it is missing and returns the reference of the exact
// image it names: its repository digest, or its image id when it has none
// (an image built here).
func (d *DockerComputers) Pin(ctx context.Context, ref string) (string, error) {
	if err := d.Engine.EnsureImage(ctx, ref); err != nil {
		return "", fmt.Errorf("computer image %s: %w", ref, err)
	}
	digest, err := d.Engine.ImageDigest(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("computer image %s: %w", ref, err)
	}
	return digest, nil
}

// Start creates the network, the proxy and the computer, and starts them.
// Whatever it created is removed again when a step fails.
func (d *DockerComputers) Start(ctx context.Context, s ComputerSpec) (att ComputerAttachment, err error) {
	if s.ID == "" || s.Image == "" || s.Browser == "" || s.Downloads == "" || s.Uploads == "" {
		return ComputerAttachment{}, errors.New("computer spec: id, image and directories are required")
	}
	att.Network = d.NetworkName(s.ID)
	defer func() {
		if err != nil {
			d.Stop(context.WithoutCancel(ctx), att)
		}
	}()
	// A crash can leave this computer's containers behind under the same
	// names.
	if err = d.removeContainers(ctx, s.ID); err != nil {
		return att, err
	}
	if err = d.Engine.CreateNetwork(ctx, att.Network, true, d.labels(s.ID, "network")); err != nil {
		return att, fmt.Errorf("computer network: %w", err)
	}
	if att.Proxy, err = d.startProxy(ctx, s, att.Network); err != nil {
		return att, err
	}
	st, err := d.Engine.Inspect(ctx, att.Proxy)
	if err != nil {
		return att, fmt.Errorf("inspect computer proxy: %w", err)
	}
	ip := st.IPs[att.Network]
	if ip == "" {
		return att, errors.New("the computer proxy has no address on the computer's network")
	}
	spec := d.computerSpec(s, att.Network, ip)
	if att.Container, err = d.Engine.CreateContainerOn(ctx, spec, docker.NetSpec{Network: att.Network}); err != nil {
		return att, fmt.Errorf("create computer: %w", err)
	}
	if err = d.Engine.StartContainer(ctx, att.Container); err != nil {
		return att, fmt.Errorf("start computer: %w", err)
	}
	if d.Log != nil {
		d.Log.Info("computer started", "computer", s.ID, "runtime", s.Runtime, "egress", strings.Join(s.Egress, ","))
	}
	return att, nil
}

// startProxy starts the computer's egress proxy. With an empty allowlist
// it sits on the computer's network only and refuses everything, so the
// browser gets a clear refusal rather than a missing proxy.
func (d *DockerComputers) startProxy(ctx context.Context, s ComputerSpec, network string) (string, error) {
	image, err := ensureHelperImage(ctx, d.Engine, d.HelperImage, d.HelperBinary)
	if err != nil {
		return "", err
	}
	outside := d.OutsideNetwork
	if outside == "" {
		outside = "bridge"
	}
	first := outside
	if len(s.Egress) == 0 {
		first = network
	}
	hc := sandbox.Baseline(sandbox.BaselineOptions{
		NetworkMode: first,
		TmpfsHome:   true,
		Limits:      sandbox.Limits{MemoryBytes: 128 << 20, NanoCPUs: 5e8, Pids: 128, NoFile: 4096},
	})
	hc.RestartPolicy.Name = "unless-stopped"
	entry := []string{"/icaro", "egress-proxy", "--computer", "--listen", fmt.Sprintf(":%d", ProxyPort),
		"--allow", strings.Join(s.Egress, ",")}
	if s.Route != "" {
		if d.PreviewNetwork == "" {
			return "", errors.New("the computer has a preview route but no preview network is configured")
		}
		entry = append(entry, "--route", s.Route)
	}
	spec := docker.Spec{
		Name:       network + "-proxy",
		Image:      image,
		Entrypoint: entry,
		User:       "65534:65534",
		Labels:     d.labels(s.ID, "proxy"),
		HostConfig: hc,
	}
	ns := docker.NetSpec{Network: first}
	if first == network {
		ns.Aliases = []string{ProxyAlias}
	}
	id, err := d.Engine.CreateContainerOn(ctx, spec, ns)
	if err != nil {
		return "", fmt.Errorf("create computer proxy: %w", err)
	}
	if first != network {
		if err := d.Engine.ConnectNetwork(ctx, network, id, []string{ProxyAlias}); err != nil {
			_ = d.Engine.RemoveContainer(ctx, id)
			return "", fmt.Errorf("attach computer proxy: %w", err)
		}
	}
	if s.Route != "" {
		// No alias: the proxy is only a client on the preview network,
		// and its route names the one service it dials there.
		if err := d.Engine.ConnectNetwork(ctx, d.PreviewNetwork, id, nil); err != nil {
			_ = d.Engine.RemoveContainer(ctx, id)
			return "", fmt.Errorf("attach computer proxy to the preview network: %w", err)
		}
	}
	if err := d.Engine.StartContainer(ctx, id); err != nil {
		_ = d.Engine.RemoveContainer(ctx, id)
		return "", fmt.Errorf("start computer proxy: %w", err)
	}
	return id, nil
}

// computerSpec is the computer container: the baseline, its own network
// only, the proxy named in /etc/hosts (another runtime cannot use
// Docker's DNS), the three directories, uploads read-only, and a tmpfs
// home.
func (d *DockerComputers) computerSpec(s ComputerSpec, network, proxyIP string) docker.Spec {
	mounts := []mount.Mount{
		{Type: mount.TypeBind, Source: s.Browser, Target: ComputerBrowserPath},
		{Type: mount.TypeBind, Source: s.Downloads, Target: ComputerDownloadsPath},
		{Type: mount.TypeBind, Source: s.Uploads, Target: ComputerUploadsPath, ReadOnly: true},
	}
	hc := sandbox.Baseline(sandbox.BaselineOptions{Limits: s.Limits, Mounts: mounts, NetworkMode: network, Runtime: s.Runtime})
	// The image's entrypoint is tini already.
	noInit := false
	hc.Init = &noInit
	hc.ShmSize = s.ShmBytes
	hc.Tmpfs[computerHome] = "rw,nosuid,nodev,size=256m,mode=1777"
	hc.ExtraHosts = []string{ProxyAlias + ":" + proxyIP}
	cmd := []string{"--proxy", fmt.Sprintf("%s:%d", ProxyAlias, ProxyPort), "--resolution", s.Resolution,
		"--profile", ComputerBrowserPath, "--downloads", ComputerDownloadsPath}
	if IsMicroVM(s.Runtime) {
		cmd = append(cmd, "--microvm")
	}
	return docker.Spec{
		Name:       network,
		Image:      s.Image,
		Cmd:        cmd,
		User:       s.User,
		Env:        []string{"HOME=" + computerHome, "LANG=C.UTF-8"},
		Labels:     d.labels(s.ID, "computer"),
		HostConfig: hc,
	}
}

// Stop removes a computer's container, proxy and network. The browser
// profile and downloads on the host stay. It is best effort: what is
// already gone is no error.
func (d *DockerComputers) Stop(ctx context.Context, att ComputerAttachment) {
	for _, id := range []string{att.Container, att.Proxy} {
		if id != "" {
			_ = d.Engine.RemoveContainer(ctx, id)
		}
	}
	if att.Network != "" {
		if err := d.Engine.RemoveNetwork(ctx, att.Network); err != nil && d.Log != nil {
			d.Log.Warn("remove computer network", "network", att.Network, "err", err)
		}
	}
}

// removeContainers removes every container of computer id.
func (d *DockerComputers) removeContainers(ctx context.Context, id string) error {
	ids, err := d.Engine.ListByLabel(ctx, map[string]string{LabelComputer: d.key(id)})
	if err != nil {
		return err
	}
	for _, c := range ids {
		_ = d.Engine.RemoveContainer(ctx, c)
	}
	return nil
}

// Alive reports whether the container runs.
func (d *DockerComputers) Alive(ctx context.Context, container string) (bool, error) {
	st, err := d.Engine.Inspect(ctx, container)
	if err != nil {
		return false, err
	}
	return st.Exists && st.Running, nil
}

// Sweep removes the containers and networks of this home's computers
// whose id keep does not hold: what a crash left behind.
func (d *DockerComputers) Sweep(ctx context.Context, keep map[string]bool) error {
	ids, err := d.Engine.ListByLabel(ctx, map[string]string{LabelComputerNS: d.Namespace})
	if err != nil {
		return err
	}
	for _, id := range ids {
		st, err := d.Engine.Inspect(ctx, id)
		if err != nil || !st.Exists {
			continue
		}
		owner, ok := strings.CutPrefix(st.Labels[LabelComputer], d.Namespace+"/")
		if ok && keep[owner] {
			continue
		}
		_ = d.Engine.RemoveContainer(ctx, id)
	}
	nets, err := d.Engine.ListNetworks(ctx, d.prefix())
	if err != nil {
		return err
	}
	for _, n := range nets {
		owner, ok := strings.CutPrefix(n.Labels[LabelComputer], d.Namespace+"/")
		if n.Labels[LabelComputerNS] != d.Namespace || (ok && keep[owner]) {
			continue
		}
		_ = d.Engine.RemoveNetwork(ctx, n.Name)
	}
	return nil
}

// Bridge connects in and out to the supervisor of a running computer
// through `icaro computer-bridge`, run as user: the only way into the
// computer (ADR 0053, invariant 5). It returns when the bridge ends or
// ctx is done.
func (d *DockerComputers) Bridge(ctx context.Context, container, user string, in io.Reader, out io.Writer) error {
	return d.relay(ctx, container, user, []string{"icaro", "computer-bridge"}, "the computer bridge", in, out)
}

// Desktop connects in and out to a running computer's x11vnc, on its
// loopback, through `icaro tcp-relay`, run as user (ADR 0056). It returns
// when the relay ends or ctx is done.
func (d *DockerComputers) Desktop(ctx context.Context, container, user string, in io.Reader, out io.Writer) error {
	return d.relay(ctx, container, user, []string{"icaro", "tcp-relay", "127.0.0.1:5900"}, "the desktop relay", in, out)
}

// relay runs cmd in a computer with in and out as its stdio.
func (d *DockerComputers) relay(ctx context.Context, container, user string, cmd []string, what string, in io.Reader, out io.Writer) error {
	var stderr strings.Builder
	code, err := d.Engine.Exec(ctx, container, docker.ExecOptions{
		Cmd: cmd, User: user, Workdir: "/", StdinStream: in,
	}, out, &limitWriter{w: &stderr, n: 4096})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s exited %d: %s", what, code, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// limitWriter keeps the first n bytes written to it.
type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// KataRuntime is Kata Containers' containerd shim (ADR 0048).
const KataRuntime = "io.containerd.kata.v2"

// ErrNoComputerRuntime reports a host with no runtime a computer may
// default to: runc is used only when a profile names it.
var ErrNoComputerRuntime = errors.New("this host has neither Kata Containers (a usable /dev/kvm and `kata-runtime check`) nor gVisor (runsc registered with Docker), so a computer profile must name its runtime; set runtime: runc to accept the weaker boundary of a plain container")

// ComputerRuntime is the runtime of a computer profile (ADR 0053,
// invariant 3): the one it names; else Kata where it works, else runsc
// where Docker has it; else, on Docker Desktop, which has neither, runc
// inside Docker Desktop's VM.
func ComputerRuntime(ctx context.Context, e RuntimeEngine, configured string, dockerDesktop bool) (string, error) {
	if configured != "" {
		return configured, nil
	}
	if checkKVM() == nil && kataCheck(ctx) == nil {
		return KataRuntime, nil
	}
	registered, err := e.Runtimes(ctx)
	if err != nil {
		return "", err
	}
	switch {
	case slices.Contains(registered, "runsc"):
		return "runsc", nil
	case dockerDesktop:
		return "runc", nil
	}
	return "", ErrNoComputerRuntime
}
