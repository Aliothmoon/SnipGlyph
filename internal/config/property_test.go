package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
)

// TestPropertyUnreadableSecretPreservedOnDisk covers commit 1c126ef:
// Any undecryptable dpapi: secret must cause Load to return ErrSecretUnreadable,
// expose an empty in-memory credential, and leave the raw config file untouched on disk.
func TestPropertyUnreadableSecretPreservedOnDisk(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 6))
	dir := t.TempDir()

	for i := 0; i < 40; i++ {
		rawLen := 1 + rng.IntN(48)
		garbage := make([]byte, rawLen)
		for j := range garbage {
			garbage[j] = byte(rng.IntN(256))
		}
		var sealed string
		if i%2 == 0 {
			sealed = "dpapi:" + base64.StdEncoding.EncodeToString(garbage)
		} else {
			sealed = "dpapi:!!!not-base64-" + fmt.Sprintf("%d", i)
		}
		payload := fmt.Sprintf("{\n  \"translate\": {\"baidu\": {\"app_id\": \"test-app\", \"key\": %q}}\n}\n", sealed)
		p := filepath.Join(dir, fmt.Sprintf("cfg_%d.json", i))
		if err := os.WriteFile(p, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if !errors.Is(err, ErrSecretUnreadable) {
			t.Fatalf("case %d: Load error = %v, want ErrSecretUnreadable", i, err)
		}
		if cfg.Translate.Baidu.Key != "" {
			t.Fatalf("case %d: unreadable secret leaked into memory: %q", i, cfg.Translate.Baidu.Key)
		}
		if cfg.Translate.Baidu.AppID != "test-app" {
			t.Fatalf("case %d: sibling config field lost: %q", i, cfg.Translate.Baidu.AppID)
		}
		onDisk, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(onDisk, []byte(payload)) {
			t.Fatalf("case %d: Load modified the on-disk config file when secret was unreadable", i)
		}
	}
}
