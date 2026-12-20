//go:build windows

package recog

import (
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"SnipGlyph/internal/fluent/theme"
	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/gfx/host"
	"SnipGlyph/internal/ocr"
	"SnipGlyph/internal/winapi"
)

// fakeVoice logs what the speech worker asks of it.
type fakeVoice struct {
	mu       sync.Mutex
	calls    []string
	finished bool
}

func (f *fakeVoice) log(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeVoice) speak(text string) error {
	f.mu.Lock()
	f.calls = append(f.calls, "speak:"+text)
	f.finished = false
	f.mu.Unlock()
	return nil
}
func (f *fakeVoice) pause()  { f.log("pause") }
func (f *fakeVoice) resume() { f.log("resume") }
func (f *fakeVoice) purge()  { f.log("purge") }
func (f *fakeVoice) close()  { f.log("close") }
func (f *fakeVoice) done() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.finished
}

func (f *fakeVoice) finish() {
	f.mu.Lock()
	f.finished = true
	f.mu.Unlock()
	wakeSpeech()
}

func (f *fakeVoice) log0() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// useVoice makes the speech worker use mk, and waits for the worker to exit at the end.
func useVoice(t *testing.T, mk func() (voice, error)) {
	t.Helper()
	waitWorkerExit(t)
	old := newVoice
	newVoice = mk
	t.Cleanup(func() {
		speech.mu.Lock()
		owner := speech.owner
		speech.mu.Unlock()
		owner.Stop()
		waitWorkerExit(t)
		newVoice = old
	})
}

