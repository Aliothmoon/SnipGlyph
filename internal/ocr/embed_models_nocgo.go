//go:build !windows || !cgo

package ocr

var (
	embeddedDetONNX []byte
	embeddedRecONNX []byte
	embeddedDict    []byte
)
