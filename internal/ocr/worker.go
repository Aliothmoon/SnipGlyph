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
	"strings"
)

// Worker protocol, over the worker's stdin/stdout. Every frame is a
// little-endian uint32 payload length followed by the payload.
//
//	worker -> client  hello      JSON, once, after the engine is ready
//	client -> worker  request    uint32 width, uint32 height, BGRA pixels
//	worker -> client  response   JSON
//
// The worker exits when its stdin closes.

const maxFrame = 1 << 30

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

//go:embed testdata/selftest.png
var selfTestPNG []byte

// ServeWorker loads OneOCR (staging its DLLs under cacheDir when needed),
// or the built-in engine when OneOCR is unavailable, checks it on a built-in
// image and then answers requests from r on w until r is closed.
func ServeWorker(r io.Reader, w io.Writer, cacheDir string) error {
	return ServeWorkerWith(r, w, WorkerOptions{CacheDir: cacheDir})
}

// ServeWorkerWith is ServeWorker with explicit options.
func ServeWorkerWith(r io.Reader, w io.Writer, opts WorkerOptions) error {
	e, h, err := openRecognizer(opts)
	if err != nil {
		_ = writeJSON(w, hello{wireError: makeWireError(err)})
		return err
	}
	defer e.Close()
	if err := writeJSON(w, h); err != nil {
		return err
	}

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
		var resp response
		img, err := decodeRequest(frame)
		if err == nil {
			resp.Result, err = e.Recognize(img)
		}
		if err != nil {
			resp.wireError = makeWireError(err)
		}
		if err := writeJSON(w, resp); err != nil {
			return err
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
	b, err := openBuiltin()
	if err != nil {
		return nil, hello{}, err
	}
	if err := selfTest(b); err != nil {
		b.Close()
		detail := err.Error()
		if oe := (*Error)(nil); errors.As(err, &oe) && oe.Code == ErrCodeSelfTest {
			detail = "self-test: " + oe.Detail // without OneOCR's name in it
		}
		return nil, hello{}, &Error{Code: ErrCodeBuiltin, Detail: detail}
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

// selfTest catches an engine that loads fine but no longer reads text the
// way this package expects, such as after a Snipping Tool update.
func selfTest(e recognizer) error {
	src, err := png.Decode(bytes.NewReader(selfTestPNG))
	if err != nil {
		return err
	}
	res, err := e.Recognize(FromImage(src))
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

func decodeRequest(p []byte) (Image, error) {
	if len(p) < 8 {
		return Image{}, errors.New("short request")
	}
	img := Image{
		Width:  int(binary.LittleEndian.Uint32(p[0:])),
		Height: int(binary.LittleEndian.Uint32(p[4:])),
		Pix:    p[8:],
	}
	if img.Width*img.Height*4 != len(img.Pix) {
		return Image{}, fmt.Errorf("request %dx%d carries %d bytes", img.Width, img.Height, len(img.Pix))
	}
	return img, nil
}

func writeJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	buf := make([]byte, 4+len(data))
	binary.LittleEndian.PutUint32(buf, uint32(len(data)))
	copy(buf[4:], data)
	_, err = w.Write(buf)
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
