//go:build ocrbench && windows && cgo

// Command ocrbench times OCR engines on the same screenshots: OneOCR
// in-process through internal/ocr, or a PP-OCR backend (rten, tract, ort,
// ncnn) through the Rust static library in native/, linked the way
// SnipGlyph links its own Rust engine. Run each engine in its own process so
// thread pools and memory figures stay separate. See README.md.
package main

/*
#cgo LDFLAGS: ${SRCDIR}/native/target/link/libocrbench_native.a -lc++ -lapi-ms-win-core-synch-l1-2-0 -lunwind -lbcrypt -ladvapi32 -lkernel32 -lntdll -luserenv -lws2_32 -ldbghelp
#include <stdint.h>
#include <stdlib.h>
typedef struct Engine Engine;
extern int32_t ob_open(const char* config, Engine** out);
extern int32_t ob_run(Engine* e, const uint8_t* bgra, uint32_t w, uint32_t h, uint32_t stride, uint8_t** out_ptr, size_t* out_len);
extern void ob_free(uint8_t* p, size_t len);
extern void ob_close(Engine* e);
extern const char* ob_last_error(void);
*/
import "C"

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"time"
	"unsafe"

	"SnipGlyph/internal/ocr"

	"golang.org/x/sys/windows"
)

type lineOut struct {
	Text     string        `json:"text"`
	Conf     float32       `json:"conf"`
	Box      [4][2]float32 `json:"box"`
	Vertical bool          `json:"vertical,omitempty"`
	Words    []wordOut     `json:"words,omitempty"`
}

type wordOut struct {
	Text string        `json:"text"`
	Conf float32       `json:"conf"`
	Box  [4][2]float32 `json:"box"`
}

// nativeRun is what ob_run returns.
type nativeRun struct {
	DetSize     [2]int             `json:"det_size"`
	Boxes       int                `json:"boxes"`
	RecWidthSum int                `json:"rec_width_sum"`
	Timing      map[string]float64 `json:"timing"`
	Lines       []lineOut          `json:"lines"`
}

type imageResult struct {
	Image     string             `json:"image"`
	W         int                `json:"w"`
	H         int                `json:"h"`
	FirstMS   float64            `json:"first_ms"`
	RunsMS    []float64          `json:"runs_ms"`
	MedianMS  float64            `json:"median_ms"`
	Breakdown map[string]float64 `json:"breakdown,omitempty"`
	DetSize   [2]int             `json:"det_size,omitempty"`
	Boxes     int                `json:"boxes,omitempty"`
	Lines     []lineOut          `json:"lines"`
}

type report struct {
	Engine string             `json:"engine"`
	Config map[string]any     `json:"config"`
	LoadMS float64            `json:"load_ms"`
	Mem    map[string]float64 `json:"mem_mb"`
	Images []imageResult      `json:"images"`
}

type engine interface {
	run(img ocr.Image) (nativeRun, error)
	close()
}

type oneOCR struct{ e *ocr.Engine }

func (o oneOCR) run(img ocr.Image) (nativeRun, error) {
	res, err := o.e.Recognize(img)
	if err != nil {
		return nativeRun{}, err
	}
	var out nativeRun
	for _, l := range res.Lines {
		lo := lineOut{Text: l.Text, Conf: l.Confidence(), Box: quad(l.Box)}
		for _, w := range l.Words {
			lo.Words = append(lo.Words, wordOut{Text: w.Text, Conf: w.Confidence, Box: quad(w.Box)})
		}
		out.Lines = append(out.Lines, lo)
	}
	return out, nil
}

func (o oneOCR) close() { o.e.Close() }

func quad(q ocr.Quad) (b [4][2]float32) {
	for i, p := range q {
		b[i] = [2]float32{p.X, p.Y}
	}
	return b
}

type native struct{ e *C.Engine }

func lastError() error { return errors.New(C.GoString(C.ob_last_error())) }

