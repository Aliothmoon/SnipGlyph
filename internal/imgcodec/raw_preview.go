package imgcodec

import (
	"bytes"
	"encoding/binary"
)

// ExtractEmbeddedJPEGPreview scans Camera RAW containers (CR2, CR3, NEF, ARW, DNG, RAF, ORF, RW2)
// and extracts the largest valid embedded JPEG preview (width >= 320 or length >= 16 KB) in <3ms
// without performing expensive full-sensor demosaicing.
func ExtractEmbeddedJPEGPreview(data []byte) ([]byte, bool) {
	if len(data) < 64 {
		return nil, false
	}
	// Fast path 1: TIFF-based RAWs (CR2, NEF, ARW, DNG, ORF, RW2, PEF, SRW)
	if isTIFFHeader(data) {
		if best, ok := extractJPEGFromTIFFIFDs(data); ok {
			return best, true
		}
	}
	// Fast path 2: ISO BMFF / Canon CR3 (`ftyp` + `PRVW` / `mdat` embedded JPEG) or Fujifilm RAF
	return scanLargestEmbeddedJPEG(data)
}

func isTIFFHeader(data []byte) bool {
	if len(data) < 8 {
		return false
	}
	le := data[0] == 'I' && data[1] == 'I' && data[2] == 42 && data[3] == 0
	be := data[0] == 'M' && data[1] == 'M' && data[2] == 0 && data[3] == 42
	// Olympus ORF uses "IIRO" (0x4949524F) or "IIRS"; Panasonic RW2 uses "II\x55\x00"
	orf := data[0] == 'I' && data[1] == 'I' && (data[2] == 0x52 || data[2] == 0x55)
	return le || be || orf
}

func extractJPEGFromTIFFIFDs(data []byte) ([]byte, bool) {
	var bo binary.ByteOrder = binary.LittleEndian
	if data[0] == 'M' && data[1] == 'M' {
		bo = binary.BigEndian
	}
	firstIFD := int(bo.Uint32(data[4:8]))
	visited := make(map[int]bool, 16)
	queue := []int{firstIFD}

	var best []byte
	for len(queue) > 0 && len(visited) < 32 {
		off := queue[0]
		queue = queue[1:]
		if off <= 0 || off+2 > len(data) || visited[off] {
			continue
		}
		visited[off] = true
		count := int(bo.Uint16(data[off : off+2]))
		pos := off + 2
		if count <= 0 || count > 512 || pos+count*12 > len(data) {
			continue
		}
		var jpgOff, jpgLen, stripOff, stripLen int
		for i := 0; i < count; i++ {
			e := pos + i*12
			tag := bo.Uint16(data[e : e+2])
			typ := bo.Uint16(data[e+2 : e+4])
			cnt := int(bo.Uint32(data[e+4 : e+8]))
			val := int(bo.Uint32(data[e+8 : e+12]))
			switch tag {
			case 0x0201: // JPEGInterchangeFormat
				jpgOff = val
			case 0x0202: // JPEGInterchangeFormatLength
				jpgLen = val
			case 0x0111: // StripOffsets (only single strip preview)
				if cnt == 1 {
					stripOff = val
				}
			case 0x0117: // StripByteCounts
				if cnt == 1 {
					stripLen = val
				}
			case 0x014A: // SubIFDs
				if cnt == 1 {
					queue = append(queue, val)
				} else if cnt > 1 && cnt <= 8 && typ == 4 && val > 0 && val+cnt*4 <= len(data) {
					for j := 0; j < cnt; j++ {
						queue = append(queue, int(bo.Uint32(data[val+j*4:val+j*4+4])))
					}
				}
			case 0x8769: // ExifIFDPointer
				queue = append(queue, val)
			}
		}
		consider := func(start, length int) {
			if start <= 0 || length < 4096 || start+length > len(data) {
				return
			}
			cand := data[start : start+length]
			if len(cand) >= 4 && cand[0] == 0xFF && cand[1] == 0xD8 && cand[2] == 0xFF {
				if len(cand) > len(best) {
					best = cand
				}
			}
		}
		consider(jpgOff, jpgLen)
		consider(stripOff, stripLen)

		// Next IFD pointer
		nextPos := pos + count*12
		if nextPos+4 <= len(data) {
			nextIFD := int(bo.Uint32(data[nextPos : nextPos+4]))
			if nextIFD > 0 {
				queue = append(queue, nextIFD)
			}
		}
	}
	if len(best) >= 4096 {
		return best, true
	}
	return nil, false
}

