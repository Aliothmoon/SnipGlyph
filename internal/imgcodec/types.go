package imgcodec

import (
	"image"
	"path/filepath"
	"strings"

	"SnipGlyph/internal/native"
	"SnipGlyph/internal/simd"
)

// MediaKind explicitly separates static images, true animations, multi-page documents, and scalable vectors.
type MediaKind uint8

const (
	MediaStatic MediaKind = iota
	MediaAnimated
	MediaMultiPage
	MediaVector
)

func (k MediaKind) String() string {
	switch k {
	case MediaAnimated:
		return "animated"
	case MediaMultiPage:
		return "multipage"
	case MediaVector:
		return "vector"
	default:
		return "static"
	}
}

// ExifInfo aliases native.ExifInfo so metadata crosses the FFI boundary cleanly without duplication.
type ExifInfo = native.ExifInfo

// Meta holds format, geometry, orientation, color profile, EXIF, and AI prompt metadata.
type Meta struct {
	Width        int
	Height       int
	Kind         MediaKind
	FrameCount   int
	Orientation  uint8 // EXIF 1..8 (applied zero-copy on GPU during viewing)
	BitsPerPixel uint8
	HasAlpha     bool
	IsHDR        bool
	Format       string
	FileSize     int64
	ICCProfile   []byte
	EXIF         ExifInfo
	GenPrompt    string
	IsPreview    bool // true when Stage-1 RAW embedded JPEG preview is shown
}

// DisplaySize returns the upright display dimensions after applying EXIF orientation (1..8).
func (m Meta) DisplaySize() (int, int) {
	if m.Orientation >= 5 && m.Orientation <= 8 {
		return m.Height, m.Width
	}
	return m.Width, m.Height
}

// DecodedImage holds premultiplied BGRA8888 pixels directly compatible with Direct2D ID2D1Bitmap1.
type DecodedImage struct {
	Width      int
	Height     int
	Stride     int
	PremulBGRA []byte
	Meta       Meta
}

// HasPixels reports whether d carries a whole pixel buffer. An animation's placeholder,
// whose frames come from an AnimStream, has a size but no pixels and no stride.
func (d *DecodedImage) HasPixels() bool {
	return d != nil && d.Width > 0 && d.Height > 0 && d.Stride >= d.Width*4 &&
		len(d.PremulBGRA) >= (d.Height-1)*d.Stride+d.Width*4
}

// FromNRGBA converts a straight-alpha *image.NRGBA into a premultiplied BGRA8888 DecodedImage via AVX2 SIMD.
func FromNRGBA(src *image.NRGBA) *DecodedImage {
	if src == nil || src.Bounds().Empty() {
		return nil
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	bgra := make([]byte, w*h*4)
	if src.Stride == w*4 {
		simd.PremultiplyNRGBAToBGRA(bgra, src.Pix[:w*h*4])
	} else {
		for y := 0; y < h; y++ {
			simd.PremultiplyNRGBAToBGRA(bgra[y*w*4:(y+1)*w*4], src.Pix[y*src.Stride:y*src.Stride+w*4])
		}
	}
	return &DecodedImage{
		Width:      w,
		Height:     h,
		Stride:     w * 4,
		PremulBGRA: bgra,
		Meta: Meta{
			Width:        w,
			Height:       h,
			Kind:         MediaStatic,
			FrameCount:   1,
			Orientation:  1,
			BitsPerPixel: 32,
			HasAlpha:     !simd.AllOpaque(src.Pix[:min(len(src.Pix), h*src.Stride)]),
		},
	}
}

// ToNRGBA unpremultiplies and swizzles PremulBGRA into a straight-alpha *image.NRGBA for export/annotate/clipboard.
func (d *DecodedImage) ToNRGBA() *image.NRGBA {
	if d == nil || d.Width <= 0 || d.Height <= 0 || len(d.PremulBGRA) < d.Width*4 {
		return nil
	}
	w, h := d.Width, d.Height
	stride := d.Stride
	if stride <= 0 {
		stride = w * 4
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sRow := d.PremulBGRA[y*stride : y*stride+w*4]
		dRow := out.Pix[y*out.Stride : y*out.Stride+w*4]
		for i := 0; i < w*4; i += 4 {
			a := sRow[i+3]
			switch a {
			case 255:
				dRow[i] = sRow[i+2]
				dRow[i+1] = sRow[i+1]
				dRow[i+2] = sRow[i]
				dRow[i+3] = 255
			case 0:
				dRow[i] = 0
				dRow[i+1] = 0
				dRow[i+2] = 0
				dRow[i+3] = 0
			default:
				a32 := uint32(a)
				r := (uint32(sRow[i+2])*255 + a32/2) / a32
				g := (uint32(sRow[i+1])*255 + a32/2) / a32
				b := (uint32(sRow[i])*255 + a32/2) / a32
				if r > 255 {
					r = 255
				}
				if g > 255 {
					g = 255
				}
				if b > 255 {
					b = 255
				}
				dRow[i] = uint8(r)
				dRow[i+1] = uint8(g)
				dRow[i+2] = uint8(b)
				dRow[i+3] = a
			}
		}
	}
	return out
}

// PixelAt returns the unpremultiplied RGBA pixel at raw image coordinates (x, y).
func (d *DecodedImage) PixelAt(x, y int) (r, g, b, a uint8, ok bool) {
	if d == nil || x < 0 || y < 0 || x >= d.Width || y >= d.Height {
		return 0, 0, 0, 0, false
	}
	stride := d.Stride
	if stride <= 0 {
		stride = d.Width * 4
	}
	i := y*stride + x*4
	if i+4 > len(d.PremulBGRA) {
		return 0, 0, 0, 0, false
	}
	pb, pg, pr, pa := d.PremulBGRA[i], d.PremulBGRA[i+1], d.PremulBGRA[i+2], d.PremulBGRA[i+3]
	switch pa {
	case 255:
		return pr, pg, pb, 255, true
	case 0:
		return 0, 0, 0, 0, true
	default:
		a32 := uint32(pa)
		rr := min(uint32(255), (uint32(pr)*255+a32/2)/a32)
		gg := min(uint32(255), (uint32(pg)*255+a32/2)/a32)
		bb := min(uint32(255), (uint32(pb)*255+a32/2)/a32)
		return uint8(rr), uint8(gg), uint8(bb), pa, true
	}
}

// BakeTransformNRGBA applies EXIF orientation (1..8) followed by user rotation (90 CW turns) and flips
// on CPU (using AVX2 simd.Transpose32 for 90/270 rotations) when exporting or handing off pixels.
func BakeTransformNRGBA(src *image.NRGBA, exifOrient uint8, rot90 int, flipH, flipV bool) *image.NRGBA {
	if src == nil || src.Bounds().Empty() {
		return src
	}
	out := src
	switch exifOrient {
	case 2:
		out = flipNRGBAH(out)
	case 3:
		out = rotateNRGBA180(out)
	case 4:
		out = flipNRGBAV(out)
	case 5:
		out = transposeNRGBA(out)
	case 6:
		out = rotateNRGBA90CW(out)
	case 7:
		out = flipNRGBAV(rotateNRGBA90CW(out))
	case 8:
		out = rotateNRGBA90CCW(out)
	}
	switch ((rot90 % 4) + 4) % 4 {
	case 1:
		out = rotateNRGBA90CW(out)
	case 2:
		out = rotateNRGBA180(out)
	case 3:
		out = rotateNRGBA90CCW(out)
	}
	if flipH {
		out = flipNRGBAH(out)
	}
	if flipV {
		out = flipNRGBAV(out)
	}
	return out
}

func transposeNRGBA(src *image.NRGBA) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, h, w))
	simd.Transpose32(dst.Pix, dst.Stride, src.Pix, src.Stride, w, h)
	return dst
}