func openNative(cfg map[string]any) (*native, error) {
	b, _ := json.Marshal(cfg)
	cs := C.CString(string(b))
	defer C.free(unsafe.Pointer(cs))
	var e *C.Engine
	if C.ob_open(cs, &e) != 0 {
		return nil, lastError()
	}
	return &native{e: e}, nil
}

func (n *native) run(img ocr.Image) (nativeRun, error) {
	var p *C.uint8_t
	var l C.size_t
	pin := runtime.Pinner{}
	pin.Pin(&img.Pix[0])
	defer pin.Unpin()
	if C.ob_run(n.e, (*C.uint8_t)(unsafe.Pointer(&img.Pix[0])), C.uint32_t(img.Width), C.uint32_t(img.Height),
		C.uint32_t(img.Width*4), &p, &l) != 0 {
		return nativeRun{}, lastError()
	}
	defer C.ob_free(p, l)
	var out nativeRun
	err := json.Unmarshal(unsafe.Slice((*byte)(unsafe.Pointer(p)), int(l)), &out)
	return out, err
}

func (n *native) close() { C.ob_close(n.e) }

type memCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

// libStamp is set by build.sh to the Rust archive's hash, which makes Go
// relink when only the archive changed.
var libStamp string

func memInfo() memCounters {
	var m memCounters
	m.CB = uint32(unsafe.Sizeof(m))
	procGetProcessMemoryInfo.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&m)), uintptr(m.CB))
	return m
}

func mb(v uintptr) float64 { return float64(v) / (1 << 20) }

func loadPNG(path string) (ocr.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return ocr.Image{}, err
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		return ocr.Image{}, err
	}
	// Flatten onto white so transparent test images read as on screen.
	b := src.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for i := range rgba.Pix {
		rgba.Pix[i] = 255
	}
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			inv := 0xffff - a
			o := y*rgba.Stride + x*4
			rgba.Pix[o] = byte((r + inv) >> 8)
			rgba.Pix[o+1] = byte((g + inv) >> 8)
			rgba.Pix[o+2] = byte((bl + inv) >> 8)
			rgba.Pix[o+3] = 255
		}
	}
	return ocr.FromImage(rgba), nil
}

func collect(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, a)
			continue
		}
		m, _ := filepath.Glob(filepath.Join(a, "*.png"))
		sort.Strings(m)
		out = append(out, m...)
	}
	return out, nil
}

func median(v []float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[len(s)/2]
}

