package cloud

import (
	"context"
	"image"
	"image/color"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestBuildObjectURLAndFormatCopyLink(t *testing.T) {
	p := Profile{
		Endpoint:   "https://s3.example.com",
		Bucket:     "shots",
		KeyPrefix:  "2026/work",
		CDNBaseURL: "https://cdn.example.com",
		PathStyle:  true,
	}
	up, pub, err := BuildObjectURL(p, "hello world.png")
	if err != nil {
		t.Fatalf("BuildObjectURL: %v", err)
	}
	if up != "https://s3.example.com/shots/2026/work/hello%20world.png" {
		t.Fatalf("uploadURL = %q", up)
	}
	if pub != "https://cdn.example.com/2026/work/hello%20world.png" {
		t.Fatalf("publicURL = %q", pub)
	}
	if got := FormatCopyLink(pub, "markdown"); got != "![]("+pub+")" {
		t.Fatalf("FormatCopyLink markdown = %q", got)
	}

	p.PathStyle = false
	p.CDNBaseURL = ""
	up2, pub2, err := BuildObjectURL(p, "a.png")
	if err != nil {
		t.Fatalf("BuildObjectURL virtual-host: %v", err)
	}
	if up2 != "https://shots.s3.example.com/2026/work/a.png" || pub2 != up2 {
		t.Fatalf("virtual-host urls = (%q, %q)", up2, pub2)
	}
}

func TestUploadImageAndTestProfileSigV4(t *testing.T) {
	var mu sync.Mutex
	var methods []string
	var lastAuth, lastDate, lastHash, lastToken string
	var gotBodyLen int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		methods = append(methods, r.Method)
		lastAuth = r.Header.Get("Authorization")
		lastDate = r.Header.Get("X-Amz-Date")
		lastHash = r.Header.Get("X-Amz-Content-Sha256")
		lastToken = r.Header.Get("X-Amz-Security-Token")
		b, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodPut {
			gotBodyLen = len(b)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	p := Profile{
		Endpoint:     srv.URL,
		Region:       "us-east-1",
		Bucket:       "test-bucket",
		AccessKey:    "AKIAEXAMPLE",
		SecretKey:    "secret-key-example",
		SessionToken: "sts-token-123",
		KeyPrefix:    "caps",
		CDNBaseURL:   "https://img.test.dev",
		PathStyle:    true,
	}

	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var stages []string
	pubURL, err := UploadImage(context.Background(), p, img, "shot.png", "direct", func(stage string, pct float64) {
		stages = append(stages, stage)
	})
	if err != nil {
		t.Fatalf("UploadImage: %v", err)
	}
	if pubURL != "https://img.test.dev/caps/shot.png" {
		t.Fatalf("pubURL = %q", pubURL)
	}
	if gotBodyLen == 0 || !strings.HasPrefix(lastAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") || lastDate == "" || len(lastHash) != 64 || lastToken != "sts-token-123" {
		t.Fatalf("invalid SigV4 headers: auth=%q date=%q hash=%q token=%q len=%d", lastAuth, lastDate, lastHash, lastToken, gotBodyLen)
	}
	if len(stages) < 2 {
		t.Fatalf("expected encode+upload progress stages, got %v", stages)
	}

	if err := TestProfile(context.Background(), p, "direct"); err != nil {
		t.Fatalf("TestProfile: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(methods) != 3 || methods[1] != http.MethodPut || methods[2] != http.MethodDelete {
		t.Fatalf("expected [PUT, PUT, DELETE], got %v", methods)
	}
}
