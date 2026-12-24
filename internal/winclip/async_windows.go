//go:build windows

package winclip

import (
	"context"
	"image"
	"log/slog"
	"sync"
	"time"
)

// DefaultWriteTimeout bounds every asynchronous clipboard write so a hung
// clipboard owner in another process can never freeze SnipGlyph.
const DefaultWriteTimeout = 2 * time.Second

type asyncWriteJob struct {
	run    func(context.Context) error
	onDone func(error)
}

var (
	asyncQueueOnce sync.Once
	asyncQueueCh   chan asyncWriteJob
)

func enqueueAsyncWrite(run func(context.Context) error, onDone func(error)) {
	asyncQueueOnce.Do(func() {
		asyncQueueCh = make(chan asyncWriteJob, 32)
		go func() {
			for job := range asyncQueueCh {
				ctx, cancel := context.WithTimeout(context.Background(), DefaultWriteTimeout)
				err := job.run(ctx)
				cancel()
				if err != nil {
					slog.Warn("async clipboard write", "err", err)
				}
				if job.onDone != nil {
					job.onDone(err)
				}
			}
		}()
	})

	job := asyncWriteJob{run: run, onDone: onDone}
	select {
	case asyncQueueCh <- job:
	default:
		// Queue full under extreme spam: run in its own bounded goroutine rather than blocking UI.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), DefaultWriteTimeout)
			err := job.run(ctx)
			cancel()
			if err != nil {
				slog.Warn("async clipboard write", "err", err)
			}
			if job.onDone != nil {
				job.onDone(err)
			}
		}()
	}
}

// SetTextAsync writes UTF-16 text to the clipboard off the UI thread with DefaultWriteTimeout.
//
//go:noinline
func SetTextAsync(text string, opts WriteOptions, onDone func(error)) {
	enqueueAsyncWrite(func(ctx context.Context) error {
		return SetText(ctx, text, opts)
	}, onDone)
}

// SetImageAsync encodes and writes an image to the clipboard off the UI thread with DefaultWriteTimeout.
func SetImageAsync(img *image.NRGBA, attachFileIfTransparent bool, onDone func(error)) {
	if img == nil {
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	enqueueAsyncWrite(func(ctx context.Context) error {
		return SetImage(ctx, img, attachFileIfTransparent)
	}, onDone)
}

// SetImageAndFileAsync encodes and writes both raster image and file path off the UI thread with DefaultWriteTimeout.
func SetImageAndFileAsync(img *image.NRGBA, filePath string, onDone func(error)) {
	enqueueAsyncWrite(func(ctx context.Context) error {
		return SetImageAndFile(ctx, img, filePath)
	}, onDone)
}

// SetFilesAsync writes CF_HDROP file paths off the UI thread with DefaultWriteTimeout.
func SetFilesAsync(paths []string, onDone func(error)) {
	copied := append([]string(nil), paths...)
	enqueueAsyncWrite(func(ctx context.Context) error {
		return SetFiles(ctx, copied)
	}, onDone)
}

// SetGIFBytesAsync writes an animated GIF across CF_HDROP, "GIF", "image/gif", and fallback CF_DIB off the UI thread.
func SetGIFBytesAsync(gifBytes []byte, onDone func(error)) {
	if len(gifBytes) == 0 {
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	copied := append([]byte(nil), gifBytes...)
	enqueueAsyncWrite(func(ctx context.Context) error {
		return SetGIFBytes(ctx, copied)
	}, onDone)
}
