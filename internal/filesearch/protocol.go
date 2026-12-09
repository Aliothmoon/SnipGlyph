// Package filesearch implements the Go client for the Rust SnipGlyphIndex
// NTFS MFT/USN daemon (`\\.\pipe\SnipGlyphIdx_v1`) plus a non-admin portable
// fallback indexer for systems where the Windows service is not installed.
package filesearch

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	PipeName = `\\.\pipe\SnipGlyphIdx_v1`

	HeaderSize   = 16
	MaxReqBytes  = 64 * 1024
	MaxRespBytes = 8 * 1024 * 1024

	MsgSearchReq    uint16 = 0x0001
	MsgSearchResp   uint16 = 0x0002
	MsgSearchCancel uint16 = 0x0003
	MsgStatusReq    uint16 = 0x0004
	MsgStatusResp   uint16 = 0x0005
	MsgRescanReq    uint16 = 0x0006
	MsgPing         uint16 = 0x0007
	MsgPong         uint16 = 0x0008
	// MsgWatchReq waits until an entry matching a query changes (long poll).
	MsgWatchReq  uint16 = 0x0009
	MsgWatchResp uint16 = 0x000A
	MsgError     uint16 = 0x00FF

	FlagIsDir     uint8 = 1 << 0
	FlagHidden    uint8 = 1 << 1
	FlagSystem    uint8 = 1 << 2
	FlagSizeKnown uint8 = 1 << 3

	// SearchReq.Flags
	SearchHideHidden uint32 = 1 << 0 // drop hidden entries and everything inside hidden folders
	SearchHideSystem uint32 = 1 << 1 // drop system entries and everything inside system folders
	SearchPinyin     uint32 = 1 << 2 // plain name terms also match CJK names by pinyin

	// MaxExcludePaths caps SearchReq.Exclude.
	MaxExcludePaths = 256
)

type SyncState uint8

const (
	SyncBuilding   SyncState = 0
	SyncCatchingUp SyncState = 1
	SyncInSync     SyncState = 2
	SyncDegraded   SyncState = 3
)

type SortField uint8

const (
	SortRelevance SortField = 0
	SortName      SortField = 1
	SortPath      SortField = 2
	SortSize      SortField = 3
	SortMtime     SortField = 4
)

type FrameHeader struct {
	Len     uint32
	MsgType uint16
	Flags   uint16
	ReqID   uint64
}

