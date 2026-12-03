package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestUpdateVerifiesChecksumAndReplacesAtomically(t *testing.T) {
	asset, err := UpdateAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	script := "#!/bin/sh\necho 2026.12.01\n"
	sum := sha256.Sum256([]byte(script))
	good := hex.EncodeToString(sum[:])
	sums := good
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA2-256SUMS":
			fmt.Fprintf(w, "%s  %s\n%s  other\n", sums, asset, "00")
		case "/" + asset:
			fmt.Fprint(w, script)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "yt-dlp")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 2026.01.01\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := Update(context.Background(), srv.Client(), srv.URL, path)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Old != "2026.01.01" || res.New != "2026.12.01" {
		t.Fatalf("result: %+v", res)
	}
	if res2, err := Update(context.Background(), srv.Client(), srv.URL, path); err != nil || res2.Changed {
		t.Fatalf("second update: %+v %v", res2, err)
	}

	// A wrong checksum leaves the installed binary alone.
	sums = "deadbeef"
	before, _ := os.ReadFile(path)
	if _, err := Update(context.Background(), srv.Client(), srv.URL, path); err == nil {
		t.Fatal("accepted a checksum mismatch")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("binary replaced despite a failed verification")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".yt-dlp-update-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestPlatformPicksUpABinaryInstalledLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "yt-dlp")
	p := &Platform{Candidates: []string{path}}
	if p.bin() == path {
		t.Fatal("used a binary that does not exist yet")
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p.bin() != path || !p.Available() {
		t.Fatalf("not picked up after install: %q", p.bin())
	}
	if (&Platform{Bin: "/x/y", Candidates: []string{path}}).bin() != "/x/y" {
		t.Fatal("explicit Bin must win")
	}
}
