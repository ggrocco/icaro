// Package host is a computer's supervisor and bridge, the in-image side of
// ADR 0053. `icaro computer-host` runs under tini in the computer
// container: it starts the display, the window manager, the VNC server on
// the container's loopback and Chrome, holds Chrome's DevTools pipe, and
// relays it to the daemon through a 0600 Unix socket. `icaro
// computer-bridge`, run by the daemon with `docker exec -i`, joins that
// socket to its stdio. Nothing listens on a network.
package host

import (
	"fmt"
	"strings"
)

// Paths inside the computer image.
const (
	// SocketDir holds the supervisor's socket; the directory is 0700.
	SocketDir = "/tmp/icaro-computer"
	// Socket is where the bridge reaches the supervisor.
	Socket = SocketDir + "/supervisor.sock"
	// ProfileDir is Chrome's user data directory, the owner's browser
	// profile mounted from the host.
	ProfileDir = "/computer/browser"
	// DownloadsDir receives downloads, mounted from the host.
	DownloadsDir = "/computer/downloads"
	// Display is the X display the computer draws on.
	Display = ":99"
	// VNCPort is x11vnc's port on the container's loopback.
	VNCPort = 5900
)

// Config is what the supervisor runs.
type Config struct {
	// Resolution is the screen, WIDTHxHEIGHT.
	Resolution string
	// Proxy is the computer's egress proxy, host:port; every request of
	// the browser goes through it, loopback included.
	Proxy string
	// Profile and Downloads are Chrome's directories.
	Profile, Downloads string
	// Socket is where the daemon's bridge connects.
	Socket string
	// MicroVM is set under a microVM runtime (ADR 0048); without one, the
	// container is the browser's only boundary and the log says so.
	MicroVM bool

	// The programs, by name or path; tests point them at stand-ins.
	Xvfb, WindowManager, VNC, Browser string
}

// Defaults fills the programs and paths left empty.
func (c Config) Defaults() Config {
	set := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	set(&c.Resolution, "1920x1080")
	set(&c.Profile, ProfileDir)
	set(&c.Downloads, DownloadsDir)
	set(&c.Socket, Socket)
	set(&c.Xvfb, "Xvfb")
	set(&c.WindowManager, "openbox")
	set(&c.VNC, "x11vnc")
	set(&c.Browser, "icaro-browser")
	return c
}

// XvfbArgs starts the display with no TCP or filesystem socket; local
// clients use the abstract socket.
func XvfbArgs(c Config) []string {
	return []string{Display, "-screen", "0", c.Resolution + "x24", "-nolisten", "tcp", "-nolisten", "unix", "-ac"}
}

// VNCArgs serves the display on the container's loopback only, with no
// clipboard exchange (-nosel): people see and drive the screen through
// the daemon's relay, which filters their input (ADR 0056).
func VNCArgs() []string {
	return []string{"-display", Display, "-localhost", "-rfbport", fmt.Sprint(VNCPort), "-forever", "-shared", "-nopw", "-quiet",
		"-noxdamage", "-nosel"}
}

// ChromeArgs are the browser's flags (ADR 0053): DevTools over a pipe and
// never a port, every request through the proxy with nothing bypassing
// it, no QUIC and no WebRTC UDP outside the proxy, and no background
// traffic of Chrome's own. The sandbox needs namespaces the container
// baseline forbids, so the container (and the microVM, where there is
// one) is the browser's boundary, as ADR 0048 explains.
func ChromeArgs(c Config) []string {
	return []string{
		"--no-sandbox",
		"--remote-debugging-pipe",
		"--user-data-dir=" + c.Profile,
		"--proxy-server=http://" + c.Proxy,
		"--proxy-bypass-list=<-loopback>",
		"--disable-quic",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--disable-default-apps",
		"--no-first-run",
		"--no-default-browser-check",
		"--password-store=basic",
		"--window-position=0,0",
		"--window-size=" + strings.Replace(c.Resolution, "x", ",", 1),
		"--start-maximized",
		"about:blank",
	}
}
