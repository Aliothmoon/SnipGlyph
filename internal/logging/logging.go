// Package logging opens size-capped log files with live runtime rotation.
package logging

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
)

// MaxSize is the byte threshold above which the log rotates to name+".1".
const MaxSize = 5 << 20

// Open opens dir/name for appending. If the file already exceeds MaxSize it
// is first renamed to name+".1", replacing any older rotation.
func Open(dir, name string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	if fi, err := os.Stat(path); err == nil && fi.Size() > MaxSize {
		_ = os.Rename(path, path+".1")
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

// Log is a thread-safe size-capped rotating log writer. Whenever a write would
// push the active log file above MaxSize, Log closes the file, renames it to
// name+".1" (replacing any previous backup), opens a fresh file, and rebinds
// runtime/debug.SetCrashOutput if enabled.
type Log struct {
	mu          sync.Mutex
	path        string
	maxBytes    int64
	file        *os.File
	size        int64
	bindCrash   bool
}

// OpenRotating opens a live size-rotating log at dir/name capped at MaxSize bytes.
func OpenRotating(dir, name string) (*Log, error) {
	return OpenRotatingWithMax(dir, name, MaxSize)
}

// OpenRotatingWithMax opens a live size-rotating log capped at maxBytes.
func OpenRotatingWithMax(dir, name string, maxBytes int64) (*Log, error) {
	if maxBytes <= 0 {
		maxBytes = MaxSize
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	if fi, err := os.Stat(path); err == nil && fi.Size() > maxBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	var sz int64
	if fi, err := f.Stat(); err == nil {
		sz = fi.Size()
	}
	return &Log{
		path:     path,
		maxBytes: maxBytes,
		file:     f,
		size:     sz,
	}, nil
}

// BindCrashOutput directs Go runtime crash dumps to the active underlying *os.File
// and automatically rebinds whenever the file rotates.
func (l *Log) BindCrashOutput() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bindCrash = true
	if l.file != nil {
		_ = debug.SetCrashOutput(l.file, debug.CrashOptions{})
	}
}

// Write appends p to the active log file, rotating live if size exceeds maxBytes.
func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return 0, os.ErrClosed
	}
	if l.size > 0 && l.size+int64(len(p)) > l.maxBytes {
		l.rotateLocked()
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	return n, err
}

func (l *Log) rotateLocked() {
	if l.file != nil {
		if l.bindCrash {
			_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		}
		_ = l.file.Close()
		l.file = nil
	}
	backup := l.path + ".1"
	_ = os.Remove(backup)
	_ = os.Rename(l.path, backup)
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	l.file = f
	l.size = 0
	if l.bindCrash {
		_ = debug.SetCrashOutput(l.file, debug.CrashOptions{})
	}
}

// Close closes the active log file handle.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	if l.bindCrash {
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		l.bindCrash = false
	}
	err := l.file.Close()
	l.file = nil
	return err
}
