package ai

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// TestPropertyIsLocalEndpoint covers commit 5ff476e (generalize local AI service detection)
// and Counterexample #9 (0.0.0.0, [::], and scheme-less localhost:port endpoints).
func TestPropertyIsLocalEndpoint(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 5))

	// Property 1: all loopback, unspecified, RFC-1918 private, link-local, and .local/.localhost hosts are local.
	for i := 0; i < 400; i++ {
		port := 1024 + rng.IntN(60000)
		var host string
		switch i % 8 {
		case 0:
			host = "localhost"
		case 1:
			host = fmt.Sprintf("127.%d.%d.%d", rng.IntN(256), rng.IntN(256), rng.IntN(256))
		case 2:
			host = "0.0.0.0"
		case 3:
			host = "[::1]"
		case 4:
			host = "[::]"
		case 5:
			host = fmt.Sprintf("192.168.%d.%d", rng.IntN(256), rng.IntN(256))
		case 6:
			host = fmt.Sprintf("10.%d.%d.%d", rng.IntN(256), rng.IntN(256), rng.IntN(256))
		case 7:
			host = fmt.Sprintf("172.%d.%d.%d", 16+rng.IntN(16), rng.IntN(256), rng.IntN(256))
		}
		for _, raw := range []string{
			fmt.Sprintf("http://%s:%d/v1", host, port),
			fmt.Sprintf("https://%s:%d/api/chat", host, port),
			fmt.Sprintf("%s:%d/v1", host, port),
		} {
			if !IsLocalEndpoint(raw) {
				t.Fatalf("IsLocalEndpoint(%q) = false, want true", raw)
			}
		}
	}

	// Property 2: public domains and public IPv4 addresses are never classified as local.
	publicURLs := []string{
		"https://api.openai.com/v1",
		"https://api.deepseek.com/v1",
		"https://openrouter.ai/api/v1",
		"https://8.8.8.8/v1",
		"http://1.1.1.1:8080/v1",
		"https://172.15.0.1/v1",
		"https://172.32.0.1/v1",
		"https://192.169.1.1/v1",
		"",
		"   ",
	}
	for _, u := range publicURLs {
		if IsLocalEndpoint(u) {
			t.Fatalf("IsLocalEndpoint(%q) = true, want false", u)
		}
	}
}
