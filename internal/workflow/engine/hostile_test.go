//go:build unix

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"icaro/internal/container/docker"
	"icaro/internal/store"
)

// A file: output is read on the host from the run's worktree, which the
// steps (parallel ones included) write. Only a regular file inside the
// worktree, within the output limit, is read; nothing there can block
// the engine.
func TestFileCaptureRefusesHostileFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.cfg.OutputLimit = 1 << 10
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("TOKEN=x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.docker.OnStart = func(c *docker.FakeContainer) docker.Behavior {
		dir := c.Spec.HostConfig.Mounts[0].Source
		var err error
		switch c.Spec.Labels[LabelStep] {
		case "plant":
			err = syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600)
			if err == nil {
				err = os.Symlink("/dev/zero", filepath.Join(dir, "zero"))
			}
			if err == nil {
				err = os.Symlink(outside, filepath.Join(dir, "abs"))
			}
			if err == nil {
				err = os.Symlink("../outside", filepath.Join(dir, "rel"))
			}
			if err == nil {
				err = os.Mkdir(filepath.Join(dir, "adir"), 0o700)
			}
			if err == nil {
				var big *os.File
				if big, err = os.Create(filepath.Join(dir, "big")); err == nil {
					err = big.Truncate(1<<10 + 1)
					_ = big.Close()
				}
			}
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, "ok.txt"), []byte(" fine \n"), 0o600)
			}
			if err == nil {
				err = os.Symlink("ok.txt", filepath.Join(dir, "ok-link"))
			}
		}
		if err != nil {
			t.Error(err)
			return docker.Behavior{ExitCode: 1}
		}
		return docker.Behavior{}
	}
	steps := map[string]string{
		"fifo": "not a regular file (a named pipe)", "zero": "escapes", "abs": "escapes", "rel": "escapes",
		"adir": "not a regular file (a directory)", "big": "exceeds the size limit of 1024 bytes",
	}
	yaml := "version: 1\nname: hostile\nsteps:\n  - id: plant\n    image: img\n    outputs: { ok: file:ok.txt, link: file:ok-link }\n"
	for id := range steps {
		yaml += "  - id: read-" + id + "\n    image: img\n    needs: [plant]\n    outputs: { x: \"file:" + id + "\" }\n"
	}
	run := f.enqueue(yaml, nil)
	_, stop := f.start()
	defer stop()
	f.wait(run.ID, store.RunFailed)
	if outs := f.outputs(run.ID, "plant"); outs["ok"] != "fine" || outs["link"] != "fine" {
		t.Fatalf("regular files and in-tree symlinks are read: %v %s", outs, f.dump(run.ID))
	}
	for id, msg := range steps {
		r := f.step(run.ID, "read-"+id)
		if r.Status != store.StepFailed || !strings.HasPrefix(r.Error, "output x: file "+id+": ") || !strings.Contains(r.Error, msg) {
			t.Errorf("%s: %s %q, want %q", id, r.Status, r.Error, msg)
		}
	}
}
