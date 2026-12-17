//go:build integration

package host

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icaro/internal/computer/cdp"
)

// TestComputerImage runs the computer image under the container baseline
// on an internal network and drives its browser through `icaro
// computer-bridge`: the DevTools pipe works with the policy file in force,
// the policy blocks the non-web schemes, and nothing listens on TCP but
// x11vnc on the loopback (ADR 0053). It needs ICARO_TEST_COMPUTER_IMAGE
// (make image-computer), and runs on ICARO_TEST_RUNTIME when set.
func TestComputerImage(t *testing.T) {
	image := os.Getenv("ICARO_TEST_COMPUTER_IMAGE")
	if image == "" {
		t.Skip("set ICARO_TEST_COMPUTER_IMAGE (make image-computer)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	name := "icaro-test-computer-" + hex.EncodeToString(suffix)
	docker(t, ctx, "network", "create", "--internal", name)
	t.Cleanup(func() { _ = dockerCmd(context.Background(), "network", "rm", name).Run() })

	// The computer runs as the host user, as the daemon runs it
	// (computer.Manager.User), so what Chrome writes to the profile is the
	// test's own to remove, whatever its uid.
	user := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	dir := t.TempDir()
	for _, d := range []string{"browser", "downloads"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"run", "-d", "--name", name, "--network", name, "--read-only", "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--user", user, "-e", "HOME=/home/computer", "--tmpfs", "/tmp:rw,nosuid,nodev,size=256m",
		"--tmpfs", "/home/computer:rw,nosuid,nodev,size=256m,mode=1777", "--shm-size", "1g", "--memory", "2g", "--pids-limit", "1024",
		"-v", filepath.Join(dir, "browser") + ":" + ProfileDir, "-v", filepath.Join(dir, "downloads") + ":" + DownloadsDir}
	if rt := os.Getenv("ICARO_TEST_RUNTIME"); rt != "" {
		args = append(args, "--runtime", rt)
	}
	// The proxy is unreachable: this test opens no website.
	args = append(args, image, "--proxy", "127.0.0.1:9", "--resolution", "1280x800")
	docker(t, ctx, args...)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := dockerCmd(context.Background(), "logs", name).CombinedOutput()
			t.Logf("computer logs:\n%s", out)
		}
		_ = dockerCmd(context.Background(), "rm", "-f", name).Run()
	})

	deadline := time.Now().Add(60 * time.Second)
	for dockerCmd(ctx, "exec", name, "test", "-S", Socket).Run() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the supervisor's socket did not appear")
		}
		time.Sleep(250 * time.Millisecond)
	}

	bridge := dockerCmd(ctx, "exec", "-i", "-u", user, name, "icaro", "computer-bridge")
	stdin, err := bridge.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := bridge.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	bridge.Stderr = os.Stderr
	if err := bridge.Start(); err != nil {
		t.Fatal(err)
	}
	c := cdp.NewClient(struct {
		io.Reader
		io.WriteCloser
	}{stdout, stdin})
	defer func() { _ = c.Close(); _ = bridge.Wait() }()
	go func() {
		for range c.Events() {
		}
	}()

	// The browser may still be starting when the bridge connects.
	var version struct{ Product string }
	for {
		err := c.Call(ctx, "", "Browser.getVersion", nil, &version)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Browser.getVersion: %v", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !strings.Contains(version.Product, "Chrom") {
		t.Fatalf("product %q", version.Product)
	}

	var target struct{ TargetID string }
	if err := c.Call(ctx, "", "Target.createTarget", map[string]string{"url": "about:blank"}, &target); err != nil {
		t.Fatal(err)
	}
	var attached struct{ SessionID string }
	if err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached); err != nil {
		t.Fatal(err)
	}
	if err := c.Call(ctx, attached.SessionID, "Page.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	// The policy file blocks every scheme but the web's: each opens in a
	// tab of its own and ends on Chrome's error page, which names the URL
	// it could not reach.
	for _, u := range []string{"file:///etc/passwd", "chrome://version", "chrome://settings", "view-source:https://example.com/",
		"devtools://devtools/bundled/inspector.html"} {
		var tab struct{ TargetID string }
		if err := c.Call(ctx, "", "Target.createTarget", map[string]string{"url": u}, &tab); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		var session struct{ SessionID string }
		if err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tab.TargetID, "flatten": true}, &session); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		var tree struct {
			FrameTree struct {
				Frame struct{ URL, UnreachableURL string }
			}
		}
		for i := 0; i < 40 && tree.FrameTree.Frame.UnreachableURL == ""; i++ {
			time.Sleep(250 * time.Millisecond)
			if err := c.Call(ctx, session.SessionID, "Page.getFrameTree", nil, &tree); err != nil {
				t.Fatalf("%s: %v", u, err)
			}
		}
		if tree.FrameTree.Frame.UnreachableURL == "" {
			t.Errorf("%s: not blocked: %+v", u, tree.FrameTree.Frame)
		}
	}

	// Nothing listens on TCP but x11vnc on the loopback.
	out, err := dockerCmd(ctx, "exec", name, "sh", "-c", "cat /proc/net/tcp; cat /proc/net/tcp6 2>/dev/null || true").Output()
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 4 || f[3] != "0A" { // 0A is LISTEN
			continue
		}
		switch {
		case f[1] == "0100007F:170C", f[1] == "00000000000000000000000001000000:170C": // 127.0.0.1:5900, [::1]:5900
		case strings.HasPrefix(f[1], "0B00007F:"):
			// 127.0.0.11: Docker's embedded DNS on a user-defined network,
			// which Docker serves inside the namespace.
		default:
			t.Errorf("something listens on %s", f[1])
		}
	}
}

func docker(t *testing.T, ctx context.Context, args ...string) {
	t.Helper()
	if out, err := dockerCmd(ctx, args...).CombinedOutput(); err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func dockerCmd(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "docker", args...) //nolint:gosec // the test's own container and arguments
}
