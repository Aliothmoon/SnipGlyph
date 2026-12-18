//go:build windows

package imgcodec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"SnipGlyph/internal/native"
	"SnipGlyph/internal/winclip"
)

// MaxReadFileBytes guards against accidentally slurping multi-gigabyte non-image files.
const MaxReadFileBytes = 512 << 20 // 512 MB

// DecodeOptions controls decoding behavior.
type DecodeOptions struct {
	MaxDim      int  // if > 0, downscale longest edge to <= MaxDim during decode
	FrameIndex  int  // target page/frame for multi-page TIFF/ICO/GIF/WebP/JXL
	FastPreview bool // for RAW files, return Stage-1 embedded JPEG preview (<3ms) if available
}

// SniffFormat identifies the container format by inspecting magic bytes (never blindly trusting extension).
func SniffFormat(data []byte) string {
	if len(data) < 4 {
		return ""
	}
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}) {
		if pngHasAcTL(data) {
			return "APNG"
		}
		return "PNG"
	}
	if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "JPEG"
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "WebP"
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))) {
		return "GIF"
	}
	if (data[0] == 0xFF && data[1] == 0x0A) || (len(data) >= 12 && bytes.Equal(data[:12], []byte{0, 0, 0, 0x0C, 'J', 'X', 'L', ' ', '\r', '\n', 0x87, '\n'})) {
		return "JXL"
	}
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		brand := string(data[8:12])
		switch brand {
		case "avif", "avis":
			return "AVIF"
		case "heic", "heix", "hevc", "hevx", "mif1", "msf1":
			// Distinguish AVIF with mif1 major brand by scanning compatible brands.
			end := min(len(data), 128)
			if bytes.Contains(data[12:end], []byte("avif")) || bytes.Contains(data[12:end], []byte("avis")) {
				return "AVIF"
			}
			return "HEIC"
		case "crx ":
			return "RAW"
		}
	}
	if bytes.Equal(data[:4], []byte("8BPS")) {
		return "PSD"
	}
	if bytes.Equal(data[:4], []byte("qoif")) {
		return "QOI"
	}
	if bytes.Equal(data[:4], []byte("DDS ")) {
		return "DDS"
	}
	if data[0] == 'B' && data[1] == 'M' {
		return "BMP"
	}
	if bytes.Equal(data[:4], []byte{'I', 'I', '*', 0}) || bytes.Equal(data[:4], []byte{'M', 'M', 0, '*'}) {
		return "TIFF"
	}
	if data[0] == 0 && data[1] == 0 && (data[2] == 1 || data[2] == 2) && data[3] == 0 {
		return "ICO"
	}
	if len(data) >= 10 && (bytes.Equal(data[:10], []byte("#?RADIANCE")) || bytes.Equal(data[:6], []byte("#?RGBE"))) {
		return "HDR"
	}
	if data[0] == 0x1F && data[1] == 0x8B {
		return "SVGZ"
	}
	head := bytes.TrimSpace(bytes.TrimPrefix(data[:min(len(data), 512)], []byte{0xEF, 0xBB, 0xBF}))
	if bytes.HasPrefix(head, []byte("<svg")) || ((bytes.HasPrefix(head, []byte("<?xml")) || bytes.HasPrefix(head, []byte("<!DOCTYPE svg"))) && bytes.Contains(head, []byte("<svg"))) {
		return "SVG"
	}
	return ""
}

func pngHasAcTL(data []byte) bool {
	pos := 8
	for pos+12 <= len(data) {
		n := int(uint32(data[pos])<<24 | uint32(data[pos+1])<<16 | uint32(data[pos+2])<<8 | uint32(data[pos+3]))
		ct := data[pos+4 : pos+8]
		if bytes.Equal(ct, []byte("acTL")) {
			return true
		}
		if bytes.Equal(ct, []byte("IDAT")) || bytes.Equal(ct, []byte("IEND")) {
			return false
		}
		next := pos + 12 + n
		if next <= pos || next > len(data) {
			break
		}
		pos = next
	}
	return false
}

