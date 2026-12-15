package computer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"icaro/internal/mcp"
	"icaro/internal/safefile"
	"icaro/internal/store"
)

// fakeWorkspaces stands in for the session manager's workspace files.
type fakeWorkspaces struct {
	root string
	mu   sync.Mutex
	err  error
}

func (w *fakeWorkspaces) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.err = err
}

func (w *fakeWorkspaces) failure() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *fakeWorkspaces) SaveBotFile(botID, dir, name string, src io.Reader, limit int64) (string, error) {
	if err := w.failure(); err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(src, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > limit {
		return "", errors.New("too big")
	}
	d := filepath.Join(w.root, botID, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	return dir + "/" + name, os.WriteFile(filepath.Join(d, name), b, 0o600)
}

func (w *fakeWorkspaces) CopyBotFile(botID, file string, dst io.Writer, limit int64) (int64, error) {
	if err := w.failure(); err != nil {
		return 0, err
	}
	p := filepath.Join(w.root, botID, strings.TrimPrefix(strings.TrimPrefix(file, "/workspace"), "/"))
	if fi, err := os.Stat(p); err == nil && !fi.Mode().IsRegular() {
		return 0, safefile.ErrNotRegular
	}
	b, err := os.ReadFile(p) //nolint:gosec // the test's own temp dir
	if err != nil {
		return 0, err
	}
	if int64(len(b)) > limit {
		return 0, safefile.ErrTooLarge
	}
	n, err := dst.Write(b)
	return int64(n), err
}

func (w *fakeWorkspaces) SaveSessionFile(_ context.Context, id, dir, name string, src io.Reader, limit int64) (string, error) {
	return w.SaveBotFile(id, dir, name, src, limit)
}

func (w *fakeWorkspaces) CopySessionFile(_ context.Context, id, file string, dst io.Writer, limit int64) (int64, error) {
	return w.CopyBotFile(id, file, dst, limit)
}

// write puts a file in a bot's workspace.
func (w *fakeWorkspaces) write(t *testing.T, botID, rel, data string) {
	t.Helper()
	p := filepath.Join(w.root, botID, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *fakeWorkspaces) read(botID, rel string) string {
	b, _ := os.ReadFile(filepath.Join(w.root, botID, rel))
	return string(b)
}

// waitDownload waits for c's newest download to leave the downloading
// and saving states.
func (be *benv) waitDownload(c Caller, n int) Download {
	be.t.Helper()
	var dls []Download
	eventually(be.t, "the download to end", func() bool {
		dls, _ = be.b.Downloads(context.Background(), c)
		return len(dls) == n && dls[0].State != DownloadActive && dls[0].State != DownloadSaving
	})
	return dls[0]
}

func TestBrowserDownloads(t *testing.T) {
	be := newBrowserEnv(t)
	be.cfg.Computers.MaxFileMB = 2
	ctx := context.Background()
	tab := be.form()
	downloads := be.lay.BotDownloads(be.owner.ID)

	// The browser saves downloads under their ids, and says so.
	if p := be.fc.lastCall("Browser.setDownloadBehavior"); p["behavior"] != "allowAndName" || p["downloadPath"] != "/computer/downloads" ||
		p["eventsEnabled"] != true {
		t.Fatalf("download behavior %v", p)
	}

	// A click that downloads names the file; once saved it is in
	// /workspace/downloads, and the browser's copy is gone.
	res, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 89)})
	if err != nil || res.Changed || !slices.Equal(res.Downloads, []string{"report.pdf"}) {
		t.Fatalf("click %+v %v", res, err)
	}
	d := be.waitDownload(be.c, 1)
	if d.State != DownloadSaved || d.Name != "report.pdf" || d.Path != "/workspace/downloads/report.pdf" || d.Bytes != 11 || d.Total != 11 ||
		d.Origin != "https://shop.test" || d.Tab != tab || d.Error != "" || d.Started.IsZero() {
		t.Fatalf("saved %+v", d)
	}
	if got := be.ws.read(be.owner.ID, "downloads/report.pdf"); got != "%PDF report" {
		t.Fatalf("the workspace holds %q", got)
	}
	if entries, _ := os.ReadDir(downloads); len(entries) != 0 {
		t.Fatalf("left in the downloads directory: %v", entries)
	}

	// The page's name is made safe, and a secret in it is redacted.
	res, err = be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 90)})
	if err != nil || !slices.Equal(res.Downloads, []string{testSecret + ".txt"}) {
		t.Fatalf("click %+v %v", res, err)
	}
	if d := be.waitDownload(be.c, 2); d.State != DownloadSaved || d.Path != "/workspace/downloads/***.txt" {
		t.Fatalf("a name with a path and a secret %+v", d)
	}

	// A download over computers.max_file_mb is canceled and fails.
	if _, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 91)}); err != nil {
		t.Fatal(err)
	}
	if d := be.waitDownload(be.c, 3); d.State != DownloadFailed || !strings.Contains(d.Error, "larger than the 2 MiB") || d.Total != 3<<20 {
		t.Fatalf("huge %+v", d)
	}
	be.fc.await("Browser.cancelDownload", 1)
	if p := be.fc.lastCall("Browser.cancelDownload"); p["guid"] != "00000003-0000-4000-8000-000000000003" {
		t.Fatalf("canceled %v", p)
	}
	// The page cancels one.
	if _, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 92)}); err != nil {
		t.Fatal(err)
	}
	if d := be.waitDownload(be.c, 4); d.State != DownloadCanceled || d.Path != "" {
		t.Fatalf("canceled %+v", d)
	}

	// A copy that fails says so, and not where on the host.
	be.ws.fail(errors.New("disk full at /home/pat/.icaro"))
	if _, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 89)}); err != nil {
		t.Fatal(err)
	}
	if d := be.waitDownload(be.c, 5); d.State != DownloadFailed || d.Error != "it could not be saved in /workspace/downloads" {
		t.Fatalf("a failed copy %+v", d)
	}
	be.ws.fail(nil)

	// Another conversation sees none of them; a download no tab can be
	// named for shows to every conversation.
	other := Caller{Owner: Bot(be.owner.ID), Thread: "th_b", Delivery: "d_2"}
	if dls, err := be.b.Downloads(ctx, other); err != nil || len(dls) != 0 {
		t.Fatalf("another thread's %+v %v", dls, err)
	}
	be.fc.emit("Browser.downloadWillBegin", "", map[string]any{"frameId": "FX", "guid": "AAAAAAAA-0000-4000-8000-000000000001",
		"url": "https://else.test/f", "suggestedFilename": "loose.txt"})
	eventually(t, "the loose download", func() bool {
		dls, _ := be.b.Downloads(ctx, other)
		return len(dls) == 1 && dls[0].Name == "loose.txt" && dls[0].Tab == "" && dls[0].State == DownloadActive
	})
	// Its file never came: it fails.
	be.fc.emit("Browser.downloadProgress", "", map[string]any{"guid": "AAAAAAAA-0000-4000-8000-000000000001", "state": "completed"})
	if d := be.waitDownload(other, 1); d.State != DownloadFailed {
		t.Fatalf("no file %+v", d)
	}

	// A frame the tab's last snapshot saw is the tab's.
	shop := be.open(be.c, shopURL).Tab
	be.snapshot(shop)
	be.fc.emit("Browser.downloadWillBegin", "", map[string]any{"frameId": "F1", "guid": "bbbbbbbb-0000-4000-8000-000000000002",
		"url": "https://pay.test/r", "suggestedFilename": "receipt.pdf"})
	eventually(t, "the framed download", func() bool {
		dls, _ := be.b.Downloads(ctx, be.c)
		return len(dls) == 7 && dls[0].Tab == shop
	})

	// Events that are not downloads' are ignored.
	be.fc.emit("Browser.downloadWillBegin", "", map[string]any{"guid": "x", "suggestedFilename": "bad"})
	be.fc.emit("Browser.downloadProgress", "", map[string]any{"guid": "cccccccc-0000-4000-8000-000000000003", "state": "completed"})
	be.fc.emit("Browser.downloadProgress", "", map[string]any{"guid": 5})
	if dls, err := be.b.Downloads(ctx, be.c); len(dls) != 7 {
		t.Fatalf("%d downloads: %v", len(dls), err)
	}

	// A file over the limit that the browser did not say was is found so
	// when it is saved.
	big := "ffffffff-0000-4000-8000-000000000006"
	if err := os.WriteFile(filepath.Join(downloads, big), make([]byte, 2<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	be.fc.emit("Browser.downloadWillBegin", "", map[string]any{"frameId": "F1", "guid": big, "suggestedFilename": "quiet.bin"})
	be.fc.emit("Browser.downloadProgress", "", map[string]any{"guid": big, "state": "completed"})
	if d := be.waitDownload(be.c, 8); d.Name != "quiet.bin" || d.State != DownloadFailed || !strings.Contains(d.Error, "larger than the 2 MiB") {
		t.Fatalf("quietly huge %+v", d)
	}

	// A step that downloads says so.
	text, _, err := be.b.Steps(ctx, be.c, tab, []Step{{Action: "click", Ref: be.ref(tab, 89)}}, func(StepOutcome) {})
	if err != nil || !strings.Contains(text, `: ok, download "report.pdf" started`) {
		t.Fatalf("steps %s %v", text, err)
	}
	if d := be.waitDownload(be.c, 9); d.Path != "/workspace/downloads/report.pdf" {
		t.Fatalf("again %+v", d)
	}

	// A new browser is told where downloads go too; when it will not
	// hear of it, that is logged.
	be.fc.setFail("Browser.setDownloadBehavior", "no")
	n := be.fc.calledN("Browser.setDownloadBehavior")
	be.fc.emit("Icaro.browserStarted", "", map[string]any{})
	be.fc.await("Browser.setDownloadBehavior", n+1)

	// The tool fails as the others do while a person has control.
	srv := mcp.NewServer("icaro", "test", "")
	RegisterBrowserTools(srv, be.b, &fakeCallers{c: be.c, has: true})
	cl := mcp.InProcess(srv, mcp.Caller{})
	c, _ := be.m.Get(ctx, be.owner)
	if _, err := be.st.TakeControl(ctx, c.ID, "pat", be.clk.now()); err != nil {
		t.Fatal(err)
	}
	if r, text := call(t, cl, ToolBrowserDownloads, nil); !r.IsError || !strings.Contains(text, "person_has_control") {
		t.Fatalf("held: %s", text)
	}
}

func TestSaveDownload(t *testing.T) {
	be := newBrowserEnv(t)
	be.cfg.Computers.MaxFileMB = 1
	ctx := context.Background()
	be.form() // the computer is up, and its directories made
	guid := "dddddddd-0000-4000-8000-000000000004"
	dir := be.lay.BotDownloads(be.owner.ID)
	if err := os.WriteFile(filepath.Join(dir, guid), make([]byte, 1<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.saveDownload(ctx, be.owner, guid, "big.bin"); !errors.Is(err, errTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, guid)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("kept: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, guid), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.saveDownload(ctx, be.owner, guid, "dir"); !errors.Is(err, safefile.ErrNotRegular) {
		t.Fatalf("a directory: %v", err)
	}
	for _, o := range []Owner{{Kind: "robot", ID: "r1"}, Session("s_1"), Session(store.NewID()), Bot("../x"), Bot("b_none")} {
		if _, err := be.b.saveDownload(ctx, o, guid, "x"); err == nil {
			t.Errorf("%+v: saved", o)
		}
		be.b.dropDownload(o, guid)
	}
	// What a canceled download left is removed.
	for _, n := range []string{guid + ".crdownload", "eeeeeeee-0000-4000-8000-000000000005"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	be.b.dropDownload(be.owner, "eeeeeeee-0000-4000-8000-000000000005")
	be.b.dropDownload(be.owner, guid)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("left %v", entries)
	}
	// No workspaces: downloads stay where the browser put them.
	b := NewBrowsers(BrowserOptions{Computers: be.m, Store: be.fs})
	if _, err := b.saveDownload(ctx, be.owner, guid, "x"); err == nil || !strings.Contains(err.Error(), "no workspace") {
		t.Fatalf("no workspaces: %v", err)
	}
	if b.fileLimit() != 1<<20 {
		t.Fatal(b.fileLimit())
	}
	be.cfg.Computers.MaxFileMB = 0
	if b.fileLimit() != defaultMaxFileMB<<20 {
		t.Fatal(b.fileLimit())
	}
}

func TestPruneDownloads(t *testing.T) {
	var dls []*download
	for i := range maxDownloadsKept + 3 {
		state := DownloadSaved
		if i == 0 || i == 2 {
			state = DownloadActive
		}
		dls = append(dls, &download{guid: string(rune('a' + i%26)), Download: Download{State: state, Bytes: int64(i)}})
	}
	dls = pruneDownloads(dls)
	if len(dls) != maxDownloadsKept || dls[0].Bytes != 0 || dls[1].Bytes != 2 || dls[2].Bytes != 5 {
		t.Fatalf("kept %d, from %d %d %d", len(dls), dls[0].Bytes, dls[1].Bytes, dls[2].Bytes)
	}
	// Downloads in flight are never forgotten.
	busy := make([]*download, maxDownloadsKept+1)
	for i := range busy {
		busy[i] = &download{Download: Download{State: DownloadSaving}}
	}
	if got := pruneDownloads(busy); len(got) != maxDownloadsKept+1 {
		t.Fatalf("%d", len(got))
	}
}

func TestFileName(t *testing.T) {
	long := "a" + strings.Repeat("é", 100) + ".pdf"
	for in, want := range map[string]string{
		"report.pdf":           "report.pdf",
		"../../etc/passwd":     "passwd",
		`C:\Users\pat\cv.docx`: "cv.docx",
		".bashrc":              "bashrc",
		"...":                  "download",
		"":                     "download",
		"  spaced  .txt ":      "spaced  .txt",
		"tab\there\x00.txt":    "tabhere.txt",
		"bad\xffbyte.txt":      "badbyte.txt",
		"dir/":                 "download",
		long:                   "a" + strings.Repeat("é", 57) + ".pdf",
		strings.Repeat("a", 130) + "." + strings.Repeat("x", 20): strings.Repeat("a", 120),
	} {
		if got := fileName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if got := fileName(in); len(got) > maxNameBytes {
			t.Errorf("%q: %d bytes", in, len(got))
		}
	}
}

// lastUpload is the last DOM.setFileInputFiles the fake took.
func (be *benv) lastUpload() fakeUpload {
	be.t.Helper()
	be.fc.mu.Lock()
	defer be.fc.mu.Unlock()
	if len(be.fc.uploads) == 0 {
		be.t.Fatal("no upload")
	}
	return be.fc.uploads[len(be.fc.uploads)-1]
}

// stages lists the directories staged in the bot's uploads.
func (be *benv) stages() []string {
	be.t.Helper()
	entries, err := os.ReadDir(be.lay.BotUploads(be.owner.ID))
	if err != nil {
		be.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestBrowserUploads(t *testing.T) {
	be := newBrowserEnv(t)
	be.cfg.Computers.MaxFileMB = 1
	ctx := context.Background()
	tab := be.form()
	bot := be.owner.ID
	be.ws.write(t, bot, "cv.pdf", "%PDF cv")
	be.ws.write(t, bot, "docs/a.txt", "a")
	be.ws.write(t, bot, "docs/b.txt", "b")
	be.ws.write(t, bot, "big.bin", strings.Repeat("x", 1<<20+1))

	// No file chooser opens on the screen: the driver is told of each.
	if p := be.fc.lastCall("Page.setInterceptFileChooserDialog"); p["enabled"] != true {
		t.Fatalf("interception %v", p)
	}

	// A hidden file input takes a file by its reference; the browser
	// reads a copy the computer cannot change.
	res, err := be.b.Upload(ctx, be.c, tab, Upload{Ref: be.ref(tab, 93), Files: []string{"/workspace/cv.pdf"}})
	if err != nil || !slices.Equal(res.Files, []string{"/workspace/cv.pdf"}) || res.Target != `button "Photo"` || res.Changed || res.FileChooser != "" {
		t.Fatalf("upload %+v %v", res, err)
	}
	up := be.lastUpload()
	if up.backend != 93 || !slices.Equal(up.names, []string{"cv.pdf"}) || !slices.Equal(up.data, []string{"%PDF cv"}) ||
		!strings.HasPrefix(up.paths[0], "/computer/uploads/") {
		t.Fatalf("given %+v", up)
	}
	first := up.paths[0]

	// A click that opens a file chooser says so, and so does a snapshot;
	// browser_upload with no ref answers it, with several files where it
	// takes several.
	be.clk.advance(time.Second)
	res, err = be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 96)})
	if err != nil || res.FileChooser != "open for files: answer it with browser_upload" {
		t.Fatalf("chooser %+v %v", res, err)
	}
	if text := be.snapshot(tab); !strings.Contains(text, "challenge: none   file chooser: open for files: answer it with browser_upload\n") {
		t.Fatalf("snapshot with a chooser:\n%s", text)
	}
	res, err = be.b.Upload(ctx, be.c, tab, Upload{Files: []string{"docs/a.txt", "docs/b.txt"}})
	if err != nil || res.Target != `button "Attachments"` {
		t.Fatalf("answer %+v %v", res, err)
	}
	if up := be.lastUpload(); up.backend != 94 || !slices.Equal(up.names, []string{"a.txt", "b.txt"}) || !slices.Equal(up.data, []string{"a", "b"}) {
		t.Fatalf("given %+v", up)
	}
	// Answered, it is gone.
	if text := be.snapshot(tab); strings.Contains(text, "file chooser") {
		t.Fatalf("an answered chooser:\n%s", text)
	}
	_, err = be.b.Upload(ctx, be.c, tab, Upload{Files: []string{"cv.pdf"}})
	wantErr(t, "no chooser", err, ErrBrowserInput, "no file chooser is open on tab "+tab)

	// A chooser for one file takes one, and waits until it has it.
	be.clk.advance(time.Second)
	if res, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 97)}); err != nil || res.FileChooser != "open for one file: answer it with browser_upload" {
		t.Fatalf("single chooser %+v %v", res, err)
	}
	_, err = be.b.Upload(ctx, be.c, tab, Upload{Files: []string{"docs/a.txt", "docs/b.txt"}})
	wantErr(t, "two files for one", err, ErrBrowserInput, "it takes one file")
	if _, err := be.b.Upload(ctx, be.c, tab, Upload{Files: []string{"cv.pdf"}}); err != nil || be.lastUpload().backend != 93 {
		t.Fatalf("one file: %v", err)
	}
	// One that opens with no input to fill is not reported.
	if res, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 98)}); err != nil || res.FileChooser != "" {
		t.Fatalf("no input %+v %v", res, err)
	}
	// A new document takes its chooser with it.
	if _, err := be.b.Click(ctx, be.c, tab, Click{Ref: be.ref(tab, 96)}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.b.Navigate(ctx, be.c, tab, Navigation{Reload: true}); err != nil {
		t.Fatal(err)
	}
	_, err = be.b.Upload(ctx, be.c, tab, Upload{Files: []string{"cv.pdf"}})
	wantErr(t, "after a load", err, ErrBrowserInput, "no file chooser is open")

	// What cannot be uploaded, and leaves nothing staged.
	staged := be.stages()
	be.ws.fail(nil)
	for _, c := range []struct {
		u    Upload
		kind error
		want string
	}{
		{Upload{Ref: be.ref(tab, 50), Files: []string{"cv.pdf"}}, ErrBrowserInput, "is not a file input"},
		{Upload{Ref: be.ref(tab, 95), Files: []string{"cv.pdf"}}, ErrNotActionable, "disabled"},
		{Upload{Ref: be.ref(tab, 93), Files: []string{"docs/a.txt", "docs/b.txt"}}, ErrBrowserInput, "it takes one file"},
		{Upload{Ref: be.ref(tab, 94), Files: []string{"cv.pdf", "missing.txt"}}, ErrBrowserInput, "there is no missing.txt in /workspace"},
		{Upload{Ref: be.ref(tab, 94), Files: []string{"big.bin"}}, ErrBrowserInput, "big.bin is too large: larger than the 1 MiB"},
		{Upload{Ref: be.ref(tab, 94), Files: []string{"docs"}}, ErrBrowserInput, "docs is not a regular file"},
		{Upload{Ref: "@1:0:94", Files: []string{"cv.pdf"}}, ErrStale, "take a new snapshot"},
		{Upload{Ref: "nope", Files: []string{"cv.pdf"}}, ErrBrowserInput, "nope"},
		{Upload{Ref: be.ref(tab, 94)}, ErrBrowserInput, "give 1 to 10 files"},
		{Upload{Ref: be.ref(tab, 94), Files: make([]string, 11)}, ErrBrowserInput, "give 1 to 10 files"},
		{Upload{Ref: be.ref(tab, 94), Files: []string{"a/x.txt", "/workspace/b/x.txt"}}, ErrBrowserInput, `two files are named "x.txt"`},
	} {
		_, err := be.b.Upload(ctx, be.c, tab, c.u)
		wantErr(t, strings.Join(c.u.Files, ","), err, c.kind, c.want)
	}
	be.ws.fail(errors.New("disk on fire at /home/pat"))
	_, err = be.b.Upload(ctx, be.c, tab, Upload{Ref: be.ref(tab, 94), Files: []string{"cv.pdf"}})
	wantErr(t, "a failing workspace", err, ErrBrowserInput, "cv.pdf is not a file in /workspace that can be uploaded")
	if strings.Contains(err.Error(), "/home/pat") {
		t.Fatalf("a host path: %v", err)
	}
	be.ws.fail(nil)
	if got := be.stages(); !slices.Equal(got, staged) {
		t.Fatalf("staged %v, then %v", staged, got)
	}

	// Only the latest uploads stay staged: a page reads a file when its
	// form is sent.
	for range uploadStagesKept {
		be.clk.advance(time.Second)
		if _, err := be.b.Upload(ctx, be.c, tab, Upload{Ref: be.ref(tab, 93), Files: []string{"cv.pdf"}}); err != nil {
			t.Fatal(err)
		}
	}
	if got := be.stages(); len(got) != uploadStagesKept {
		t.Fatalf("staged %v", got)
	}
	uploads := be.lay.BotUploads(bot)
	if _, err := os.Stat(filepath.Join(uploads, strings.TrimPrefix(first, "/computer/uploads/"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the oldest stays: %v", err)
	}
	if _, err := os.Stat(filepath.Join(uploads, strings.TrimPrefix(be.lastUpload().paths[0], "/computer/uploads/"))); err != nil {
		t.Fatalf("the newest went: %v", err)
	}

	// A step that opens a chooser says so.
	text, _, err := be.b.Steps(ctx, be.c, tab, []Step{{Action: "click", Ref: be.ref(tab, 96)}}, func(StepOutcome) {})
	if err != nil || !strings.Contains(text, ": ok, file chooser open for files: answer it with browser_upload") {
		t.Fatalf("steps %s %v", text, err)
	}

	// The tool: files are logged, and a failure is a tool error.
	srv := mcp.NewServer("icaro", "test", "")
	RegisterBrowserTools(srv, be.b, &fakeCallers{c: be.c, has: true})
	cl := mcp.InProcess(srv, mcp.Caller{})
	r, text := call(t, cl, ToolBrowserUpload, map[string]any{"tab": tab, "paths": []string{"docs/a.txt", "docs/b.txt"}})
	if source, body := unwrap(t, text); r.IsError || source != "browser:https://shop.test" || !strings.Contains(body, `"files": [`) {
		t.Fatalf("tool %s", text)
	}
	if r, text := call(t, cl, ToolBrowserUpload, map[string]any{"tab": tab, "paths": []string{"cv.pdf"}}); !r.IsError || !strings.Contains(text, "no file chooser") {
		t.Fatalf("tool error %s", text)
	}
	raw, _ := os.ReadFile(be.lay.BotBrowserLog(bot)) //nolint:gosec // the test's own temp dir
	var l LogLine
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-2]), &l); err != nil || l.Tool != ToolBrowserUpload || l.Text != "docs/a.txt, docs/b.txt" ||
		l.Target != `button "Attachments"` || l.Outcome != "ok" {
		t.Fatalf("log %+v %v", l, err)
	}
}