func main() {
	runtime.LockOSThread() // ob_last_error is per OS thread
	engineName := flag.String("engine", "rten", "oneocr, rten, tract, ort or ncnn")
	models := flag.String("models", "tools/ocrbench/models", "model directory")
	det := flag.String("det", "PP-OCRv6_tiny_det_onnx", "detection model folder under -models")
	rec := flag.String("rec", "PP-OCRv6_small_rec_onnx", "recognition model folder under -models")
	ext := flag.String("ext", "onnx", "model file extension: onnx, or ncnn for <name>.ncnn.param/.bin")
	threads := flag.Int("threads", 0, "inference threads (0 = backend default)")
	runs := flag.Int("runs", 5, "timed runs per image after one warm-up run")
	maxSide := flag.Int("det-max-side", 4000, "longest detector input side")
	recBatch := flag.Int("rec-batch", 1, "crops per recognition batch")
	recPar := flag.Bool("rec-par", true, "recognise lines concurrently, one crop each (ignores -rec-batch)")
	boxThresh := flag.Float64("box-thresh", 0.4, "DB box threshold")
	ortDLL := flag.String("ort-dll", "", "onnxruntime.dll for -engine ort")
	out := flag.String("out", "", "JSON report path (default stdout summary only)")
	flag.Parse()

	paths := flag.Args()
	if len(paths) == 0 {
		paths = []string{"tools/ocrbench/data/synthetic", "docs/images", "internal/ocr/testdata"}
	}
	files, err := collect(paths)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	cfg := map[string]any{"backend": *engineName, "threads": *threads, "det_max_side": *maxSide,
		"rec_batch": *recBatch, "rec_parallel": *recPar, "box_thresh": *boxThresh, "det_model": *det, "rec_model": *rec}
	start := time.Now()
	var eng engine
	if *engineName == "oneocr" {
		inst, err := ocr.Locate()
		if err == nil {
			var e *ocr.Engine
			cache := filepath.Join(os.TempDir(), "ocrbench-oneocr")
			if e, err = ocr.OpenEngine(inst, cache); err == nil {
				eng = oneOCR{e}
				cfg["oneocr_version"] = inst.Version
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "oneocr:", err)
			os.Exit(1)
		}
	} else {
		file := func(dir string) string {
			if *ext == "ncnn" {
				return filepath.Join(*models, dir, "inference.ncnn")
			}
			return filepath.Join(*models, dir, "inference.onnx")
		}
		ncfg := map[string]any{"backend": *engineName, "det": file(*det), "rec": file(*rec),
			"dict": filepath.Join(*models, *rec, "dict.json"), "threads": *threads, "ort_dll": *ortDLL,
			"det_max_side": *maxSide, "rec_batch": *recBatch, "rec_parallel": *recPar, "box_thresh": *boxThresh}
		n, err := openNative(ncfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open:", err)
			os.Exit(1)
		}
		eng = n
	}
	rep := report{Engine: *engineName, Config: cfg, LoadMS: float64(time.Since(start).Microseconds()) / 1000}
	afterLoad := memInfo()

	fmt.Printf("%s: loaded in %.0f ms, working set %.0f MB\n", *engineName, rep.LoadMS, mb(afterLoad.WorkingSetSize))
	fmt.Printf("%-34s %10s %8s %8s %8s %8s %6s\n", "image", "size", "first", "median", "det", "rec", "lines")
	for _, f := range files {
		img, err := loadPNG(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, f, err)
			continue
		}
		ir := imageResult{Image: filepath.ToSlash(f), W: img.Width, H: img.Height}
		t := time.Now()
		res, err := eng.run(img)
		ir.FirstMS = float64(time.Since(t).Microseconds()) / 1000
		if err != nil {
			fmt.Fprintln(os.Stderr, f, err)
			continue
		}
		var all []nativeRun
		for range *runs {
			t := time.Now()
			r, err := eng.run(img)
			ms := float64(time.Since(t).Microseconds()) / 1000
			if err != nil {
				fmt.Fprintln(os.Stderr, f, err)
				break
			}
			ir.RunsMS = append(ir.RunsMS, ms)
			all = append(all, r)
		}
		if len(ir.RunsMS) == 0 {
			ir.RunsMS = []float64{ir.FirstMS}
			all = []nativeRun{res}
		}
		ir.MedianMS = median(ir.RunsMS)
		// Breakdown of the run closest to the median.
		best := 0
		for i, v := range ir.RunsMS {
			if abs(v-ir.MedianMS) < abs(ir.RunsMS[best]-ir.MedianMS) {
				best = i
			}
		}
		ir.Breakdown = all[best].Timing
		ir.DetSize = all[best].DetSize
		ir.Boxes = all[best].Boxes
		ir.Lines = all[best].Lines
		rep.Images = append(rep.Images, ir)
		fmt.Printf("%-34s %10s %8.0f %8.0f %8.0f %8.0f %6d\n", trim(filepath.Base(f), 34), fmt.Sprintf("%dx%d", img.Width, img.Height),
			ir.FirstMS, ir.MedianMS, ir.Breakdown["det"], ir.Breakdown["rec"], len(ir.Lines))
	}
	end := memInfo()
	rep.Mem = map[string]float64{"after_load": mb(afterLoad.WorkingSetSize), "peak_working_set": mb(end.PeakWorkingSetSize),
		"peak_private": mb(end.PeakPagefileUsage), "end_working_set": mb(end.WorkingSetSize)}
	fmt.Printf("memory: peak working set %.0f MB, peak private %.0f MB\n", rep.Mem["peak_working_set"], rep.Mem["peak_private"])
	eng.close()
	if *out != "" {
		b, _ := json.MarshalIndent(rep, "", " ")
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func trim(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
