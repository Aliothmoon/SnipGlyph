//go:build windows

package viewer

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"SnipGlyph/internal/gfx/com"
	"SnipGlyph/internal/imgcodec"
)

func TestRecycleFileViaCOM(t *testing.T) {
	p := filepath.Join(t.TempDir(), "snipglyph_recycle_test.tmp")
	if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := RecycleFile(p); err != nil {
		t.Fatalf("RecycleFile: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("expected file to be moved to Recycle Bin, stat err=%v", err)
	}
}

func TestFormatFileSizeAndDefaults(t *testing.T) {
	if got := formatFileSize(512); got != "512 B" {
		t.Fatalf("got %q", got)
	}
	if got := formatFileSize(2048); got != "2.0 KB" {
		t.Fatalf("got %q", got)
	}
	if got := formatFileSize(3 * 1024 * 1024); got != "3.00 MB" {
		t.Fatalf("got %q", got)
	}
	def := DefaultSettings()
	if def.MultiWindow {
		t.Fatalf("expected single-instance reuse by default")
	}
	if def.CacheMemoryMB != 256 || !def.FreePan || !def.WatchDirectory {
		t.Fatalf("unexpected default settings: %+v", def)
	}
	if got := formatAspectRatio(1920, 1080); got != "16:9 (1.78:1)" {
		t.Fatalf("formatAspectRatio(1920,1080) = %q", got)
	}
	var dst imgcodec.Meta
	mergeProbedMeta(&dst, imgcodec.Meta{Format: "PNG", FileSize: 12345, BitsPerPixel: 32, HasAlpha: true, GenPrompt: "prompt"})
	if dst.Format != "PNG" || dst.FileSize != 12345 || dst.BitsPerPixel != 32 || !dst.HasAlpha || dst.GenPrompt != "prompt" {
		t.Fatalf("mergeProbedMeta failed: %+v", dst)
	}
	// Test Explorer-grade rename stem preservation & invalid char validation
	p, name, errMsg := resolveRenameTarget(`C:\pics\shot.png`, "hero_banner")
	if errMsg != "" || name != "hero_banner.png" || p != `C:\pics\hero_banner.png` {
		t.Fatalf("resolveRenameTarget preserve ext failed: p=%q name=%q err=%q", p, name, errMsg)
	}
	_, _, errMsg = resolveRenameTarget(`C:\pics\shot.png`, "bad:name.png")
	if errMsg == "" {
		t.Fatalf("expected invalid char error")
	}
}

func TestDiscoverExternalEditorsFindsSystemEditor(t *testing.T) {
	eds := DiscoverExternalEditors(nil)
	if len(eds) == 0 {
		t.Log("no external editors discovered on this runner")
	}
	for _, ed := range eds {
		if ed.Name == "" || ed.Path == "" {
			t.Fatalf("invalid editor entry: %+v", ed)
		}
	}
}

func TestOLEHDropAllocationAndCrossVolumeMove(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.png")
	dst := filepath.Join(dir, "sub", "b.png")
	if err := os.WriteFile(src, []byte("hello-drag"), 0o644); err != nil {
		t.Fatal(err)
	}
	hMem := allocHDropHGlobal([]string{src})
	if hMem == 0 {
		t.Fatal("allocHDropHGlobal returned 0")
	}
	procGlobalFree.Call(hMem)

	if err := moveFileCrossVolume(src, dst); err != nil {
		t.Fatalf("moveFileCrossVolume: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("expected source removed after move")
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "hello-drag" {
		t.Fatalf("moved content mismatch: %q err=%v", string(got), err)
	}
}

func TestOLEComRefcountAndCheckptrSafety(t *testing.T) {
	dir := t.TempDir()
	sample := filepath.Join(dir, "drag_me.png")
	if err := os.WriteFile(sample, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	doObj := newOLEDataObject([]string{sample})
	if doObj == 0 {
		t.Fatal("newOLEDataObject returned 0")
	}
	doPtr := unsafe.Add(unsafe.Pointer(nil), doObj)

	// The object's methods are Go callbacks. A callback can grow the goroutine stack and
	// move it, so out-params handed to them must live on the heap, not this stack.
	qiOut := onHeap(new(uintptr))
	enumObj := onHeap(new(uintptr))
	cloned := onHeap(new(uintptr))
	fe := onHeap(new(oleFormatEtc))
	fetched := onHeap(new(uint32))
	med := onHeap(new(oleStgMedium))
	conn := onHeap(new(uint32))

	// QueryInterface(IID_IDataObject) increments refcount -> 2
	if hr := com.CallHR(doPtr, 0, uintptr(unsafe.Pointer(&iidIDataObject)), uintptr(unsafe.Pointer(qiOut))); hr.Failed() || *qiOut != doObj {
		t.Fatalf("QI failed: hr=%v qiOut=%x", hr, *qiOut)
	}
	// Release extra ref -> 1
	if refs := com.Call(doPtr, 2); refs != 1 {
		t.Fatalf("expected refcount 1 after Release, got %d", refs)
	}

	// EnumFormatEtc with dirty upper-32 bits on Win64 ABI (DATADIR_GET = 1)
	dirtyDir := uintptr(1) | (uintptr(0xDEAD) << 32)
	if hr := com.CallHR(doPtr, 8, dirtyDir, uintptr(unsafe.Pointer(enumObj))); hr.Failed() || *enumObj == 0 {
		t.Fatalf("EnumFormatEtc failed with dirty upper bits: hr=%v obj=%x", hr, *enumObj)
	}
	enumPtr := unsafe.Add(unsafe.Pointer(nil), *enumObj)

	// IEnumFORMATETC::Next(1) with dirty upper bits
	if hr := com.CallHR(enumPtr, 3, uintptr(1)|(uintptr(0xBEEF)<<32), uintptr(unsafe.Pointer(fe)), uintptr(unsafe.Pointer(fetched))); hr != 0 || *fetched != 1 || fe.Format != cfHDrop {
		t.Fatalf("Enum.Next failed: hr=%x fetched=%d fmt=%d", uint32(hr), *fetched, fe.Format)
	}
	// IEnumFORMATETC::Skip(0xFFFFFFFF) must NOT wraparound uint32 to 0!
	if hr := com.CallHR(enumPtr, 4, uintptr(0xFFFFFFFF)); hr != sFalse {
		t.Fatalf("expected S_FALSE on Skip(0xFFFFFFFF), got %x", uint32(hr))
	}
	// Reset + Clone + GetData
	if hr := com.CallHR(enumPtr, 5); hr != 0 {
		t.Fatalf("Reset failed: %x", uint32(hr))
	}
	if hr := com.CallHR(enumPtr, 6, uintptr(unsafe.Pointer(cloned))); hr != 0 || *cloned == 0 {
		t.Fatalf("Clone failed: hr=%x cloned=%x", uint32(hr), *cloned)
	}
	if refs := com.Call(unsafe.Add(unsafe.Pointer(nil), *cloned), 2); refs != 0 {
		t.Fatalf("cloned Release expected 0, got %d", refs)
	}
	if refs := com.Call(enumPtr, 2); refs != 0 {
		t.Fatalf("enum Release expected 0, got %d", refs)
	}

	// GetData(CF_HDROP)
	if hr := com.CallHR(doPtr, 3, uintptr(unsafe.Pointer(fe)), uintptr(unsafe.Pointer(med))); hr != 0 || med.HGlobal == 0 {
		t.Fatalf("GetData failed: hr=%x hGlobal=%x", uint32(hr), med.HGlobal)
	}
	procGlobalFree.Call(med.HGlobal)

	// DAdvise returns OLE_E_ADVISENOTSUPPORTED (0x80040003) and zeroes pdwConn
	*conn = 0x12345678
	if hr := com.Call(doPtr, 9, 0, 0, 0, uintptr(unsafe.Pointer(conn))); hr != oleEAdviseNotSupported || *conn != 0 {
		t.Fatalf("DAdvise unexpected hr=0x%X conn=0x%X", hr, *conn)
	}

	// Final Release -> 0 (frees Win32 heap + removes sync.Map handle)
	if refs := com.Call(doPtr, 2); refs != 0 {
		t.Fatalf("final Release expected 0, got %d", refs)
	}
}

// heapKeep pins test out-params on the heap: storing them in a global stops escape
// analysis from leaving them on the goroutine stack.
var heapKeep []any

func onHeap[T any](p *T) *T {
	heapKeep = append(heapKeep, p)
	return p
}
