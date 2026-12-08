package save

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"SnipGlyph/internal/native"
)

// MetadataMode controls how EXIF/ICC/text metadata is handled on export.
type MetadataMode string

const (
	MetadataPrivacy MetadataMode = "privacy" // Strip GPS/camera/serial/XMP/tEXt, keep ICC/sRGB
	MetadataKeep    MetadataMode = "keep"    // Preserve EXIF + ICC
	MetadataStrip   MetadataMode = "strip"   // Strip all non-essential metadata
)

// ExportPreset represents one-click smart compression profiles.
type ExportPreset int

const (
	PresetLosslessArchive ExportPreset = iota // 无损归档 (PNG oxipng + alpha opt)
	PresetScreenshotBest                      // 截图最优 (WebP VP8L 无损)
	PresetWebLite                             // 网页轻量化 (WebP 有损 Q82 + sRGB)
	PresetPngQuant                            // 轻量化 PNG-8 (256 色抖动 + oxipng)
)

// ExportCapabilities optionally constrains the export dialog for specialized flows (e.g. stitch).
type ExportCapabilities struct {
	AllowedFormats []Format
	DisableResize  bool
	DisableBatch   bool
}

// ExportSource carries the image and optional source metadata/bytes for single-image or batch export.
type ExportSource struct {
	Image       *image.NRGBA
	SourcePath  string
	SourceBytes []byte // Set ONLY when pixels are unmodified from original encoded file bytes
	SourceSize  int64  // Original file size in bytes (0 = auto-estimate)
	SourceFmt   Format
	EXIFBytes   []byte
	ICCProfile  []byte
	Meta        Meta
	InitialDir  string
	Caps        ExportCapabilities
}

// ExportOptions configures the native compression, resizing, metadata, and Target-KB pipeline.
type ExportOptions struct {
	Format         Format
	Lossless       bool
	Quality        int                 // 1..100
	Effort         int                 // 0..6 (PNG: 0..5=oxipng libdeflate, 6=Zopfli; WebP: 0..6)
	OptimizeAlpha  bool                // PNG: zero RGB under alpha==0
	PNGQuantize    bool                // PNG-8 via quantette/exoquant
	PNGColors      int                 // 2..256
	PNGDither      bool                // Floyd-Steinberg dithering for PNG-8
	NearLossless   bool                // WebP VP8L near_lossless preprocessing
	Chroma444      bool                // JPEG 4:4:4 (sharp UI text) vs 4:2:0
	Progressive    bool                // JPEG progressive scan
	MatteRGB       [3]uint8            // JPEG alpha flatten background
	HasMatte       bool                // false => default white (255,255,255)
	MetadataMode   MetadataMode        // "privacy" | "keep" | "strip"
	ConvertSRGB    bool                // Convert embedded ICC -> sRGB before encoding
	WriteEXIF      bool                // Synthesize SnipGlyph minimal EXIF when MetadataMode == keep & no source EXIF
	AppVersion     string
	Now            time.Time
	ResizeW        int                 // 0 = keep original width
	ResizeH        int                 // 0 = keep original height
	ResizeFilter   native.ResizeFilter // Lanczos3 / CatmullRom / Bilinear / Nearest
	TargetKB       int                 // 0 = disabled; >0 = binary-search solver
	AllowAutoScale bool                // Downscale progressively if TargetKB cannot be met at min quality
	PDFUseJPEG     bool                // PDF embedded stream: false=FlateDecode lossless, true=DCTDecode JPEG
	PDFDPI         float64             // PDF physical DPI (default 96)
	MaxThreads     uint32              // 0=auto Rayon (interactive), 1=single-threaded (batch pool)
}

// ExportResult holds the encoded payload and telemetry from Export.
type ExportResult struct {
	Data          []byte
	Format        Format
	Width         int
	Height        int
	FinalQuality  int
	FloorExceeded bool
	UsedNative    bool
	Duration      time.Duration
}