func readFileBounded(path string) ([]byte, int64, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	if st.IsDir() {
		return nil, 0, fmt.Errorf("path is a directory: %s", path)
	}
	if st.Size() <= 0 {
		return nil, 0, errors.New("empty image file")
	}
	if st.Size() > MaxReadFileBytes {
		return nil, st.Size(), fmt.Errorf("file too large (%d MB > %d MB limit)", st.Size()>>20, MaxReadFileBytes>>20)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, st.Size(), err
	}
	return data, st.Size(), nil
}

func convertNativeMeta(m native.ImageMeta, icc []byte) Meta {
	kind := MediaStatic
	switch m.Kind {
	case "animated":
		kind = MediaAnimated
	case "multipage":
		kind = MediaMultiPage
	case "vector":
		kind = MediaVector
	}
	orient := m.Orientation
	if orient < 1 || orient > 8 {
		orient = 1
	}
	fc := m.FrameCount
	if fc < 1 {
		fc = 1
	}
	return Meta{
		Width:        m.Width,
		Height:       m.Height,
		Kind:         kind,
		FrameCount:   fc,
		Orientation:  orient,
		BitsPerPixel: m.BitsPerPixel,
		HasAlpha:     m.HasAlpha,
		IsHDR:        m.IsHDR,
		Format:       m.Format,
		ICCProfile:   icc,
		EXIF:         m.EXIF,
		GenPrompt:    m.GenPrompt,
	}
}

// ProbeBytes inspects image dimensions, media kind, EXIF, AI prompt, and ICC profile without full decode where possible.
func ProbeBytes(ctx context.Context, data []byte, hintExt string) (Meta, error) {
	if len(data) == 0 {
		return Meta{}, errors.New("empty image bytes")
	}
	if native.Available() {
		if nm, icc, err := native.ProbeImage(data); err == nil && nm.Width > 0 && nm.Height > 0 {
			return convertNativeMeta(nm, icc), nil
		}
	}
	// Fallback: Go image.DecodeConfig for basic formats
	if cfg, fmtName, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
		meta := Meta{
			Width:        cfg.Width,
			Height:       cfg.Height,
			Kind:         MediaStatic,
			FrameCount:   1,
			Orientation:  1,
			BitsPerPixel: 32,
			Format:       strings.ToUpper(fmtName),
		}
		if fmtName == "gif" && winclip.IsGIFBytes(data) {
			meta.Format = "GIF"
		}
		return meta, nil
	}
	// Final fallback: WIC thumbnail/frame probe
	if img, err := DecodeWICBytes(ctx, data, 16, 0); err == nil && img != nil {
		return img.Meta, nil
	}
	return Meta{Format: strings.TrimPrefix(strings.ToUpper(hintExt), "."), Orientation: 1, FrameCount: 1}, errors.New("unable to probe image")
}

// ProbeFile probes an image file on disk without keeping the file handle open.
func ProbeFile(ctx context.Context, path string) (Meta, error) {
	data, sz, err := readFileBounded(path)
	if err != nil {
		return Meta{}, err
	}
	m, err := ProbeBytes(ctx, data, filepath.Ext(path))
	m.FileSize = sz
	return m, err
}

// DecodeFile reads and decodes an image file into premultiplied BGRA8888 (releasing the OS file handle immediately).
func DecodeFile(ctx context.Context, path string, opts DecodeOptions) (*DecodedImage, error) {
	data, sz, err := readFileBounded(path)
	if err != nil {
		return nil, err
	}
	img, err := DecodeBytes(ctx, data, filepath.Ext(path), opts)
	if img != nil {
		img.Meta.FileSize = sz
	}
	return img, err
}

