package update

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"strings"
	"testing"
)

// withManifest lists body as the release's release.json in its signed
// checksums (corrupt: the served file differs from the listed one).
func (f *fixture) withManifest(version, body string, corrupt bool) {
	sums := append(append([]byte{}, f.files["/"+version+"/"+ChecksumsFile]...), sumLine(ManifestFile, []byte(body))...)
	f.files["/"+version+"/"+ChecksumsFile] = sums
	f.files["/"+version+"/"+SignatureFile] = ed25519.Sign(f.priv, sums)
	if corrupt {
		body += " "
	}
	f.files["/"+version+"/"+ManifestFile] = []byte(body)
}

func TestManifest(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		body    string // "" lists no release.json
		corrupt bool
		drop    bool // listed but not served
		want    Manifest
		err     string
	}{
		{name: "absent", want: Manifest{Version: "v0.2.0"}},
		{name: "manual", body: `{"version":"0.2.0","requires_manual":true}`, want: Manifest{Version: "v0.2.0", RequiresManual: true}},
		{name: "automatic", body: `{"version":"v0.2.0","requires_manual":false}`, want: Manifest{Version: "v0.2.0"}},
		{name: "tampered", body: `{"version":"v0.2.0"}`, corrupt: true, err: "checksum"},
		{name: "not json", body: `{`, err: ManifestFile},
		{name: "other version", body: `{"version":"v9.9.9"}`, err: "names version"},
		{name: "missing", body: `{"version":"v0.2.0"}`, drop: true, err: "download " + ManifestFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "v0.2.0")
			if tc.body != "" {
				f.withManifest("v0.2.0", tc.body, tc.corrupt)
			}
			if tc.drop {
				delete(f.files, "/v0.2.0/"+ManifestFile)
			}
			u := f.updater(t, currentBinary(t))
			m, err := u.Manifest(ctx, u.Source.At("v0.2.0"))
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("want %q, got %v", tc.err, err)
				}
				return
			}
			if err != nil || m != tc.want {
				t.Fatalf("%+v %v", m, err)
			}
		})
	}
}

func TestManifestNeedsASignedRelease(t *testing.T) {
	f := newFixture(t, "v0.2.0")
	u := f.updater(t, currentBinary(t))
	u.PublicKey = nil
	if _, err := u.Manifest(context.Background(), u.Source.At("v0.2.0")); err == nil || !strings.Contains(err.Error(), "unsigned") {
		t.Fatal(err)
	}
	f.files["/v0.2.0/"+SignatureFile] = []byte("forged")
	u = f.updater(t, currentBinary(t))
	if _, err := u.Manifest(context.Background(), u.Source.At("v0.2.0")); !errors.Is(err, ErrBadSignature) {
		t.Fatal(err)
	}
}

func TestStageThenSwap(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "v0.2.0")
	exe := currentBinary(t)
	u := f.updater(t, exe)
	if err := u.Swap(); err == nil || !strings.Contains(err.Error(), "nothing staged") {
		t.Fatalf("swap with nothing staged: %v", err)
	}
	if err := u.Stage(ctx, u.Source.At("v0.2.0")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "old-binary" {
		t.Fatalf("staging must not touch the binary: %q", got)
	}
	if got, _ := os.ReadFile(StagedPath(exe)); !strings.Contains(string(got), "v0.2.0") {
		t.Fatalf("staged: %q", got)
	}
	if err := u.Swap(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); !strings.Contains(string(got), "v0.2.0") {
		t.Fatalf("swapped: %q", got)
	}
}