// DefaultExportOptions returns sensible production defaults for format.
func DefaultExportOptions(format Format) ExportOptions {
	if format == "" {
		format = FormatPNG
	}
	opts := ExportOptions{
		Format:        format,
		Lossless:      format == FormatPNG || format == FormatQOI || format == FormatTIFF || format == FormatBMP || format == FormatPDF,
		Quality:       88,
		Effort:        3,
		OptimizeAlpha: true,
		PNGColors:     256,
		PNGDither:     true,
		Chroma444:     false,
		Progressive:   true,
		MatteRGB:      [3]uint8{255, 255, 255},
		HasMatte:      true,
		MetadataMode:  MetadataPrivacy,
		ResizeFilter:  native.ResizeLanczos3,
		PDFDPI:        96,
	}
	if format == FormatWebP {
		opts.Lossless = true
		opts.Effort = 4
	}
	return opts
}

// PresetOptions returns the pre-tuned ExportOptions for a smart preset.
func PresetOptions(p ExportPreset) ExportOptions {
	switch p {
	case PresetScreenshotBest:
		o := DefaultExportOptions(FormatWebP)
		o.Lossless = true
		o.Effort = 4
		o.NearLossless = false
		o.MetadataMode = MetadataPrivacy
		return o
	case PresetWebLite:
		o := DefaultExportOptions(FormatWebP)
		o.Lossless = false
		o.Quality = 82
		o.Effort = 4
		o.ConvertSRGB = true
		o.MetadataMode = MetadataStrip
		return o
	case PresetPngQuant:
		o := DefaultExportOptions(FormatPNG)
		o.Lossless = false
		o.PNGQuantize = true
		o.PNGColors = 256
		o.PNGDither = true
		o.Effort = 3
		o.OptimizeAlpha = true
		o.MetadataMode = MetadataPrivacy
		return o
	default: // PresetLosslessArchive
		o := DefaultExportOptions(FormatPNG)
		o.Lossless = true
		o.PNGQuantize = false
		o.Effort = 4
		o.OptimizeAlpha = true
		o.MetadataMode = MetadataPrivacy
		return o
	}
}

func isPNGMagic(b []byte) bool {
	return len(b) >= 8 &&
		b[0] == 0x89 && b[1] == 0x50 && b[2] == 0x4E && b[3] == 0x47 &&
		b[4] == 0x0D && b[5] == 0x0A && b[6] == 0x1A && b[7] == 0x0A
}

func imgToContiguousRGBA(img *image.NRGBA) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	ox := b.Min.X - img.Rect.Min.X
	oy := b.Min.Y - img.Rect.Min.Y
	if ox == 0 && oy == 0 && img.Stride == w*4 && len(img.Pix) >= h*w*4 {
		return img.Pix[:h*w*4]
	}
	out := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		srcRow := img.Pix[(oy+y)*img.Stride+ox*4 : (oy+y)*img.Stride+(ox+w)*4]
		copy(out[y*w*4:(y+1)*w*4], srcRow)
	}
	return out
}

func rgbaToNRGBA(rgba []byte, w, h int) *image.NRGBA {
	return &image.NRGBA{
		Pix:    rgba,
		Stride: w * 4,
		Rect:   image.Rect(0, 0, w, h),
	}
}

func normalizeExportOpts(opts ExportOptions) ExportOptions {
	if opts.Format == "" {
		opts.Format = FormatPNG
	}
	if opts.Quality <= 0 || opts.Quality > 100 {
		opts.Quality = 88
	}
	if opts.Effort < 0 {
		opts.Effort = 0
	}
	if opts.Effort > 6 {
		opts.Effort = 6
	}
	if opts.PNGColors < 2 {
		opts.PNGColors = 256
	}
	if opts.PNGColors > 256 {
		opts.PNGColors = 256
	}
	if !opts.HasMatte {
		opts.MatteRGB = [3]uint8{255, 255, 255}
		opts.HasMatte = true
	}
	if opts.MetadataMode == "" {
		opts.MetadataMode = MetadataPrivacy
	}
	if opts.PDFDPI <= 0 {
		opts.PDFDPI = 96
	}
	if opts.AppVersion == "" {
		opts.AppVersion = "SnipGlyph"
	}
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	return opts
}