func rotateNRGBA90CW(src *image.NRGBA) *image.NRGBA {
	return flipNRGBAH(transposeNRGBA(src))
}

func rotateNRGBA90CCW(src *image.NRGBA) *image.NRGBA {
	return flipNRGBAV(transposeNRGBA(src))
}

func rotateNRGBA180(src *image.NRGBA) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sRow := src.Pix[y*src.Stride : y*src.Stride+w*4]
		dRow := dst.Pix[(h-1-y)*dst.Stride : (h-1-y)*dst.Stride+w*4]
		for x := 0; x < w; x++ {
			si := x * 4
			di := (w - 1 - x) * 4
			copy(dRow[di:di+4], sRow[si:si+4])
		}
	}
	return dst
}

func flipNRGBAH(src *image.NRGBA) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sRow := src.Pix[y*src.Stride : y*src.Stride+w*4]
		dRow := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
		for x := 0; x < w; x++ {
			si := x * 4
			di := (w - 1 - x) * 4
			copy(dRow[di:di+4], sRow[si:si+4])
		}
	}
	return dst
}

func flipNRGBAV(src *image.NRGBA) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		copy(dst.Pix[(h-1-y)*dst.Stride:(h-1-y)*dst.Stride+w*4], src.Pix[y*src.Stride:y*src.Stride+w*4])
	}
	return dst
}

var supportedExts = []string{
	".png", ".apng", ".jpg", ".jpeg", ".jfif",
	".webp", ".gif", ".bmp", ".dib",
	".tif", ".tiff", ".ico", ".cur",
	".svg", ".svgz",
	".avif", ".heic", ".heif", ".hif", ".jxl",
	".psd", ".qoi", ".dds", ".tga", ".hdr",
	".pbm", ".pgm", ".ppm", ".pam",
	".jxr", ".wdp", ".hdp",
	".cr2", ".cr3", ".nef", ".arw", ".dng", ".raf", ".orf", ".rw2", ".pef", ".srw",
}

var supportedExtSet = func() map[string]bool {
	m := make(map[string]bool, len(supportedExts))
	for _, e := range supportedExts {
		m[e] = true
	}
	return m
}()

var rawExtSet = map[string]bool{
	".cr2": true, ".cr3": true, ".nef": true, ".arw": true,
	".dng": true, ".raf": true, ".orf": true, ".rw2": true,
	".pef": true, ".srw": true,
}

// SupportedExtensions returns a copy of all image file extensions supported by the unified codec layer.
func SupportedExtensions() []string {
	out := make([]string, len(supportedExts))
	copy(out, supportedExts)
	return out
}

// CommonAssociationExtensions returns the curated default set of image extensions registered with Windows Default Apps.
func CommonAssociationExtensions() []string {
	return []string{
		".png", ".jpg", ".jpeg", ".jfif", ".webp", ".gif", ".bmp",
		".tif", ".tiff", ".ico", ".svg", ".svgz",
		".avif", ".heic", ".heif", ".jxl", ".psd", ".qoi", ".dds", ".tga",
		".cr2", ".cr3", ".nef", ".arw", ".dng",
	}
}

// IsSupportedPath reports whether path has a supported image file extension.
func IsSupportedPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	return supportedExtSet[ext]
}

// IsRAWPath reports whether path has a Camera RAW extension.
func IsRAWPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	return rawExtSet[ext]
}