func useFakeVoice(t *testing.T) *fakeVoice {
	f := &fakeVoice{}
	useVoice(t, func() (voice, error) { f.log("new"); return f, nil })
	return f
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func workerRunning() bool {
	speech.mu.Lock()
	defer speech.mu.Unlock()
	return speech.running
}

func waitWorkerExit(t *testing.T) {
	t.Helper()
	waitFor(t, "the speech worker to exit", func() bool { return !workerRunning() })
}

func hasCall(f *fakeVoice, call string) func() bool {
	return func() bool { return slices.Contains(f.log0(), call) }
}

func TestSpeakerPausesResumesAndStops(t *testing.T) {
	f := useFakeVoice(t)
	var changes atomic.Int32
	s := NewSpeaker(func() { changes.Add(1) })

	s.Speak("hello")
	if got := s.State(); got != SpeechSpeaking {
		t.Fatalf("after Speak: state %d, want speaking", got)
	}
	waitFor(t, "speak", hasCall(f, "speak:hello"))

	s.TogglePause()
	if got := s.State(); got != SpeechPaused {
		t.Fatalf("after pause: state %d, want paused", got)
	}
	waitFor(t, "pause", hasCall(f, "pause"))
	s.TogglePause()
	if got := s.State(); got != SpeechSpeaking {
		t.Fatalf("after resume: state %d, want speaking", got)
	}
	waitFor(t, "resume", hasCall(f, "resume"))

	s.TogglePause()
	waitFor(t, "second pause", func() bool { return strings.Count(strings.Join(f.log0(), ","), "pause") == 2 })
	s.Stop()
	if got := s.State(); got != SpeechIdle {
		t.Fatalf("after Stop: state %d, want idle", got)
	}
	waitWorkerExit(t)
	want := []string{"new", "speak:hello", "pause", "resume", "pause", "purge", "resume", "close"}
	if got := f.log0(); !slices.Equal(got, want) {
		t.Fatalf("voice calls:\n got %v\nwant %v", got, want)
	}
	if n := changes.Load(); n != 5 {
		t.Fatalf("onChange ran %d times, want 5 (speak, pause, resume, pause, stop)", n)
	}
}

func TestSpeakerGoesIdleWhenReadingEnds(t *testing.T) {
	f := useFakeVoice(t)
	var changes atomic.Int32
	s := NewSpeaker(func() { changes.Add(1) })

	s.Speak("short")
	waitFor(t, "speak", hasCall(f, "speak:short"))
	f.finish()
	waitFor(t, "idle", func() bool { return s.State() == SpeechIdle })
	waitWorkerExit(t)
	if got, want := f.log0(), []string{"new", "speak:short", "close"}; !slices.Equal(got, want) {
		t.Fatalf("voice calls:\n got %v\nwant %v", got, want)
	}
	if n := changes.Load(); n != 2 {
		t.Fatalf("onChange ran %d times, want 2 (speak, end)", n)
	}
}

func TestNewestSpeakerTakesTheVoice(t *testing.T) {
	f := useFakeVoice(t)
	var aChanges atomic.Int32
	a := NewSpeaker(func() { aChanges.Add(1) })
	b := NewSpeaker(nil)

	a.Speak("one")
	a.TogglePause()
	waitFor(t, "pause", hasCall(f, "pause"))
	b.Speak("two")
	if a.State() != SpeechIdle || b.State() != SpeechSpeaking {
		t.Fatalf("states a=%d b=%d, want a idle and b speaking", a.State(), b.State())
	}
	if n := aChanges.Load(); n != 3 {
		t.Fatalf("a's onChange ran %d times, want 3 (speak, pause, cut off)", n)
	}
	waitFor(t, "second speak", hasCall(f, "speak:two"))

	// a no longer owns the voice, so it can't pause or stop b.
	a.TogglePause()
	a.Stop()
	if b.State() != SpeechSpeaking {
		t.Fatalf("b's state %d after a's Stop, want speaking", b.State())
	}
	b.Stop()
	waitWorkerExit(t)
	want := []string{"new", "speak:one", "pause", "purge", "resume", "speak:two", "purge", "close"}
	if got := f.log0(); !slices.Equal(got, want) {
		t.Fatalf("voice calls:\n got %v\nwant %v", got, want)
	}
}

func TestSpeakerGoesIdleWithoutAVoice(t *testing.T) {
	useVoice(t, func() (voice, error) { return nil, errors.New("no SAPI") })
	var changes atomic.Int32
	s := NewSpeaker(func() { changes.Add(1) })
	s.Speak("hello")
	waitWorkerExit(t)
	if s.State() != SpeechIdle {
		t.Fatalf("state %d with no voice, want idle", s.State())
	}
	if n := changes.Load(); n != 2 {
		t.Fatalf("onChange ran %d times, want 2 (speak, give up)", n)
	}
}

func TestSpeakerIgnoresEmptyText(t *testing.T) {
	f := useFakeVoice(t)
	s := NewSpeaker(nil)
	s.Speak("")
	if s.State() != SpeechIdle || workerRunning() || len(f.log0()) != 0 {
		t.Fatalf("empty text started reading: state %d, worker %v, calls %v", s.State(), workerRunning(), f.log0())
	}
}

// The tests below drive the real Windows voice, muted.

func requireTTSTests(t *testing.T) {
	if os.Getenv("SNIPGLYPH_TTS_TESTS") != "1" {
		t.Skip("set SNIPGLYPH_TTS_TESTS=1 to drive the Windows SAPI voice")
	}
}

func newMutedSAPIVoice() (voice, error) {
	v, err := newSAPIVoice()
	if err == nil {
		com.Call(v.(*sapiVoice).p, slotVoiceSetVolume, 0)
	}
	return v, err
}

const longSpeech = "SnipGlyph reads this sentence aloud so the test can cut it off. "

func TestSAPIVoicePausesAndStopsMidText(t *testing.T) {
	requireTTSTests(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	v, err := newMutedSAPIVoice()
	if err != nil {
		t.Fatalf("no SAPI voice: %v", err)
	}
	defer v.close()

	if err := v.speak(strings.Repeat(longSpeech, 40)); err != nil {
		t.Fatalf("speak: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	if v.done() {
		t.Fatal("voice finished a long text within 400ms")
	}
	v.pause()
	time.Sleep(300 * time.Millisecond)
	if v.done() {
		t.Fatal("paused voice reports it finished")
	}
	start := time.Now()
	v.purge()
	v.resume()
	waitFor(t, "the purged voice to stop", v.done)
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("the voice took %v to stop after purge", d)
	}

	// Text that would be malformed SAPI XML is read literally.
	if err := v.speak("<b and > and </ unclosed"); err != nil {
		t.Fatalf("speak text with angle brackets: %v", err)
	}
	waitFor(t, "a short text to finish", v.done)
}

func TestSpeakerStopsTheRealVoice(t *testing.T) {
	requireTTSTests(t)
	useVoice(t, newMutedSAPIVoice)
	s := NewSpeaker(nil)
	s.Speak(strings.Repeat(longSpeech, 40))
	time.Sleep(500 * time.Millisecond)
	if s.State() != SpeechSpeaking {
		t.Fatalf("state %d half a second into a long text, want speaking", s.State())
	}
	s.TogglePause()
	time.Sleep(200 * time.Millisecond)
	if s.State() != SpeechPaused {
		t.Fatalf("state %d after pause, want paused", s.State())
	}
	start := time.Now()
	s.Stop()
	waitWorkerExit(t)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("releasing the voice after Stop took %v", d)
	}

	s.Speak("short")
	waitFor(t, "a short text to end on its own", func() bool { return s.State() == SpeechIdle })
	waitWorkerExit(t)
}

func speechState() SpeechState {
	speech.mu.Lock()
	defer speech.mu.Unlock()
	return speech.state
}

// clickDIP posts a left click at (x, y) DIP in w's client area; no real cursor moves.
func clickDIP(w *host.Window, x, y float32) {
	var hwnd uintptr
	var dpi int
	host.Do(func() { hwnd, dpi = w.HWND(), w.DPI() })
	px, py := int32(x*float32(dpi)/96), int32(y*float32(dpi)/96)
	lp := uintptr(uint16(px)) | uintptr(uint16(py))<<16
	winapi.PostMessageW.Call(hwnd, 0x0201, 1, lp) // WM_LBUTTONDOWN, MK_LBUTTON
	winapi.PostMessageW.Call(hwnd, 0x0202, 0, lp) // WM_LBUTTONUP
}

func TestOCRWindowReadAloudControls(t *testing.T) {
	requireUITests(t)
	f := useFakeVoice(t)
	res := ocr.Result{Lines: []ocr.Line{{Text: "SnipGlyph read-aloud test line."}}}
	var win *host.Window
	var openErr error
	host.Do(func() { win, openErr = OpenOCRWindow(nil, res, CommonCallbacks{}) })
	if openErr != nil {
		t.Fatalf("OpenOCRWindow: %v", openErr)
	}
	defer host.Do(func() {
		if !win.Closed() {
			win.Close()
		}
	})
	time.Sleep(300 * time.Millisecond)

	// The read-aloud button and, while reading, the stop button beside it, in the toolbar
	// under the title bar.
	btnY := theme.TitlebarHeight + 6 + 14
	const toggleX, stopX = 392 + 29, 456 + 29
	snap := func(name string) {
		time.Sleep(120 * time.Millisecond)
		host.Do(func() { snapWindow(t, win, name) })
	}

	snap("ocr_tts_idle.png")
	clickDIP(win, toggleX, btnY)
	waitFor(t, "reading to start", func() bool { return speechState() == SpeechSpeaking })
	waitFor(t, "the voice to get the text", hasCall(f, "speak:SnipGlyph read-aloud test line."))
	snap("ocr_tts_speaking.png")

	clickDIP(win, toggleX, btnY)
	waitFor(t, "reading to pause", func() bool { return speechState() == SpeechPaused })
	waitFor(t, "the voice to pause", hasCall(f, "pause"))
	snap("ocr_tts_paused.png")

	clickDIP(win, stopX, btnY)
	waitFor(t, "reading to stop", func() bool { return speechState() == SpeechIdle })
	waitWorkerExit(t)
	snap("ocr_tts_stopped.png")

	// Closing the window stops its reading and lets the voice go.
	clickDIP(win, toggleX, btnY)
	waitFor(t, "reading to start again", func() bool { return speechState() == SpeechSpeaking })
	waitFor(t, "the voice to start again", func() bool { return strings.Count(strings.Join(f.log0(), "\n"), "speak:") == 2 })
	host.Do(func() { win.Close() })
	waitFor(t, "closing to stop reading", func() bool { return speechState() == SpeechIdle })
	waitWorkerExit(t)
	got := f.log0()
	if tail := got[len(got)-2:]; !slices.Equal(tail, []string{"purge", "close"}) {
		t.Fatalf("voice calls after closing the window: %v, want them to end purge, close", got)
	}
}