// Export encodes src according to opts using SnipGlyph's native Rust+C compression engine
// (with automatic pure-Go fallback when compiled with CGO_ENABLED=0).
func Export(src ExportSource, opts ExportOptions) (ExportResult, error) {
	start := time.Now()
	opts = normalizeExportOpts(opts)

	if src.Image == nil && len(src.SourceBytes) == 0 {
		return ExportResult{}, errors.New("empty export source")
	}

	var srcW, srcH int
	if src.Image != nil {
		srcW, srcH = src.Image.Bounds().Dx(), src.Image.Bounds().Dy()
	}

	dstW, dstH := opts.ResizeW, opts.ResizeH
	if dstW <= 0 {
		dstW = srcW
	}
	if dstH <= 0 {
		dstH = srcH
	}

	// Zero-decode fast path: lossless PNG re-optimization directly on unmodified PNG bytes.
	if opts.Format == FormatPNG &&
		opts.Lossless &&
		!opts.PNGQuantize &&
		opts.TargetKB <= 0 &&
		!opts.ConvertSRGB &&
		(dstW == srcW && dstH == srcH) &&
		isPNGMagic(src.SourceBytes) {
		optData, err := native.OptimizePNG(
			src.SourceBytes,
			uint8(opts.Effort),
			opts.OptimizeAlpha,
			string(opts.MetadataMode),
			opts.MaxThreads,
		)
		if err == nil && len(optData) > 0 {
			return ExportResult{
				Data:         optData,
				Format:       FormatPNG,
				Width:        srcW,
				Height:       srcH,
				FinalQuality: 100,
				UsedNative:   true,
				Duration:     time.Since(start),
			}, nil
		}
		if src.Image == nil {
			if err != nil {
				return ExportResult{}, err
			}
			return ExportResult{
				Data:         append([]byte(nil), src.SourceBytes...),
				Format:       FormatPNG,
				Width:        srcW,
				Height:       srcH,
				FinalQuality: 100,
				Duration:     time.Since(start),
			}, nil
		}
	}

	if src.Image == nil || src.Image.Bounds().Empty() {
		return ExportResult{}, errors.New("empty image")
	}

	rgba := imgToContiguousRGBA(src.Image)
	curW, curH := srcW, srcH
	if dstW != curW || dstH != curH {
		resized, err := resizeRGBABest(rgba, curW, curH, dstW, dstH, opts.ResizeFilter)
		if err != nil {
			return ExportResult{}, err
		}
		rgba = resized
		curW, curH = dstW, dstH
	}

	exifPayload, iccPayload := resolveMetadataPayloads(src, opts, curW, curH)

	if opts.TargetKB > 0 {
		res, err := solveTargetKB(rgba, curW, curH, opts, exifPayload, iccPayload)
		res.Duration = time.Since(start)
		return res, err
	}

	data, usedNative, err := encodeOnce(rgba, curW, curH, opts, exifPayload, iccPayload)
	if err != nil {
		return ExportResult{}, err
	}
	return ExportResult{
		Data:         data,
		Format:       opts.Format,
		Width:        curW,
		Height:       curH,
		FinalQuality: opts.Quality,
		UsedNative:   usedNative,
		Duration:     time.Since(start),
	}, nil
}

func resolveMetadataPayloads(src ExportSource, opts ExportOptions, w, h int) (exif, icc []byte) {
	switch opts.MetadataMode {
	case MetadataKeep:
		if len(src.EXIFBytes) > 0 {
			exif = src.EXIFBytes
		} else if opts.WriteEXIF {
			exif = buildMinimalEXIF(opts.Now, opts.AppVersion, w, h)
		}
		icc = src.ICCProfile
	case MetadataPrivacy:
		// Strip GPS/camera EXIF; keep ICC profile (or pass it for sRGB conversion).
		icc = src.ICCProfile
	case MetadataStrip:
		// If ConvertSRGB is requested, pass source ICC so Rust converts pixels before stripping.
		if opts.ConvertSRGB {
			icc = src.ICCProfile
		}
	}
	return exif, icc
}

func resizeRGBABest(rgba []byte, srcW, srcH, dstW, dstH int, filter native.ResizeFilter) ([]byte, error) {
	out, err := native.ResizeRGBA(rgba, srcW, srcH, dstW, dstH, filter)
	if err == nil {
		return out, nil
	}
	if !errors.Is(err, native.ErrUnavailable) {
		return nil, err
	}
	// Pure-Go bilinear fallback for CGO_ENABLED=0 builds.
	return resizeRGBABilinearGo(rgba, srcW, srcH, dstW, dstH), nil
}

