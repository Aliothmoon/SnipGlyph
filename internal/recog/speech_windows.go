//go:build windows

package recog

import (
	"runtime"
	"sync"
	"time"
)

// SpeechState is what a window's read-aloud controls show.
type SpeechState int

const (
	SpeechIdle SpeechState = iota
	SpeechSpeaking
	SpeechPaused
)

// voice is one text-to-speech engine instance. A speech worker creates it, calls it and closes
// it on one locked OS thread.
type voice interface {
	speak(text string) error // drop anything queued and start text, without waiting
	pause()
	resume()
	purge() // stop and drop everything queued
	done() bool
	close()
}

// newVoice is swapped out by tests.
var newVoice = newSAPIVoice

// speechPoll is how often a worker checks whether the voice has finished reading.
const speechPoll = 100 * time.Millisecond

// Speaker is one window's handle on the app's single voice. Only one Speaker reads at a time:
// starting another one stops it, and a Speaker can pause or stop only its own reading.
type Speaker struct {
	onChange func() // called on any goroutine when State changes
}

// NewSpeaker returns a Speaker that calls onChange whenever its State changes, from any
// goroutine; onChange must not call back into the Speaker.
func NewSpeaker(onChange func()) *Speaker {
	return &Speaker{onChange: onChange}
}

// speech is what the UI wants the voice to do; the worker brings the voice in line with it.
var speech struct {
	mu      sync.Mutex
	owner   *Speaker // whose reading the voice is on, nil when idle
	state   SpeechState
	text    string // an utterance the worker has yet to start
	pending bool
	gen     uint64 // bumped by every Speak, so a finished utterance can't end a newer one
	running bool   // a worker goroutine is alive
	wake    chan struct{}
}

func init() { speech.wake = make(chan struct{}, 1) }

func wakeSpeech() {
	select {
	case speech.wake <- struct{}{}:
	default:
	}
}

func (s *Speaker) notify() {
	if s != nil && s.onChange != nil {
		s.onChange()
	}
}

// State reports whether s is reading, paused, or neither.
func (s *Speaker) State() SpeechState {
	speech.mu.Lock()
	defer speech.mu.Unlock()
	if speech.owner != s {
		return SpeechIdle
	}
	return speech.state
}

// Speak reads text aloud from the start, cutting off whatever any Speaker was reading.
func (s *Speaker) Speak(text string) {
	if text == "" {
		return
	}
	speech.mu.Lock()
	prev := speech.owner
	speech.owner, speech.state = s, SpeechSpeaking
	speech.text, speech.pending = text, true
	speech.gen++
	if !speech.running {
		speech.running = true
		go speechWorker()
	}
	speech.mu.Unlock()
	wakeSpeech()
	if prev != s {
		prev.notify()
	}
	s.notify()
}

// TogglePause pauses s's reading, or resumes it if paused.
func (s *Speaker) TogglePause() {
	speech.mu.Lock()
	if speech.owner != s {
		speech.mu.Unlock()
		return
	}
	if speech.state == SpeechPaused {
		speech.state = SpeechSpeaking
	} else {
		speech.state = SpeechPaused
	}
	speech.mu.Unlock()
	wakeSpeech()
	s.notify()
}

// Stop ends s's reading, if it is the one reading, and lets the voice go.
func (s *Speaker) Stop() {
	speech.mu.Lock()
	if speech.owner != s {
		speech.mu.Unlock()
		return
	}
	speech.owner, speech.state = nil, SpeechIdle
	speech.text, speech.pending = "", false
	speech.mu.Unlock()
	wakeSpeech()
	s.notify()
}

// endSpeech goes back to idle, unless a newer Speak than gen has come in, and reports the
// Speaker that stopped reading.
func endSpeech(gen uint64) *Speaker {
	speech.mu.Lock()
	defer speech.mu.Unlock()
	if speech.gen != gen || speech.pending {
		return nil
	}
	owner := speech.owner
	speech.owner, speech.state = nil, SpeechIdle
	return owner
}

// speechWorker owns the voice from the first Speak until reading stops or ends, then releases
// it and exits. It never calls the voice while holding speech.mu, so the UI thread can't block
// on a slow audio device.
func speechWorker() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	v, err := newVoice()
	if err != nil {
		speech.mu.Lock()
		owner := speech.owner
		speech.owner, speech.state = nil, SpeechIdle
		speech.text, speech.pending = "", false
		speech.running = false
		speech.mu.Unlock()
		owner.notify()
		return
	}
	defer v.close()

	var (
		paused  bool   // the voice is paused
		reading bool   // the voice has an utterance in hand
		gen     uint64 // the Speak it is reading
	)
	stopVoice := func() {
		if reading {
			v.purge()
			reading = false
		}
		if paused {
			v.resume()
			paused = false
		}
	}
	poll := time.NewTimer(speechPoll)
	defer poll.Stop()
	for {
		speech.mu.Lock()
		state := speech.state
		text, start := speech.text, speech.pending
		speech.text, speech.pending = "", false
		if start {
			gen = speech.gen
		}
		if state == SpeechIdle && !start {
			speech.running = false
			speech.mu.Unlock()
			stopVoice()
			return
		}
		speech.mu.Unlock()

		if start {
			stopVoice()
			if err := v.speak(text); err != nil {
				endSpeech(gen).notify()
				continue
			}
			reading = true
		}
		switch {
		case state == SpeechPaused && !paused:
			v.pause()
			paused = true
		case state == SpeechSpeaking && paused:
			v.resume()
			paused = false
		}
		if reading && !paused && !start && v.done() {
			reading = false
			endSpeech(gen).notify()
			continue
		}

		if paused { // nothing can finish while paused
			<-speech.wake
			continue
		}
		poll.Reset(speechPoll)
		select {
		case <-speech.wake:
		case <-poll.C:
		}
	}
}