// DecodeBytes decodes encoded image bytes using the tiered strategy:
// RAW fast preview -> Rust SIMD static engine -> Windows WIC COM -> Go stdlib fallback.
func DecodeBytes(ctx context.Context, data []byte, hintExt string, opts DecodeOptions) (*DecodedImage, error) {
	if len(data) == 0 {
		return nil, errors.New("empty image bytes")
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	fmtTag := SniffFormat(data)
	isRAW := fmtTag == "RAW" || IsRAWPath("f"+hintExt)

	// 1. Camera RAW two-stage pipeline: instant Stage-1 embedded JPEG preview (<3ms)
	if isRAW && opts.FastPreview {
		if previewJPEG, ok := ExtractEmbeddedJPEGPreview(data); ok {
			if prev, err := decodeRasterCore(ctx, previewJPEG, ".jpg", opts); err == nil && prev != nil {
				prev.Meta.Format = "RAW(" + strings.TrimPrefix(strings.ToUpper(hintExt), ".") + ")"
				prev.Meta.IsPreview = true
				// Pull full camera EXIF from original RAW header when available via Rust probe
				if native.Available() {
					if nm, icc, perr := native.ProbeImage(data); perr == nil {
						if nm.Orientation >= 1 && nm.Orientation <= 8 {
							prev.Meta.Orientation = nm.Orientation
						}
						if nm.EXIF.CameraModel != "" || nm.EXIF.DateTaken != "" {
							prev.Meta.EXIF = nm.EXIF
						}
						if len(icc) > 0 && len(prev.Meta.ICCProfile) == 0 {
							prev.Meta.ICCProfile = icc
						}
					}
				}
				return prev, nil
			}
		}
	}

	// 2. HEIC/HEIF/HIF & full Camera RAW -> OS Native WIC (0 KB + Store HEVC/Raw Extensions)
	if fmtTag == "HEIC" || isRAW {
		if wimg, err := DecodeWICBytes(ctx, data, opts.MaxDim, opts.FrameIndex); err == nil && wimg != nil {
			if isRAW {
				wimg.Meta.Format = "RAW(" + strings.TrimPrefix(strings.ToUpper(hintExt), ".") + ")"
			} else if fmtTag == "HEIC" {
				wimg.Meta.Format = "HEIC"
			}
			// Enrich EXIF via Rust kamadak-exif if available
			if native.Available() {
				if nm, icc, perr := native.ProbeImage(data); perr == nil {
					if nm.EXIF.CameraModel != "" || nm.EXIF.DateTaken != "" {
						wimg.Meta.EXIF = nm.EXIF
					}
					if len(icc) > 0 && len(wimg.Meta.ICCProfile) == 0 {
						wimg.Meta.ICCProfile = icc
					}
				}
			}
			return wimg, nil
		} else if isRAW {
			// Fallback to Stage-1 embedded preview if Microsoft Raw Image Extension isn't installed
			if previewJPEG, ok := ExtractEmbeddedJPEGPreview(data); ok {
				if prev, perr := decodeRasterCore(ctx, previewJPEG, ".jpg", opts); perr == nil && prev != nil {
					prev.Meta.Format = "RAW(" + strings.TrimPrefix(strings.ToUpper(hintExt), ".") + ")"
					prev.Meta.IsPreview = true
					return prev, nil
				}
			}
			return nil, fmt.Errorf("RAW decode requires Microsoft Raw Image Extension or embedded preview: %w", err)
		}
	}

	// 3. AVIF -> Try OS WIC first (GPU HW AV1 if installed), automatically fall back to pure-Rust rav1d!
	if fmtTag == "AVIF" {
		if wimg, err := DecodeWICBytes(ctx, data, opts.MaxDim, opts.FrameIndex); err == nil && wimg != nil {
			wimg.Meta.Format = "AVIF"
			if native.Available() {
				if nm, icc, perr := native.ProbeImage(data); perr == nil {
					if nm.EXIF.CameraModel != "" {
						wimg.Meta.EXIF = nm.EXIF
					}
					if len(icc) > 0 && len(wimg.Meta.ICCProfile) == 0 {
						wimg.Meta.ICCProfile = icc
					}
				}
			}
			return wimg, nil
		}
	}

	return decodeRasterCore(ctx, data, hintExt, opts)
}

func decodeRasterCore(ctx context.Context, data []byte, hintExt string, opts DecodeOptions) (*DecodedImage, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	fmtTag := SniffFormat(data)

	// Tier 1: Rust static engine (zune-jpeg, zune-png, png/APNG, image-webp, gif, jxl-oxide, rav1d AVIF, resvg SVG/SVGZ, psd, qoi, ico, tiff, dds, hdr, tga, pnm)
	if native.Available() {
		var maxDim, frameIdx uint32
		if opts.MaxDim > 0 {
			maxDim = uint32(opts.MaxDim)
		}
		if opts.FrameIndex > 0 {
			frameIdx = uint32(opts.FrameIndex)
		}
		bgra, nm, icc, err := native.DecodeImageBGRA(data, maxDim, frameIdx)
		if err == nil && bgra.Width > 0 && bgra.Height > 0 && len(bgra.Pix) >= bgra.Width*bgra.Height*4 {
			meta := convertNativeMeta(nm, icc)
			if meta.Format == "" || meta.Format == "Unknown" {
				meta.Format = fmtTag
			}
			return &DecodedImage{
				Width:      bgra.Width,
				Height:     bgra.Height,
				Stride:     bgra.Width * 4,
				PremulBGRA: bgra.Pix,
				Meta:       meta,
			}, nil
		}
	}

	// Tier 2: Windows Imaging Component COM (BMP, JXR/WDP, HEIF, AVIF, TIFF, fallback JPEG/PNG/GIF/WebP)
	if wimg, err := DecodeWICBytes(ctx, data, opts.MaxDim, opts.FrameIndex); err == nil && wimg != nil {
		if wimg.Meta.Format == "" || wimg.Meta.Format == "WIC" {
			if fmtTag != "" {
				wimg.Meta.Format = fmtTag
			} else {
				wimg.Meta.Format = strings.TrimPrefix(strings.ToUpper(hintExt), ".")
			}
		}
		return wimg, nil
	}

	// Tier 3: Pure-Go stdlib fallback (works even in CGO_ENABLED=0 unit tests)
	im, err := decodeGoStdlib(data)
	if err != nil {
		return nil, err
	}
	out := FromNRGBA(im)
	if out == nil {
		return nil, errors.New("empty decoded image")
	}
	out.Meta.Format = fmtTag
	if out.Meta.Format == "" {
		out.Meta.Format = strings.TrimPrefix(strings.ToUpper(hintExt), ".")
	}
	if opts.MaxDim > 0 && (out.Width > opts.MaxDim || out.Height > opts.MaxDim) {
		out = downscaleBGRA(out, opts.MaxDim)
	}
	return out, nil
}

func decodeGoStdlib(data []byte) (*image.NRGBA, error) {
	im, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		im, _, err = image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
	}
	if n, ok := im.(*image.NRGBA); ok && n.Rect.Min.X == 0 && n.Rect.Min.Y == 0 {
		return n, nil
	}
	b := im.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), im, b.Min, draw.Src)
	return out, nil
}

