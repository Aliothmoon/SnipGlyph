//go:build windows

package launcher

import "golang.org/x/sys/windows"

const (
	codePageGBK     = 936
	codePageGB18030 = 54936
)

// decodeCodePage converts b from a Windows code page to UTF-16, replacing invalid bytes.
func decodeCodePage(codePage uint32, b []byte) ([]uint16, error) {
	if len(b) == 0 {
		return nil, nil
	}
	n, err := windows.MultiByteToWideChar(codePage, 0, &b[0], int32(len(b)), nil, 0)
	if err != nil {
		return nil, err
	}
	out := make([]uint16, n)
	n, err = windows.MultiByteToWideChar(codePage, 0, &b[0], int32(len(b)), &out[0], n)
	return out[:n], err
}