func resizeRGBABilinearGo(src []byte, sw, sh, dw, dh int) []byte {
	dst := make([]byte, dw*dh*4)
	sxScale := float64(sw) / float64(max(1, dw))
	syScale := float64(sh) / float64(max(1, dh))
	for y := 0; y < dh; y++ {
		sy := (float64(y)+0.5)*syScale - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y0 >= sh-1 {
			y0 = sh - 1
			y1 = sh - 1
		}
		fy := sy - float64(y0)
		for x := 0; x < dw; x++ {
			sx := (float64(x)+0.5)*sxScale - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := x0 + 1
			if x0 >= sw-1 {
				x0 = sw - 1
				x1 = sw - 1
			}
			fx := sx - float64(x0)
			i00 := (y0*sw + x0) * 4
			i10 := (y0*sw + x1) * 4
			i01 := (y1*sw + x0) * 4
			i11 := (y1*sw + x1) * 4
			di := (y*dw + x) * 4
			for c := 0; c < 4; c++ {
				top := float64(src[i00+c])*(1-fx) + float64(src[i10+c])*fx
				bot := float64(src[i01+c])*(1-fx) + float64(src[i11+c])*fx
				v := int(math.Round(top*(1-fy) + bot*fy))
				if v < 0 {
					v = 0
				} else if v > 255 {
					v = 255
				}
				dst[di+c] = uint8(v)
			}
		}
	}
	return dst
}

func encodeOnce(rgba []byte, w, h int, opts ExportOptions, exif, icc []byte) ([]byte, bool, error) {
	if opts.Format == FormatPDF {
		img := rgbaToNRGBA(rgba, w, h)
		if opts.PDFUseJPEG {
			jpgOpts := opts
			jpgOpts.Format = FormatJPG
			jpgOpts.Lossless = false
			jpgBytes, usedNat, err := encodeOnce(rgba, w, h, jpgOpts, nil, icc)
			if err != nil {
				return nil, false, err
			}
			pdfBytes, err := encodeSingleImagePDFOpts(img, true, opts.Quality, opts.PDFDPI, jpgBytes)
			return pdfBytes, usedNat, err
		}
		pdfBytes, err := encodeSingleImagePDFOpts(img, false, 100, opts.PDFDPI, nil)
		return pdfBytes, false, err
	}

	params := native.ExportParams{
		Format:        string(opts.Format),
		Lossless:      opts.Lossless,
		Quality:       uint8(opts.Quality),
		Effort:        uint8(opts.Effort),
		OptimizeAlpha: opts.OptimizeAlpha,
		PNGQuantize:   opts.PNGQuantize,
		PNGColors:     uint16(opts.PNGColors),
		PNGDither:     opts.PNGDither,
		NearLossless:  opts.NearLossless,
		Chroma444:     opts.Chroma444,
		Progressive:   opts.Progressive,
		MatteRGB:      opts.MatteRGB,
		MetadataMode:  string(opts.MetadataMode),
		ConvertSRGB:   opts.ConvertSRGB,
		MaxThreads:    opts.MaxThreads,
	}

	data, err := native.EncodeImageRGBA(rgba, w, h, params, exif, icc)
	if err == nil {
		return data, true, nil
	}
	if !errors.Is(err, native.ErrUnavailable) {
		return nil, false, err
	}

	// Pure-Go fallback when CGO_ENABLED=0.
	img := rgbaToNRGBA(rgba, w, h)
	goData, goErr := Encode(img, opts.Format, EncodeOptions{
		Quality:    opts.Quality,
		WriteEXIF:  opts.MetadataMode == MetadataKeep && opts.WriteEXIF,
		AppVersion: opts.AppVersion,
		Now:        opts.Now,
	})
	if goErr != nil {
		return nil, false, goErr
	}
	if len(exif) > 0 && opts.MetadataMode == MetadataKeep {
		if opts.Format == FormatPNG && !bytes.Contains(goData, []byte("eXIf")) {
			goData = injectPNGEXIF(goData, exif)
		} else if opts.Format == FormatJPG && !bytes.Contains(goData, []byte("Exif\x00\x00")) {
			goData = injectJPEGEXIF(goData, exif)
		}
	}
	return goData, false, nil
}