// DecodeFileNRGBA decodes a disk file into an upright *image.NRGBA (EXIF orientation applied).
func DecodeFileNRGBA(ctx context.Context, path string) (*image.NRGBA, Meta, error) {
	d, err := DecodeFile(ctx, path, DecodeOptions{})
	if err != nil || d == nil {
		return nil, Meta{}, err
	}
	n := d.ToNRGBA()
	if d.Meta.Orientation >= 2 && d.Meta.Orientation <= 8 {
		n = BakeTransformNRGBA(n, d.Meta.Orientation, 0, false, false)
	}
	return n, d.Meta, nil
}

// DecodeBytesNRGBA decodes encoded image bytes into an upright *image.NRGBA.
func DecodeBytesNRGBA(ctx context.Context, data []byte, hintExt string) (*image.NRGBA, Meta, error) {
	d, err := DecodeBytes(ctx, data, hintExt, DecodeOptions{})
	if err != nil || d == nil {
		return nil, Meta{}, err
	}
	n := d.ToNRGBA()
	if d.Meta.Orientation >= 2 && d.Meta.Orientation <= 8 {
		n = BakeTransformNRGBA(n, d.Meta.Orientation, 0, false, false)
	}
	return n, d.Meta, nil
}

// DecodeThumbFile decodes a capped thumbnail (longest edge <= maxDim) safely without exploding RAM on huge PSD/RAW files.
func DecodeThumbFile(ctx context.Context, path string, maxDim int) (*DecodedImage, error) {
	if maxDim <= 0 {
		maxDim = 160
	}
	data, sz, err := readFileBounded(path)
	if err != nil {
		return nil, err
	}
	ext := filepath.Ext(path)
	fmtTag := SniffFormat(data)
	isRAW := fmtTag == "RAW" || IsRAWPath(path)

	// 1. RAW embedded JPEG thumbnail fast path
	if isRAW {
		if preview, ok := ExtractEmbeddedJPEGPreview(data); ok {
			if img, err := decodeRasterCore(ctx, preview, ".jpg", DecodeOptions{MaxDim: maxDim}); err == nil && img != nil {
				img.Meta.FileSize = sz
				return img, nil
			}
		}
	}
	// 2. WIC embedded thumbnail fast path (instant on JPEG/HEIC/RAW/TIFF with embedded thumbs)
	if fmtTag == "JPEG" || fmtTag == "HEIC" || fmtTag == "TIFF" || isRAW {
		if img, err := DecodeWICThumbBytes(ctx, data, maxDim); err == nil && img != nil {
			img.Meta.FileSize = sz
			return img, nil
		}
	}
	// 3. JPEG and PNG: WIC's scaled decode is several times quicker than the
	// Rust decoders at thumbnail size (a 12 MP JPEG: ~35 ms against ~120 ms).
	if fmtTag == "JPEG" || fmtTag == "PNG" {
		if img, err := DecodeWICBytes(ctx, data, maxDim, 0); err == nil && img != nil {
			img.Meta.Format = fmtTag
			img.Meta.FileSize = sz
			return img, nil
		}
	}
	// 4. Standard capped decode (downscaled inside Rust/WIC before returning)
	img, err := DecodeBytes(ctx, data, ext, DecodeOptions{MaxDim: maxDim, FastPreview: true})
	if img != nil {
		img.Meta.FileSize = sz
	}
	return img, err
}

