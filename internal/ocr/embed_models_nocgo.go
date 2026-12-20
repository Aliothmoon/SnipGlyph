//go:build !windows || !cgo

package ocr

var (
	embeddedDetONNX []byte
	embeddedRecONNX []byte
	embeddedDictTxt []byte
)
