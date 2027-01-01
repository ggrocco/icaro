package container

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"icaro/internal/container/docker"
)

// racyEngine is fakeEngine made safe for concurrent callers, refusing a
// container name already in use as Docker does, and slow to create, so
// concurrent Ensure calls overlap.
type racyEngine struct {
	*fakeEngine
	mu sync.Mutex
}

func (r *racyEngine) CreateNetwork(ctx context.Context, name string, internal bool, l map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeEngine.CreateNetwork(ctx, name, internal, l)
}

func (r *racyEngine) EnsureImage(ctx context.Context, ref string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeEngine.EnsureImage(ctx, ref)
}

func (r *racyEngine) ListByLabel(ctx context.Context, l map[string]string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeEngine.ListByLabel(ctx, l)
}

func (r *racyEngine) Inspect(ctx context.Context, id string) (docker.State, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeEngine.Inspect(ctx, id)
}

func (r *racyEngine) RemoveContainer(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeEngine.RemoveContainer(ctx, id)
}

func (r *racyEngine) CreateContainerOn(ctx context.Context, spec docker.Spec, ns docker.NetSpec) (string, error) {
	time.Sleep(20 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.containers[spec.Name]; ok {
		return "", fmt.Errorf("Conflict. The container name %q is already in use", "/"+spec.Name)
	}
	return r.fakeEngine.CreateContainerOn(ctx, spec, ns)
}

func (r *racyEngine) ConnectNetwork(ctx context.Context, network, id string, aliases []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeEngine.ConnectNetwork(ctx, network, id, aliases)
}

func (r *racyEngine) StartContainer(ctx context.Context, id string) error {
	time.Sleep(10 * time.Millisecond)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeEngine.StartContainer(ctx, id)
}

// Runs of one profile start together; each asks for its proxy at once.
// They must share one, not fail on its name (regression: e2e
// TestChecksReportCancelledTimedOutAndParkedRuns).
func TestEnsureConcurrentCallersShareOneProxy(t *testing.T) {
	f := &racyEngine{fakeEngine: newFake()}
	dir := t.TempDir()
	eg := &DockerEgress{Engine: f, HelperImage: "helper:1", InjectDir: func(string) string { return dir }}
	const n = 4
	errs := make(chan error, n)
	for range n {
		go func() {
			_, err := eg.Ensure(context.Background(), "workflow", nil)
			errs <- err
		}()
	}
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if len(f.created) != 1 {
		t.Fatalf("one proxy, created once: %d", len(f.created))
	}
}
func TestEnsureWaitHonoursContext(t *testing.T) {
	eg := &DockerEgress{Engine: newFake(), HelperImage: "helper:1"}
	release := eg.hold()
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := eg.Ensure(ctx, "p", []string{"a.com"}); err == nil {
		t.Fatal("a cancelled wait for another Ensure fails")
	}
}
