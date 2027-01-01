package session

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/cgi" //nolint:gosec // serves git http-backend to the test; Go is far past the Httpoxy fix
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

const readToken = "ghs_readonlytoken0123456789" //nolint:gosec // a fake token the test looks for on disk

// privateGit serves the bare repository dir over smart HTTP, only to a
// request with the App token, and counts what it saw.
func privateGit(t *testing.T, dir string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	var denied atomic.Int32
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+readToken))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != want {
			denied.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "private", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &denied
}

type fakeRepoAuth struct {
	header string
	err    error
	asked  []string
}

func (f *fakeRepoAuth) FetchHeader(_ context.Context, source string) (string, error) {
	f.asked = append(f.asked, source)
	return f.header, f.err
}

func TestRepoWorktreeAuthorizedFetch(t *testing.T) {
	e := newQuietEnv(t, 4)
	ctx := context.Background()
	commitFile(t, e.repo, "README", "secret v1")
	root := t.TempDir()
	bare := filepath.Join(root, "acme", "app.git")
	if _, err := gitSource(ctx, root, "clone", "--bare", "--quiet", e.repo, bare); err != nil {
		t.Fatal(err)
	}
	srv, denied := privateGit(t, root)
	ref := srv.URL + "/acme/app.git"

	ws, err := e.m.StartRun(ctx, "R1", "")
	if err != nil {
		t.Fatal(err)
	}
	// Without credentials a private repository fails in git's words.
	if _, err := e.m.RepoWorktree(ctx, ws.SessionID, ref, "main"); err == nil || denied.Load() == 0 {
		t.Fatal("a private repository needs the token:", err)
	}
	// An authorizer that cannot help falls back to no header.
	auth := &fakeRepoAuth{err: errors.New("not installed")}
	e.m.o.RepoAuth = auth
	if _, err := e.m.RepoWorktree(ctx, ws.SessionID, ref, "main"); err == nil || len(auth.asked) != 1 || auth.asked[0] != ref {
		t.Fatal(err, auth.asked)
	}
	auth.err, auth.header = nil, "Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+readToken))
	p, err := e.m.RepoWorktree(ctx, ws.SessionID, ref, "main")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(p, "README")); string(b) != "secret v1" {
		t.Fatalf("%q", b)
	}
	// A later run fetches with a fresh header.
	commitFile(t, e.repo, "README", "secret v2")
	if _, err := gitSource(ctx, e.repo, "push", "--quiet", bare, "main"); err != nil {
		t.Fatal(err)
	}
	ws2, _ := e.m.StartRun(ctx, "R2", "")
	p2, err := e.m.RepoWorktree(ctx, ws2.SessionID, ref, "main")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(p2, "README")); string(b) != "secret v2" {
		t.Fatalf("%q", b)
	}
	// The token is nowhere on disk: not in the cache's config or remotes,
	// nor in the worktrees.
	err = filepath.WalkDir(e.m.layout.Repos(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path) //nolint:gosec // the test's own temporary cache
		if err == nil && (strings.Contains(string(b), readToken) || strings.Contains(string(b), "extraHeader")) {
			t.Errorf("credential in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{p, p2} {
		if out, _ := git(ctx, dir, "config", "--list", "--show-origin"); strings.Contains(out, readToken) {
			t.Fatal("worktree config:", out)
		}
	}
	if len(auth.asked) != 3 {
		t.Fatal("asked once per fetch:", auth.asked)
	}
}