func downscaleBGRA(src *DecodedImage, maxDim int) *DecodedImage {
	if src == nil || maxDim <= 0 || (src.Width <= maxDim && src.Height <= maxDim) {
		return src
	}
	scale := float64(maxDim) / float64(max(src.Width, src.Height))
	dw := max(1, int(float64(src.Width)*scale+0.5))
	dh := max(1, int(float64(src.Height)*scale+0.5))
	dst := make([]byte, dw*dh*4)
	rx := float64(src.Width) / float64(dw)
	ry := float64(src.Height) / float64(dh)
	for y := 0; y < dh; y++ {
		sy := min(src.Height-1, int(float64(y)*ry))
		sRow := sy * src.Stride
		dRow := y * dw * 4
		for x := 0; x < dw; x++ {
			sx := min(src.Width-1, int(float64(x)*rx))
			copy(dst[dRow+x*4:dRow+x*4+4], src.PremulBGRA[sRow+sx*4:sRow+sx*4+4])
		}
	}
	return &DecodedImage{
		Width:      dw,
		Height:     dh,
		Stride:     dw * 4,
		PremulBGRA: dst,
		Meta:       src.Meta,
	}
}

// AnimFrame is one composited premultiplied BGRA8888 animation frame.
type AnimFrame struct {
	Width  int
	Height int
	BGRA   []byte
	Delay  time.Duration
	Index  int
}

// AnimStream streams composited frames for animated GIF, WebP, APNG, and JXL.
type AnimStream interface {
	Width() int
	Height() int
	FrameCount() int
	LoopCount() int
	Format() string
	NextFrame() (AnimFrame, error)
	Seek(frameIdx int) (AnimFrame, error)
	Close()
}

type nativeAnimStream struct {
	dec *native.AnimDecoder
}

