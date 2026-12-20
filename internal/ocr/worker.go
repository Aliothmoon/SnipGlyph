package ocr

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"runtime/debug"
	"strings"

	"golang.org/x/sys/windows"
)

// Worker protocol, over the worker's stdin/stdout. Every frame is a
// little-endian uint32 payload length followed by the payload.
//
//	worker -> client  hello      JSON, once, after the engine is ready
//	client -> worker  request    inline: [uint32 w][uint32 h][BGRA pixels]
//	                             or SHM: [0xFFFFFFFF][uint32 w][uint32 h][uint32 byteLen][uint64 section handle in the worker]
//	worker -> client  response   JSON
//
// The worker exits when its stdin closes.

const (
	maxFrame         = 1 << 30
	maxReuseFrameBuf = 4 << 20 // release large inline buffers (e.g. 4K / long capture) right after use
	freeOSMemThresh  = 8 << 20 // nudge Go's scavenger back to OS after large frames
)

// WorkerOptions configures ServeWorkerWith.
type WorkerOptions struct {
	CacheDir  string
	CustomDir string
	ExeDir    string
	// Engine is EngineAuto (default), EngineOneOCR or EngineBuiltin.
	Engine string
}

// recognizer is an OCR engine the worker serves: OneOCR or the built-in one.
type recognizer interface {
	Recognize(Image) (Result, error)
	Close()
}

// rawRecognizer is an optional fast path for engines that already produce JSON
// shaped like ocr.Result, avoiding a redundant Unmarshal + Marshal in the worker.
type rawRecognizer interface {
	RecognizeRaw(Image) ([]byte, error)
}

type wireError struct {
	Error       string  `json:"error,omitempty"`
	ErrorCode   ErrCode `json:"error_code,omitempty"`
	ErrorArg    string  `json:"error_arg,omitempty"`
	ErrorDetail string  `json:"error_detail,omitempty"`
}

func makeWireError(err error) wireError {
	if err == nil {
		return wireError{}
	}
	var oe *Error
	if errors.As(err, &oe) {
		return wireError{
			Error:       oe.Error(),
			ErrorCode:   oe.Code,
			ErrorArg:    oe.Arg,
			ErrorDetail: oe.Detail,
		}
	}
	return wireError{Error: err.Error()}
}

func (w wireError) err() error {
	if w.ErrorCode != "" {
		return &Error{Code: w.ErrorCode, Arg: w.ErrorArg, Detail: w.ErrorDetail}
	}
	if w.Error != "" {
		return errors.New(w.Error)
	}
	return nil
}

type hello struct {
	Version string `json:"version,omitempty"`
	Source  Source `json:"source,omitempty"`
	Dir     string `json:"dir,omitempty"`
	wireError
}

type response struct {
	Result Result `json:"result"`
	wireError
}

type rawResponse struct {
	Result json.RawMessage `json:"result,omitempty"`
	wireError
}

//go:embed testdata/selftest.png
var selfTestPNG []byte

// ServeWorker loads OneOCR (staging its DLLs under cacheDir when needed),
// or the built-in engine when OneOCR is unavailable, and answers requests
// from r on w until r is closed.
func ServeWorker(r io.Reader, w io.Writer, cacheDir string) error {
	return ServeWorkerWith(r, w, WorkerOptions{CacheDir: cacheDir})
}

// ServeWorkerWith is ServeWorker with explicit options.
func ServeWorkerWith(r io.Reader, w io.Writer, opts WorkerOptions) error {
	bw := bufio.NewWriterSize(w, 64*1024)
	e, h, err := openRecognizer(opts)
	if err != nil {
		_ = writeJSONBuffered(bw, hello{wireError: makeWireError(err)})
		return err
	}
	defer e.Close()
	if err := writeJSONBuffered(bw, h); err != nil {
		return err
	}

	rawEng, hasRaw := e.(rawRecognizer)
	br := bufio.NewReaderSize(r, 64*1024)
	var frameBuf []byte
	for {
		var err error
		frameBuf, err = readFrameInto(br, frameBuf)
		frame := frameBuf
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}

		img, cleanup, err := decodeRequest(frame)
		pixBytes := len(img.Pix)
		if hasRaw {
			var resp rawResponse
			if err == nil {
				var raw []byte
				raw, err = rawEng.RecognizeRaw(img)
				if err == nil {
					resp.Result = json.RawMessage(raw)
				}
			}
			if cleanup != nil {
				cleanup()
			}
			if err != nil {
				resp.wireError = makeWireError(err)
			}
			if err := writeJSONBuffered(bw, resp); err != nil {
				return err
			}
		} else {
			var resp response
			if err == nil {
				resp.Result, err = e.Recognize(img)
			}
			if cleanup != nil {
				cleanup()
			}
			if err != nil {
				resp.wireError = makeWireError(err)
			}
			if err := writeJSONBuffered(bw, resp); err != nil {
				return err
			}
		}

		// Never pin 32+ MiB inline frames across the idle lifetime.
		if cap(frameBuf) > maxReuseFrameBuf {
			frameBuf = nil
		}
		if pixBytes >= freeOSMemThresh {
			debug.FreeOSMemory()
		}
	}
}