// solveTargetKB finds the highest visual quality whose encoded payload fits within opts.TargetKB * 1024 bytes.
func solveTargetKB(rgba []byte, w, h int, opts ExportOptions, exif, icc []byte) (ExportResult, error) {
	targetBytes := opts.TargetKB * 1024
	if targetBytes < 1024 {
		targetBytes = 1024
	}

	tryAtDims := func(pix []byte, cw, ch int) (ExportResult, bool, error) {
		// 1) Try user's current settings first (fast exit if already small enough).
		first, usedNat, err := encodeOnce(pix, cw, ch, opts, exif, icc)
		if err != nil {
			return ExportResult{}, false, err
		}
		if len(first) <= targetBytes {
			return ExportResult{
				Data:         first,
				Format:       opts.Format,
				Width:        cw,
				Height:       ch,
				FinalQuality: opts.Quality,
				UsedNative:   usedNat,
			}, true, nil
		}

		bestData := first
		bestQ := opts.Quality
		bestNat := usedNat

		switch opts.Format {
		case FormatJPG, FormatWebP, FormatPDF:
			workOpts := opts
			workOpts.Lossless = false
			if workOpts.Format == FormatPDF {
				workOpts.PDFUseJPEG = true
			}
			// Probe at fast Effort=1 during binary search (2.5x-4x faster on WebP), then polish winner at full Effort.
			probeOpts := workOpts
			if probeOpts.Effort > 1 {
				probeOpts.Effort = 1
			}
			// Binary search quality in [15..98] for highest quality <= targetBytes.
			lo, hi := 15, 98
			if probeOpts.Quality < hi && !opts.Lossless {
				hi = probeOpts.Quality
			}
			var fitData []byte
			fitQ := lo
			fitNat := usedNat
			for step := 0; step < 7 && lo <= hi; step++ {
				mid := (lo + hi) / 2
				probeOpts.Quality = mid
				cand, nat, cerr := encodeOnce(pix, cw, ch, probeOpts, exif, icc)
				if cerr != nil {
					return ExportResult{}, false, cerr
				}
				if len(cand) < len(bestData) {
					bestData = cand
					bestQ = mid
					bestNat = nat
				}
				if len(cand) <= targetBytes {
					fitData = cand
					fitQ = mid
					fitNat = nat
					lo = mid + 1
				} else {
					hi = mid - 1
				}
			}
			if fitData != nil {
				// Re-encode the winning quality once at the user's full Effort if higher than probe effort.
				if workOpts.Effort > probeOpts.Effort {
					workOpts.Quality = fitQ
					if polished, pnat, perr := encodeOnce(pix, cw, ch, workOpts, exif, icc); perr == nil && len(polished) <= targetBytes {
						fitData = polished
						fitNat = pnat
					}
				}
				return ExportResult{
					Data:         fitData,
					Format:       opts.Format,
					Width:        cw,
					Height:       ch,
					FinalQuality: fitQ,
					UsedNative:   fitNat,
				}, true, nil
			}

		case FormatPNG:
			// Step down PNG-8 palette sizes: 256 -> 128 -> 64 -> 32 -> 16 (probe at Effort=1, polish winner)
			workOpts := opts
			workOpts.Lossless = false
			workOpts.PNGQuantize = true
			workOpts.OptimizeAlpha = true
			probeOpts := workOpts
			if probeOpts.Effort > 1 {
				probeOpts.Effort = 1
			}
			for _, colors := range []int{256, 128, 64, 32, 16} {
				probeOpts.PNGColors = colors
				cand, nat, cerr := encodeOnce(pix, cw, ch, probeOpts, exif, icc)
				if cerr != nil {
					return ExportResult{}, false, cerr
				}
				if len(cand) < len(bestData) {
					bestData = cand
					bestQ = colors
					bestNat = nat
				}
				if len(cand) <= targetBytes {
					if workOpts.Effort > probeOpts.Effort {
						workOpts.PNGColors = colors
						if polished, pnat, perr := encodeOnce(pix, cw, ch, workOpts, exif, icc); perr == nil && len(polished) <= targetBytes {
							cand = polished
							nat = pnat
						}
					}
					return ExportResult{
						Data:         cand,
						Format:       opts.Format,
						Width:        cw,
						Height:       ch,
						FinalQuality: colors,
						UsedNative:   nat,
					}, true, nil
				}
			}
		}

		return ExportResult{
			Data:          bestData,
			Format:        opts.Format,
			Width:         cw,
			Height:        ch,
			FinalQuality:  bestQ,
			FloorExceeded: true,
			UsedNative:    bestNat,
		}, false, nil
	}

	res, met, err := tryAtDims(rgba, w, h)
	if err != nil || met || !opts.AllowAutoScale {
		return res, err
	}

	// Progressive auto-scale fallback (up to 3 steps) if user enabled AllowAutoScale.
	curPix := rgba
	curW, curH := w, h
	for scaleStep := 0; scaleStep < 3 && !met; scaleStep++ {
		if curW <= 64 || curH <= 64 {
			break
		}
		ratio := math.Sqrt(float64(targetBytes)/float64(max(1, len(res.Data)))) * 0.90
		if ratio > 0.85 {
			ratio = 0.85
		}
		if ratio < 0.30 {
			ratio = 0.30
		}
		nw := max(32, int(math.Round(float64(curW)*ratio)))
		nh := max(32, int(math.Round(float64(curH)*ratio)))
		if nw == curW && nh == curH {
			break
		}
		scaled, rerr := resizeRGBABest(rgba, w, h, nw, nh, opts.ResizeFilter)
		if rerr != nil {
			return res, nil
		}
		curPix, curW, curH = scaled, nw, nh
		candRes, candMet, cerr := tryAtDims(curPix, curW, curH)
		if cerr != nil {
			return res, nil
		}
		res = candRes
		met = candMet
	}
	return res, nil
}

