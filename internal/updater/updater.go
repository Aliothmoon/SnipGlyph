package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"SnipGlyph/internal/netx"
)

const (
	DefaultLatestReleaseURL = "https://api.github.com/repos/Aliothmoon/SnipGlyph/releases/latest"
	MaxDownloadBytes        = 256 << 20 // 256 MiB hard safety cap
)

var (
	ErrNoMatchingAsset  = errors.New("updater: no compatible Windows binary asset in release")
	ErrMissingChecksum  = errors.New("updater: SHA256SUMS.txt missing digest for release asset")
	ErrChecksumMismatch = errors.New("updater: downloaded file SHA256 checksum mismatch")
	ErrUnsafeDownload   = errors.New("updater: refusing non-HTTPS download URL")
)

// Options configures the built-in GitHub Releases update client.
type Options struct {
	CurrentVersion    string
	LatestURL         string // Defaults to DefaultLatestReleaseURL
	Proxy             string // Passed to netx.Client ("", "direct", or custom URL)
	HTTP              *http.Client
	AllowInsecureHTTP bool // For local httptest unit tests only
}

// CheckResult describes the outcome of checking the latest GitHub Release.
type CheckResult struct {
	CurrentVersion string
	LatestVersion  string
	HasUpdate      bool
	AssetName      string
	AssetURL       string
	ExpectedSHA256 string
	ChecksumsURL   string
	ReleaseURL     string
	ReleaseNotes   string
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	HTMLURL string    `json:"html_url"`
	Body    string    `json:"body"`
	Assets  []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// Client checks GitHub Releases and performs SHA256-verified downloads.
type Client struct {
	opts Options
	http *http.Client
}

// NewClient creates a GitHub Releases update checker honoring SnipGlyph's proxy settings.
func NewClient(opts Options) *Client {
	if strings.TrimSpace(opts.LatestURL) == "" {
		opts.LatestURL = DefaultLatestReleaseURL
	}
	hc := opts.HTTP
	if hc == nil {
		if c, err := netx.Client(opts.Proxy); err == nil && c != nil {
			cp := *c
			cp.Timeout = 0
			hc = &cp
		} else {
			hc = &http.Client{}
		}
	}
	cl := &Client{opts: opts, http: hc}
	if hc.CheckRedirect == nil {
		hcCopy := *hc
		hcCopy.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("updater: too many redirects")
			}
			return cl.validateURL(req.URL.String())
		}
		cl.http = &hcCopy
	}
	return cl
}

// CompareSemVer compares semantic version strings (e.g. "v0.3.0" vs "0.4.0-rc.1").
// Returns -1 if a < b, 0 if a == b, +1 if a > b. "dev" is considered older than any tagged semver.
func CompareSemVer(a, b string) int {
	aNorm := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(a), "v"))
	bNorm := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(b), "v"))
	if aNorm == bNorm {
		return 0
	}
	aParts, aPre, aOK := parseSemVer(aNorm)
	bParts, bPre, bOK := parseSemVer(bNorm)
	if !aOK && !bOK {
		return strings.Compare(aNorm, bNorm)
	}
	if !aOK {
		return -1 // dev / untagged < any valid semver release
	}
	if !bOK {
		return 1
	}
	for i := 0; i < 3; i++ {
		if aParts[i] < bParts[i] {
			return -1
		}
		if aParts[i] > bParts[i] {
			return 1
		}
	}
	switch {
	case aPre == "" && bPre == "":
		return 0
	case aPre == "":
		return 1 // stable > prerelease
	case bPre == "":
		return -1
	default:
		return strings.Compare(aPre, bPre)
	}
}

func parseSemVer(s string) ([3]int, string, bool) {
	var out [3]int
	if s == "" || s == "dev" {
		return out, "", false
	}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	pre := ""
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre = s[i+1:]
		s = s[:i]
	}
	segs := strings.Split(s, ".")
	if len(segs) < 2 || len(segs) > 3 {
		return out, "", false
	}
	for i, seg := range segs {
		v, err := strconv.Atoi(seg)
		if err != nil || v < 0 {
			return out, "", false
		}
		out[i] = v
	}
	return out, pre, true
}

// ParseSHA256Sums parses a SHA256SUMS.txt file into a lowercase basename -> lowercase hex digest map.
func ParseSHA256Sums(content string) map[string]string {
	out := make(map[string]string)
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		if len(hash) != 64 {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = path.Base(strings.ReplaceAll(name, "\\", "/"))
		if name != "" && name != "." && name != "/" {
			out[strings.ToLower(name)] = hash
		}
	}
	return out
}