func WriteFrame(w io.Writer, msgType, flags uint16, reqID uint64, payload []byte) error {
	if len(payload) == 0 {
		var hdr [HeaderSize]byte
		binary.LittleEndian.PutUint16(hdr[4:6], msgType)
		binary.LittleEndian.PutUint16(hdr[6:8], flags)
		binary.LittleEndian.PutUint64(hdr[8:16], reqID)
		_, err := w.Write(hdr[:])
		return err
	}
	frame := make([]byte, HeaderSize+len(payload))
	binary.LittleEndian.PutUint32(frame[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint16(frame[4:6], msgType)
	binary.LittleEndian.PutUint16(frame[6:8], flags)
	binary.LittleEndian.PutUint64(frame[8:16], reqID)
	copy(frame[HeaderSize:], payload)
	_, err := w.Write(frame)
	return err
}

func ReadFrame(r io.Reader, maxPayload int) (FrameHeader, []byte, error) {
	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return FrameHeader{}, nil, err
	}
	h := FrameHeader{
		Len:     binary.LittleEndian.Uint32(hdr[0:4]),
		MsgType: binary.LittleEndian.Uint16(hdr[4:6]),
		Flags:   binary.LittleEndian.Uint16(hdr[6:8]),
		ReqID:   binary.LittleEndian.Uint64(hdr[8:16]),
	}
	if int(h.Len) > maxPayload {
		return FrameHeader{}, nil, fmt.Errorf("frame payload %d exceeds cap %d", h.Len, maxPayload)
	}
	var payload []byte
	if h.Len > 0 {
		payload = make([]byte, h.Len)
		if _, err := io.ReadFull(r, payload); err != nil {
			return FrameHeader{}, nil, err
		}
	}
	return h, payload, nil
}

type SearchReq struct {
	Query      string
	SortField  SortField
	SortAsc    bool
	Offset     uint32
	Limit      uint32
	VolumeMask uint32
	// Flags holds Search* option bits.
	Flags uint32
	// ListID names the full result list being paged (from SearchResp.ListID; 0 = none).
	ListID uint32
	// Exclude lists folders whose contents are left out (full paths).
	Exclude []string
	// MinSeq keeps the service from answering with cached results older than this change
	// sequence number (SearchResp.ChangeSeq; 0 = any).
	MinSeq uint64
}

func (r SearchReq) Encode() []byte {
	qb := []byte(r.Query)
	out := make([]byte, 18+len(qb), 18+len(qb)+10)
	out[0] = byte(r.SortField)
	if r.SortAsc {
		out[1] = 1
	}
	binary.LittleEndian.PutUint32(out[2:6], r.Offset)
	binary.LittleEndian.PutUint32(out[6:10], r.Limit)
	binary.LittleEndian.PutUint32(out[10:14], r.VolumeMask)
	binary.LittleEndian.PutUint32(out[14:18], uint32(len(qb)))
	copy(out[18:], qb)
	out = binary.LittleEndian.AppendUint32(out, r.Flags)
	out = binary.LittleEndian.AppendUint32(out, r.ListID)
	ex := r.Exclude
	if len(ex) > MaxExcludePaths {
		ex = ex[:MaxExcludePaths]
	}
	out = binary.LittleEndian.AppendUint16(out, uint16(len(ex)))
	for _, e := range ex {
		b := []byte(e)
		if len(b) > 0xFFFF {
			b = b[:0xFFFF]
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(len(b)))
		out = append(out, b...)
	}
	return binary.LittleEndian.AppendUint64(out, r.MinSeq)
}

// WatchReq asks the service to answer once an entry matching Search changes after Since.
type WatchReq struct {
	// Since is the SearchResp.ChangeSeq the shown results reflect.
	Since     uint64
	TimeoutMs uint32
	Search    SearchReq
}

func (r WatchReq) Encode() []byte {
	out := binary.LittleEndian.AppendUint64(nil, r.Since)
	out = binary.LittleEndian.AppendUint32(out, r.TimeoutMs)
	return append(out, r.Search.Encode()...)
}

// WatchResp answers a WatchReq.
type WatchResp struct {
	// Seq is the latest change sequence number; the next watch passes it as Since.
	Seq uint64
	// Changed reports a change to a matching entry (false = timed out).
	Changed bool
}

func DecodeWatchResp(data []byte) (WatchResp, error) {
	if len(data) < 9 {
		return WatchResp{}, errors.New("WatchResp truncated")
	}
	return WatchResp{Seq: binary.LittleEndian.Uint64(data[0:8]), Changed: data[8] != 0}, nil
}

type SearchHit struct {
	Flags   uint8
	Volume  byte
	Size    uint64
	Mtime   uint32
	Score   uint32
	Name    string
	DirPath string
}

func (h SearchHit) IsDir() bool { return h.Flags&FlagIsDir != 0 }

func (h SearchHit) FullPath() string {
	if h.DirPath == "" {
		return h.Name
	}
	if h.DirPath[len(h.DirPath)-1] == '\\' {
		return h.DirPath + h.Name
	}
	return h.DirPath + `\` + h.Name
}

type SearchResp struct {
	TotalHits uint32
	SyncState SyncState
	ElapsedUs uint32
	// ListID names the full result list this page came from (0 = the first-pages window).
	// Pages of different lists may order equal-ranked rows differently, so a client drops
	// pages of the previous list when it changes.
	ListID uint16
	Items  []SearchHit
	// ChangeSeq is the change sequence number the results reflect at least (0 = unknown,
	// e.g. an older service or the fallback index).
	ChangeSeq uint64
}

func DecodeSearchResp(data []byte) (SearchResp, error) {
	if len(data) < 16 {
		return SearchResp{}, errors.New("SearchResp truncated")
	}
	resp := SearchResp{
		TotalHits: binary.LittleEndian.Uint32(data[0:4]),
		SyncState: SyncState(data[4]),
		ListID:    binary.LittleEndian.Uint16(data[6:8]),
		ElapsedUs: binary.LittleEndian.Uint32(data[8:12]),
	}
	count := int(binary.LittleEndian.Uint32(data[12:16]))
	pos := 16
	resp.Items = make([]SearchHit, 0, min(count, 4096))
	for range count {
		if pos+24 > len(data) {
			return SearchResp{}, errors.New("SearchHit header truncated")
		}
		flags := data[pos]
		vol := data[pos+1]
		nlen := int(binary.LittleEndian.Uint16(data[pos+2 : pos+4]))
		dlen := int(binary.LittleEndian.Uint16(data[pos+4 : pos+6]))
		sz := binary.LittleEndian.Uint64(data[pos+8 : pos+16])
		mt := binary.LittleEndian.Uint32(data[pos+16 : pos+20])
		sc := binary.LittleEndian.Uint32(data[pos+20 : pos+24])
		pos += 24
		if pos+nlen+dlen > len(data) {
			return SearchResp{}, errors.New("SearchHit strings truncated")
		}
		name := string(data[pos : pos+nlen])
		pos += nlen
		dirPath := string(data[pos : pos+dlen])
		pos += dlen
		resp.Items = append(resp.Items, SearchHit{
			Flags:   flags,
			Volume:  vol,
			Size:    sz,
			Mtime:   mt,
			Score:   sc,
			Name:    name,
			DirPath: dirPath,
		})
	}
	if pos+8 <= len(data) {
		resp.ChangeSeq = binary.LittleEndian.Uint64(data[pos : pos+8])
	}
	return resp, nil
}

type VolumeStatus struct {
	Letter      byte
	SyncState   SyncState
	Entries     uint32
	UniqueNames uint32
	DeltaCount  uint32
	Generation  uint64
	LastUsn     int64
	SnapBytes   uint64
}

type StatusResp struct {
	SyncState    SyncState
	BootReadyMs  uint32
	TotalEntries uint64
	Volumes      []VolumeStatus
}

func DecodeStatusResp(data []byte) (StatusResp, error) {
	if len(data) < 20 {
		return StatusResp{}, errors.New("StatusResp truncated")
	}
	st := StatusResp{
		SyncState:    SyncState(data[0]),
		BootReadyMs:  binary.LittleEndian.Uint32(data[4:8]),
		TotalEntries: binary.LittleEndian.Uint64(data[8:16]),
	}
	count := int(binary.LittleEndian.Uint32(data[16:20]))
	pos := 20
	st.Volumes = make([]VolumeStatus, 0, min(count, 64))
	for range count {
		if pos+40 > len(data) {
			return StatusResp{}, errors.New("VolumeStatus truncated")
		}
		st.Volumes = append(st.Volumes, VolumeStatus{
			Letter:      data[pos],
			SyncState:   SyncState(data[pos+1]),
			Entries:     binary.LittleEndian.Uint32(data[pos+4 : pos+8]),
			UniqueNames: binary.LittleEndian.Uint32(data[pos+8 : pos+12]),
			DeltaCount:  binary.LittleEndian.Uint32(data[pos+12 : pos+16]),
			Generation:  binary.LittleEndian.Uint64(data[pos+16 : pos+24]),
			LastUsn:     int64(binary.LittleEndian.Uint64(data[pos+24 : pos+32])),
			SnapBytes:   binary.LittleEndian.Uint64(data[pos+32 : pos+40]),
		})
		pos += 40
	}
	return st, nil
}