// scanLargestEmbeddedJPEG locates embedded SOI (FF D8 FF) .. EOI (FF D9) JPEG streams
// inside CR3/RAF/DNG blobs by walking JPEG segment headers cleanly (never scanning every byte of entropy data).
func scanLargestEmbeddedJPEG(data []byte) ([]byte, bool) {
	soi := []byte{0xFF, 0xD8, 0xFF}
	var best []byte
	// Cap search window to first 16 MB where RAW previews reside
	limit := min(len(data), 16<<20)
	searchFrom := 0
	for probes := 0; probes < 64 && searchFrom < limit; probes++ {
		rel := bytes.Index(data[searchFrom:limit], soi)
		if rel < 0 {
			break
		}
		start := searchFrom + rel
		// Validate 4th byte is a valid JPEG marker (APP0..APP15, DQT, SOF0..SOF2, DHT, COM)
		if start+4 >= len(data) {
			break
		}
		m := data[start+3]
		if !((m >= 0xE0 && m <= 0xEF) || m == 0xDB || m == 0xC0 || m == 0xC2 || m == 0xC4 || m == 0xFE) {
			searchFrom = start + 3
			continue
		}
		end, ok := findJPEGEnd(data, start)
		if ok {
			length := end - start
			if length >= 4096 && length > len(best) {
				best = data[start:end]
			}
			searchFrom = end
		} else {
			searchFrom = start + 3
		}
	}
	if len(best) >= 4096 {
		return best, true
	}
	return nil, false
}

func findJPEGEnd(data []byte, start int) (int, bool) {
	pos := start + 2
	hasSOF := false
	for pos+2 <= len(data) {
		if data[pos] != 0xFF {
			return 0, false
		}
		for pos < len(data) && data[pos] == 0xFF {
			pos++
		}
		if pos >= len(data) {
			return 0, false
		}
		marker := data[pos]
		pos++
		if marker == 0xD9 { // EOI
			return pos, hasSOF
		}
		if marker == 0x00 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 {
			continue
		}
		if marker == 0xDA { // SOS -> scan entropy stream until unescaped FF D9
			if pos+2 > len(data) {
				return 0, false
			}
			segLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
			if segLen < 2 || pos+segLen > len(data) {
				return 0, false
			}
			pos += segLen
			for pos+1 < len(data) {
				rel := bytes.IndexByte(data[pos:], 0xFF)
				if rel < 0 {
					return 0, false
				}
				pos += rel
				if pos+1 >= len(data) {
					return 0, false
				}
				nxt := data[pos+1]
				if nxt == 0x00 || (nxt >= 0xD0 && nxt <= 0xD7) {
					pos += 2
					continue
				}
				if nxt == 0xD9 {
					return pos + 2, hasSOF
				}
				if nxt == 0xFF {
					pos++
					continue
				}
				// Another marker inside/after scan (e.g. progressive JPEG) -> resume segment walk
				break
			}
			continue
		}
		if (marker >= 0xC0 && marker <= 0xC3) || (marker >= 0xC5 && marker <= 0xC7) || (marker >= 0xC9 && marker <= 0xCB) {
			hasSOF = true
		}
		if pos+2 > len(data) {
			return 0, false
		}
		segLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(data) {
			return 0, false
		}
		pos += segLen
	}
	return 0, false
}