// openRecognizer opens the engine opts.Engine asks for. In auto mode a
// OneOCR that is missing, fails to load or fails its self-test gives way to
// the built-in engine; the OneOCR error is then only logged.
func openRecognizer(opts WorkerOptions) (recognizer, hello, error) {
	engine := NormalizeEngine(opts.Engine)
	if engine != EngineBuiltin {
		e, inst, err := openOneOCR(opts)
		if err == nil {
			return e, hello{Version: inst.Version, Source: inst.Source, Dir: inst.Dir}, nil
		}
		if engine == EngineOneOCR || BuiltinVersion() == "" {
			return nil, hello{}, err
		}
		slog.Info("OneOCR unavailable, using the built-in OCR engine", "err", err)
	}
	// The built-in engine is statically linked with SHA-256-verified models;
	// skipping selfTest saves ~35-45 ms on cold start and avoids spinning up
	// Rayon threads when Warm() is cancelled before capture.
	b, err := openBuiltin()
	if err != nil {
		return nil, hello{}, err
	}
	return b, hello{Version: BuiltinVersion(), Source: SourceBuiltin}, nil
}

func openOneOCR(opts WorkerOptions) (*Engine, Install, error) {
	inst, err := LocateWith(LocateOptions{
		ExeDir:    opts.ExeDir,
		CustomDir: opts.CustomDir,
	})
	if err != nil {
		return nil, Install{}, err
	}
	e, err := OpenEngine(inst, opts.CacheDir)
	if err != nil {
		return nil, Install{}, err
	}
	if err := selfTest(e); err != nil {
		e.Close()
		return nil, Install{}, err
	}
	return e, inst, nil
}

// SelfTestImage returns the small embedded test bitmap used to verify that an
// OCR engine loads and recognises text end to end.
func SelfTestImage() (Image, error) {
	src, err := png.Decode(bytes.NewReader(selfTestPNG))
	if err != nil {
		return Image{}, err
	}
	return FromImage(src), nil
}

// selfTest catches an engine that loads fine but no longer reads text the
// way this package expects, such as after a Snipping Tool update.
func selfTest(e recognizer) error {
	img, err := SelfTestImage()
	if err != nil {
		return err
	}
	res, err := e.Recognize(img)
	if err != nil {
		return wrapErr(ErrCodeSelfTest, "", err)
	}
	if !strings.Contains(res.Text(), "SnipGlyph") {
		return &Error{Code: ErrCodeSelfTest, Detail: fmt.Sprintf("got %q", res.Text())}
	}
	return nil
}

func writeRequest(w io.Writer, img Image) error {
	var hdr [12]byte
	binary.LittleEndian.PutUint32(hdr[0:], uint32(8+len(img.Pix)))
	binary.LittleEndian.PutUint32(hdr[4:], uint32(img.Width))
	binary.LittleEndian.PutUint32(hdr[8:], uint32(img.Height))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(img.Pix)
	return err
}

func writeSHMRequest(w io.Writer, width, height, byteLen int, remote uint64) error {
	const payloadLen = 24
	var buf [4 + payloadLen]byte
	binary.LittleEndian.PutUint32(buf[0:], payloadLen)
	binary.LittleEndian.PutUint32(buf[4:], shmMagicWidth)
	binary.LittleEndian.PutUint32(buf[8:], uint32(width))
	binary.LittleEndian.PutUint32(buf[12:], uint32(height))
	binary.LittleEndian.PutUint32(buf[16:], uint32(byteLen))
	binary.LittleEndian.PutUint64(buf[20:], remote)
	_, err := w.Write(buf[:])
	return err
}

func decodeRequest(p []byte) (Image, func(), error) {
	if len(p) < 8 {
		return Image{}, nil, errors.New("short request")
	}
	w0 := binary.LittleEndian.Uint32(p[0:])
	if w0 == shmMagicWidth {
		if len(p) != 24 {
			return Image{}, nil, errors.New("bad shm request")
		}
		w := int(binary.LittleEndian.Uint32(p[4:]))
		h := int(binary.LittleEndian.Uint32(p[8:]))
		byteLen := int(binary.LittleEndian.Uint32(p[12:]))
		section := windows.Handle(binary.LittleEndian.Uint64(p[16:]))
		if w <= 0 || h <= 0 || w*h*4 != byteLen {
			_ = windows.CloseHandle(section)
			return Image{}, nil, fmt.Errorf("shm request %dx%d carries %d bytes", w, h, byteLen)
		}
		pix, cleanup, err := mapFrameSHM(section, byteLen)
		if err != nil {
			return Image{}, nil, err
		}
		return Image{Width: w, Height: h, Pix: pix}, cleanup, nil
	}
	img := Image{
		Width:  int(w0),
		Height: int(binary.LittleEndian.Uint32(p[4:])),
		Pix:    p[8:],
	}
	if img.Width <= 0 || img.Height <= 0 || img.Width*img.Height*4 != len(img.Pix) {
		return Image{}, nil, fmt.Errorf("request %dx%d carries %d bytes", img.Width, img.Height, len(img.Pix))
	}
	return img, nil, nil
}

func writeJSONBuffered(bw *bufio.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(data)))
	if _, err := bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := bw.Write(data); err != nil {
		return err
	}
	return bw.Flush()
}

func writeJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], uint32(len(data)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func readJSON(r io.Reader, v any) error {
	p, err := readFrame(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(p, v)
}

func readFrame(r io.Reader) ([]byte, error) {
	return readFrameInto(r, nil)
}

func readFrameInto(r io.Reader, reuse []byte) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := int(binary.LittleEndian.Uint32(hdr[:]))
	if uint32(n) > maxFrame {
		return nil, fmt.Errorf("frame of %d bytes exceeds limit", n)
	}
	var p []byte
	if cap(reuse) >= n {
		p = reuse[:n]
	} else {
		p = make([]byte, n)
	}
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, fmt.Errorf("read frame: %w", io.ErrUnexpectedEOF)
	}
	return p, nil
}
