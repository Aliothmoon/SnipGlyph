//go:build windows

package ui

import (
	"context"
	"image"
	"image/draw"

	"SnipGlyph/internal/imgcodec"
)

// ImageViewerEntry represents one lazy-decoded item passed from Workspace pages
// (Clipboard History, Formula Preview, Stitch Workbench, BBox) into the unified GPU Image Viewer.
type ImageViewerEntry struct {
	Title   string
	Load    func() (*image.NRGBA, error)
	LoadRaw func() ([]byte, error)
}

// IsImageFilePath reports whether path has a supported image file extension (30+ formats via imgcodec).
func IsImageFilePath(path string) bool {
	return imgcodec.IsSupportedPath(path)
}

// DecodeImageBytes decodes image bytes into a contiguous *image.NRGBA via the unified imgcodec pipeline.
func DecodeImageBytes(data []byte) (*image.NRGBA, error) {
	im, _, err := imgcodec.DecodeBytesNRGBA(context.Background(), data, "")
	return im, err
}

// DecodeImageFile decodes an image file on disk into *image.NRGBA via the unified imgcodec pipeline.
func DecodeImageFile(path string) (*image.NRGBA, error) {
	im, _, err := imgcodec.DecodeFileNRGBA(context.Background(), path)
	return im, err
}

func imageToNRGBA(src image.Image) *image.NRGBA {
	if src == nil {
		return nil
	}
	if n, ok := src.(*image.NRGBA); ok && n.Rect.Min.X == 0 && n.Rect.Min.Y == 0 {
		return n
	}
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}
