package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCompareSemVerAndParseSHA256Sums(t *testing.T) {
	if CompareSemVer("v0.3.0", "v0.4.0") >= 0 {
		t.Fatal("expected v0.3.0 < v0.4.0")
	}
	if CompareSemVer("v0.4.0-rc.1", "v0.4.0") >= 0 {
		t.Fatal("expected prerelease < stable")
	}
	if CompareSemVer("v0.4.0", "0.4.0") != 0 {
		t.Fatal("expected v0.4.0 == 0.4.0")
	}
	if CompareSemVer("v1.10.0", "v1.2.0") <= 0 {
		t.Fatal("expected v1.10.0 > v1.2.0")
	}
	if CompareSemVer("dev", "v0.3.0") >= 0 {
		t.Fatal("expected dev < v0.3.0")
	}

	h := sha256.Sum256([]byte("hello"))
	hexH := hex.EncodeToString(h[:])
	sums := ParseSHA256Sums(fmt.Sprintf("# comment\n%s  dist/SnipGlyph-v0.4.0-windows-amd64.exe\n%s *other.zip\n", hexH, hexH))
	if sums["snipglyph-v0.4.0-windows-amd64.exe"] != hexH || sums["other.zip"] != hexH {
		t.Fatalf("unexpected parsed sums: %+v", sums)
	}
}

func TestCheckLatestDownloadVerifyAndRejectTampered(t *testing.T) {
	payload := make([]byte, 8192)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	goodHash := sha256.Sum256(payload)
	goodHex := hex.EncodeToString(goodHash[:])
	assetName := fmt.Sprintf("SnipGlyph-v0.5.0-windows-%s.exe", runtime.GOARCH)

	var srv *httptest.Server
	tamper := false
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{
				"tag_name": "v0.5.0",
				"html_url": "https://github.com/Aliothmoon/SnipGlyph/releases/tag/v0.5.0",
				"body": "Release notes",
				"assets": [
					{"name": %q, "browser_download_url": %q},
					{"name": "SHA256SUMS.txt", "browser_download_url": %q}
				]
			}`, assetName, srv.URL+"/download/"+assetName, srv.URL+"/download/SHA256SUMS.txt")
		case "/download/SHA256SUMS.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", goodHex, assetName)
		case "/download/" + assetName:
			if tamper {
				bad := append([]byte(nil), payload...)
				bad[100] ^= 0xFF
				_, _ = w.Write(bad)
				return
			}
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Update available check
	cli := NewClient(Options{
		CurrentVersion:    "v0.4.0",
		LatestURL:         srv.URL + "/releases/latest",
		HTTP:              srv.Client(),
		AllowInsecureHTTP: true,
	})
	res, err := cli.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest failed: %v", err)
	}
	if !res.HasUpdate || res.LatestVersion != "v0.5.0" || res.ExpectedSHA256 != goodHex {
		t.Fatalf("unexpected CheckResult: %+v", res)
	}

	// 2. Already up-to-date check
	cliSame := NewClient(Options{
		CurrentVersion:    "v0.5.0",
		LatestURL:         srv.URL + "/releases/latest",
		HTTP:              srv.Client(),
		AllowInsecureHTTP: true,
	})
	resSame, err := cliSame.CheckLatest(context.Background())
	if err != nil || resSame.HasUpdate {
		t.Fatalf("expected HasUpdate=false for same version, got (%+v, %v)", resSame, err)
	}

	// 3. Verified download succeeds and reports progress
	dir := t.TempDir()
	var lastDone int64
	staged, err := cli.DownloadAndVerify(context.Background(), res, dir, func(done, _ int64) {
		lastDone = done
	})
	if err != nil {
		t.Fatalf("DownloadAndVerify failed: %v", err)
	}
	if lastDone != int64(len(payload)) {
		t.Fatalf("progress mismatch: got %d, want %d", lastDone, len(payload))
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("staged file missing: %v", err)
	}

	// 4. Tampered download MUST be rejected with ErrChecksumMismatch and leave zero .part files
	tamper = true
	dirBad := t.TempDir()
	if _, err := cli.DownloadAndVerify(context.Background(), res, dirBad, nil); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch for tampered payload, got %v", err)
	}
	if entries, _ := os.ReadDir(dirBad); len(entries) != 0 {
		t.Fatalf("expected dirBad clean after checksum failure, found %d files", len(entries))
	}

	// 5. Cancelled context aborts cleanly
	tamper = false
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()
	dirCan := t.TempDir()
	if _, err := cli.DownloadAndVerify(ctxCancel, res, dirCan, nil); err == nil {
		t.Fatal("expected error for cancelled context")
	}
	if entries, _ := os.ReadDir(dirCan); len(entries) != 0 {
		t.Fatalf("expected dirCan clean after cancel, found %d files in %s", len(entries), filepath.Join(dirCan))
	}
}

func TestUpdaterRejectsUnsafeHostsAndDowngrade(t *testing.T) {
	cli := NewClient(Options{CurrentVersion: "v0.4.0"})
	for _, bad := range []string{
		"http://github.com/Aliothmoon/SnipGlyph/releases/download/v0.5.0/app.exe",
		"https://evil.example.com/SnipGlyph.exe",
		"file:///C:/Windows/calc.exe",
	} {
		if err := cli.validateURL(bad); !errors.Is(err, ErrUnsafeDownload) {
			t.Fatalf("expected ErrUnsafeDownload for %q, got %v", bad, err)
		}
	}
	for _, good := range []string{
		"https://api.github.com/repos/Aliothmoon/SnipGlyph/releases/latest",
		"https://github.com/Aliothmoon/SnipGlyph/releases/download/v0.5.0/SnipGlyph.exe",
		"https://objects.githubusercontent.com/github-production-release-asset-2e65be/x",
	} {
		if err := cli.validateURL(good); err != nil {
			t.Fatalf("expected valid GitHub URL %q allowed, got %v", good, err)
		}
	}
}
