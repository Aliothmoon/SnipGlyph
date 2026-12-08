//go:build windows

package recorder

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOpenAudioStreamMixerSurfacesNonNotExistOpenError(t *testing.T) {
	dir := t.TempDir()
	sysPath := filepath.Join(dir, "sys.pcm")
	if err := os.WriteFile(sysPath, make([]byte, 1024), 0o644); err != nil {
		t.Fatalf("seed sys.pcm: %v", err)
	}

	// Hold an exclusive lock (shareMode=0) on sys.pcm so os.Open returns ERROR_SHARING_VIOLATION.
	u16, err := syscall.UTF16PtrFromString(sysPath)
	if err != nil {
		t.Fatalf("utf16: %v", err)
	}
	h, err := windows.CreateFile(u16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("CreateFile exclusive lock: %v", err)
	}
	defer windows.CloseHandle(h)

	edit := DefaultEditParams(1000)
	mix, err := OpenAudioStreamMixer(sysPath, "", 0, 1000, edit)
	if mix != nil {
		_ = mix.Close()
	}
	if err == nil {
		t.Fatalf("expected OpenAudioStreamMixer to return error for locked audio track, got nil")
	}
}

type failingReaderAt struct{ err error }

func (f failingReaderAt) ReadAt([]byte, int64) (int, error) { return 0, f.err }

func TestAudioStreamMixerRecordsReadErrors(t *testing.T) {
	ioBoom := errors.New("simulated disk read error")
	edit := DefaultEditParams(1000)
	m := newAudioStreamMixer(failingReaderAt{err: ioBoom}, 48000*4, nil, 0, 0, 500, edit, nil)
	if m == nil {
		t.Fatalf("expected non-nil mixer")
	}
	_, _ = m.NextChunk(4800)
	if !errors.Is(m.Err(), ioBoom) {
		t.Fatalf("expected mixer.Err() to wrap %v, got %v", ioBoom, m.Err())
	}
}

func TestOpenAudioStreamMixerIgnoresMissingFiles(t *testing.T) {
	edit := DefaultEditParams(1000)
	mix, err := OpenAudioStreamMixer(filepath.Join(t.TempDir(), "absent_sys.pcm"), filepath.Join(t.TempDir(), "absent_mic.pcm"), 0, 1000, edit)
	if err != nil {
		t.Fatalf("expected nil error for absent audio files, got %v", err)
	}
	if mix != nil {
		_ = mix.Close()
		t.Fatalf("expected nil mixer when no audio tracks exist")
	}
	_ = io.EOF
}