// FormatBytes formats a byte count compactly (e.g. "318 KB", "1.42 MB").
func FormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		if n < 10*1024 {
			return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
		}
		return fmt.Sprintf("%.0f KB", float64(n)/1024.0)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/(1024.0*1024.0))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1024.0*1024.0*1024.0))
	}
}

// FormatDelta computes the compression delta summary between original and output sizes.
func FormatDelta(origBytes, outBytes int64) (pct float64, label string, bloated bool) {
	if origBytes <= 0 || outBytes <= 0 {
		return 0, FormatBytes(outBytes), false
	}
	diff := float64(outBytes-origBytes) / float64(origBytes) * 100.0
	bloated = outBytes > origBytes
	sign := ""
	if diff > 0 {
		sign = "+"
	}
	deltaStr := strings.TrimSpace(fmt.Sprintf("%s%.1f%%", sign, diff))
	return diff, fmt.Sprintf("%s → %s  %s", FormatBytes(origBytes), FormatBytes(outBytes), deltaStr), bloated
}

// WriteBytes persists pre-encoded image bytes to targetPath using atomic write + conflict policy.
func WriteBytes(targetPath string, data []byte, conflict ConflictPolicy, backupToRecycleBin bool) (string, error) {
	if len(data) == 0 {
		return "", errors.New("empty output bytes")
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return "", err
	}
	if conflict == ConflictOverwrite {
		if err := WriteFileAtomic(targetPath, data, backupToRecycleBin); err != nil {
			return "", err
		}
		return targetPath, nil
	}
	ext := filepath.Ext(targetPath)
	stem := strings.TrimSuffix(targetPath, ext)
	for i := 0; i < 100000; i++ {
		cand := targetPath
		if i > 0 {
			cand = fmt.Sprintf("%s_%d%s", stem, i, ext)
		}
		f, openErr := os.OpenFile(cand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if openErr != nil {
			if errors.Is(openErr, os.ErrExist) {
				continue
			}
			return "", openErr
		}
		_, wErr := f.Write(data)
		sErr := f.Sync()
		cErr := f.Close()
		if wErr != nil {
			_ = os.Remove(cand)
			return "", wErr
		}
		if sErr != nil {
			return "", sErr
		}
		if cErr != nil {
			return "", cErr
		}
		return cand, nil
	}
	return "", fmt.Errorf("exhausted conflict suffix candidates for %s", targetPath)
}