// CheckLatest queries the configured GitHub Releases API endpoint and resolves matching
// Windows executable and SHA256SUMS.txt digests.
func (c *Client) CheckLatest(ctx context.Context) (CheckResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.opts.LatestURL, nil)
	if err != nil {
		return CheckResult{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "SnipGlyph-Updater/"+nonEmpty(c.opts.CurrentVersion, "dev"))

	resp, err := c.http.Do(req)
	if err != nil {
		return CheckResult{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return CheckResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CheckResult{}, fmt.Errorf("updater: GitHub API HTTP %d", resp.StatusCode)
	}
	var rel ghRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return CheckResult{}, err
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return CheckResult{}, errors.New("updater: release missing tag_name")
	}

	res := CheckResult{
		CurrentVersion: nonEmpty(c.opts.CurrentVersion, "dev"),
		LatestVersion:  strings.TrimSpace(rel.TagName),
		HasUpdate:      CompareSemVer(c.opts.CurrentVersion, rel.TagName) < 0,
		ReleaseURL:     rel.HTMLURL,
		ReleaseNotes:   rel.Body,
	}

	archSuffix := "windows-" + runtime.GOARCH + ".exe"
	for _, a := range rel.Assets {
		lo := strings.ToLower(a.Name)
		if lo == "sha256sums.txt" {
			res.ChecksumsURL = a.BrowserDownloadURL
		}
		if strings.HasSuffix(lo, archSuffix) {
			res.AssetName = a.Name
			res.AssetURL = a.BrowserDownloadURL
		}
	}
	if res.AssetURL == "" {
		for _, a := range rel.Assets {
			if strings.HasSuffix(strings.ToLower(a.Name), ".exe") {
				res.AssetName = a.Name
				res.AssetURL = a.BrowserDownloadURL
				break
			}
		}
	}

	if res.HasUpdate && res.AssetName != "" && res.ChecksumsURL != "" {
		if sums, err := c.fetchChecksums(ctx, res.ChecksumsURL); err == nil {
			res.ExpectedSHA256 = sums[strings.ToLower(res.AssetName)]
		}
	}
	return res, nil
}

func (c *Client) fetchChecksums(ctx context.Context, rawURL string) (map[string]string, error) {
	if err := c.validateURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SnipGlyph-Updater")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("updater: checksum HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, err
	}
	return ParseSHA256Sums(string(raw)), nil
}

func isAllowedReleaseHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	switch h {
	case "github.com", "api.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return strings.HasSuffix(h, ".githubusercontent.com")
}

func (c *Client) validateURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u == nil || u.Host == "" {
		return ErrUnsafeDownload
	}
	scheme := strings.ToLower(u.Scheme)
	if c.opts.AllowInsecureHTTP && (scheme == "http" || scheme == "https") {
		return nil
	}
	if scheme != "https" || !isAllowedReleaseHost(u.Host) {
		return ErrUnsafeDownload
	}
	return nil
}

// DownloadAndVerify streams res.AssetURL to destDir with cancellation & progress reporting
// and strictly requires its SHA256 digest to match res.ExpectedSHA256 before staging.
func (c *Client) DownloadAndVerify(ctx context.Context, res CheckResult, destDir string, onProgress func(done, total int64)) (string, error) {
	if res.AssetURL == "" || res.AssetName == "" {
		return "", ErrNoMatchingAsset
	}
	expected := strings.ToLower(strings.TrimSpace(res.ExpectedSHA256))
	if len(expected) != 64 {
		return "", ErrMissingChecksum
	}
	if err := c.validateURL(res.AssetURL); err != nil {
		return "", err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, res.AssetURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "SnipGlyph-Updater")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("updater: download HTTP %d", resp.StatusCode)
	}

	safeName := filepath.Base(res.AssetName)
	partPath := filepath.Join(destDir, fmt.Sprintf("%s.%d.part", safeName, time.Now().UnixNano()))
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}

	cleanupPart := func() {
		_ = f.Close()
		_ = os.Remove(partPath)
	}

	hasher := sha256.New()
	buf := make([]byte, 64*1024)
	var done int64
	total := resp.ContentLength
	for {
		if err := ctx.Err(); err != nil {
			cleanupPart()
			return "", err
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			done += int64(n)
			if done > MaxDownloadBytes {
				cleanupPart()
				return "", fmt.Errorf("updater: download exceeds %d byte limit", MaxDownloadBytes)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				cleanupPart()
				return "", werr
			}
			_, _ = hasher.Write(buf[:n])
			if onProgress != nil {
				onProgress(done, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			cleanupPart()
			return "", rerr
		}
	}
	if err := f.Sync(); err != nil {
		cleanupPart()
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(partPath)
		return "", err
	}

	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != expected {
		_ = os.Remove(partPath)
		return "", fmt.Errorf("%w: got %s, want %s", ErrChecksumMismatch, actual[:12], expected[:12])
	}

	finalPath := filepath.Join(destDir, safeName+".verified.exe")
	_ = os.Remove(finalPath)
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		return "", err
	}
	return finalPath, nil
}

func nonEmpty(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return strings.TrimSpace(s)
}