func (n *nativeAnimStream) Width() int      { return n.dec.Info.Width }
func (n *nativeAnimStream) Height() int     { return n.dec.Info.Height }
func (n *nativeAnimStream) FrameCount() int { return n.dec.Info.FrameCount }
func (n *nativeAnimStream) LoopCount() int  { return n.dec.Info.LoopCount }
func (n *nativeAnimStream) Format() string  { return n.dec.Info.Format }
func (n *nativeAnimStream) NextFrame() (AnimFrame, error) {
	f, err := n.dec.NextFrame()
	if err != nil {
		return AnimFrame{}, err
	}
	return AnimFrame{
		Width:  f.Image.Width,
		Height: f.Image.Height,
		BGRA:   f.Image.Pix,
		Delay:  time.Duration(max(10, f.DelayMs)) * time.Millisecond,
		Index:  f.Index,
	}, nil
}
func (n *nativeAnimStream) Seek(idx int) (AnimFrame, error) {
	f, err := n.dec.Seek(idx)
	if err != nil {
		return AnimFrame{}, err
	}
	return AnimFrame{
		Width:  f.Image.Width,
		Height: f.Image.Height,
		BGRA:   f.Image.Pix,
		Delay:  time.Duration(max(10, f.DelayMs)) * time.Millisecond,
		Index:  f.Index,
	}, nil
}
func (n *nativeAnimStream) Close() { n.dec.Close() }

type goGIFAnimStream struct {
	frames []*DecodedImage
	delays []time.Duration
	w, h   int
	cur    int
}

func (g *goGIFAnimStream) Width() int      { return g.w }
func (g *goGIFAnimStream) Height() int     { return g.h }
func (g *goGIFAnimStream) FrameCount() int { return len(g.frames) }
func (g *goGIFAnimStream) LoopCount() int  { return 0 }
func (g *goGIFAnimStream) Format() string  { return "GIF" }
func (g *goGIFAnimStream) NextFrame() (AnimFrame, error) {
	if len(g.frames) == 0 {
		return AnimFrame{}, errors.New("empty gif animation")
	}
	idx := g.cur % len(g.frames)
	g.cur = (idx + 1) % len(g.frames)
	return AnimFrame{
		Width:  g.w,
		Height: g.h,
		BGRA:   g.frames[idx].PremulBGRA,
		Delay:  g.delays[idx],
		Index:  idx,
	}, nil
}
func (g *goGIFAnimStream) Seek(idx int) (AnimFrame, error) {
	if len(g.frames) == 0 {
		return AnimFrame{}, errors.New("empty gif animation")
	}
	idx = ((idx % len(g.frames)) + len(g.frames)) % len(g.frames)
	g.cur = (idx + 1) % len(g.frames)
	return AnimFrame{
		Width:  g.w,
		Height: g.h,
		BGRA:   g.frames[idx].PremulBGRA,
		Delay:  g.delays[idx],
		Index:  idx,
	}, nil
}
func (g *goGIFAnimStream) Close() {
	g.frames = nil
	g.delays = nil
}

// OpenAnimBytes opens a streaming animation decoder for GIF, animated WebP, APNG, or animated JXL.
func OpenAnimBytes(data []byte) (AnimStream, error) {
	if len(data) == 0 {
		return nil, errors.New("empty animation bytes")
	}
	if native.Available() {
		dec, err := native.OpenAnim(data)
		if err == nil && dec != nil {
			return &nativeAnimStream{dec: dec}, nil
		}
	}
	if winclip.IsGIFBytes(data) {
		frames, delays, _, _, err := winclip.DecodeGIFAnimation(data, 0)
		if err != nil || len(frames) == 0 {
			return nil, fmt.Errorf("decode gif animation: %w", err)
		}
		out := make([]*DecodedImage, len(frames))
		for i, f := range frames {
			out[i] = FromNRGBA(f)
		}
		return &goGIFAnimStream{
			frames: out,
			delays: delays,
			w:      frames[0].Bounds().Dx(),
			h:      frames[0].Bounds().Dy(),
		}, nil
	}
	return nil, errors.New("unsupported animation format")
}

// OpenSVGBytes opens a cached Rust usvg vector tree handle for razor-sharp zoom-settle re-rasterization.
func OpenSVGBytes(data []byte) (*native.SVGDocument, error) {
	if !native.Available() {
		return nil, native.ErrUnavailable
	}
	return native.OpenSVG(data)
}