func TestStageUploads(t *testing.T) {
	be := newBrowserEnv(t)
	ctx := context.Background()
	be.form() // the computer is up, and its directories made
	be.ws.write(t, be.owner.ID, "cv.pdf", "cv")
	// No owner with a workspace, or no workspaces: nothing to upload from.
	if _, err := be.b.stageUploads(ctx, Owner{Kind: "robot", ID: "r_1"}, []string{"cv.pdf"}); !errors.Is(err, ErrBrowserInput) {
		t.Fatalf("another owner: %v", err)
	}
	b := NewBrowsers(BrowserOptions{Computers: be.m, Store: be.fs})
	if _, err := b.stageUploads(ctx, be.owner, []string{"cv.pdf"}); err == nil || !strings.Contains(err.Error(), "no workspace") {
		t.Fatalf("no workspaces: %v", err)
	}
	for _, o := range []Owner{Bot("../x"), Bot("b_none")} {
		if _, err := be.b.stageUploads(ctx, o, []string{"cv.pdf"}); err == nil {
			t.Errorf("%+v: staged", o)
		}
	}
	// A root daemon hands the staged files to the computer's user; here,
	// where it is not root, that fails quietly.
	old := daemonUID
	t.Cleanup(func() { daemonUID = old })
	daemonUID = func() int { return 0 }
	paths, err := be.b.stageUploads(ctx, be.owner, []string{"cv.pdf"})
	if err != nil || len(paths) != 1 {
		t.Fatalf("as root: %v %v", paths, err)
	}
	// A staging directory that cannot be made fails the upload.
	uploads := be.lay.BotUploads(be.owner.ID)
	if err := os.Chmod(uploads, 0o500); err != nil { //nolint:gosec // a directory the test makes read-only
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(uploads, 0o700) }) //nolint:gosec // and makes writable again
	if os.Getuid() != 0 {
		if _, err := be.b.stageUploads(ctx, be.owner, []string{"cv.pdf"}); err == nil {
			t.Fatal("staged into a read-only directory")
		}
	}
}
