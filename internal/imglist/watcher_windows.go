//go:build windows

package imglist

import (
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"SnipGlyph/internal/imgcodec"
)

// DirEvent summarizes debounced filesystem changes inside the watched image directory.
type DirEvent struct {
	Dir              string
	ModifiedKeys     map[string]bool // normalized keys whose bytes changed on disk
	StructureChanged bool            // files added, deleted, or renamed
}

// DirWatcher monitors a single directory using Win32 IOCP + ReadDirectoryChangesW
// with 150ms coalescing debounce and deterministic zero-leak Close().
type DirWatcher struct {
	dir     string
	hDir    windows.Handle
	iocp    windows.Handle
	onEvent func(DirEvent)

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

const iocpKeyWatch = 1
const iocpKeyStop = 2

// NewDirWatcher starts watching dir for image file additions, deletions, renames, and modifications.
func NewDirWatcher(dir string, onEvent func(DirEvent)) (*DirWatcher, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return nil, err
	}
	hDir, err := windows.CreateFile(
		p,
		windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return nil, err
	}
	iocp, err := windows.CreateIoCompletionPort(hDir, 0, iocpKeyWatch, 0)
	if err != nil {
		windows.CloseHandle(hDir)
		return nil, err
	}
	w := &DirWatcher{
		dir:     dir,
		hDir:    hDir,
		iocp:    iocp,
		onEvent: onEvent,
	}
	w.wg.Add(1)
	go w.loop()
	return w, nil
}

func (w *DirWatcher) loop() {
	defer w.wg.Done()
	const filter = windows.FILE_NOTIFY_CHANGE_FILE_NAME |
		windows.FILE_NOTIFY_CHANGE_LAST_WRITE |
		windows.FILE_NOTIFY_CHANGE_SIZE |
		windows.FILE_NOTIFY_CHANGE_CREATION

	// Use uint32 backing slice so buffer is guaranteed 4-byte aligned for FILE_NOTIFY_INFORMATION.
	rawWords := make([]uint32, 8*1024) // 32 KB
	buf := unsafe.Slice((*byte)(unsafe.Pointer(&rawWords[0])), len(rawWords)*4)
	ov := new(windows.Overlapped)

	var (
		pendingMu  sync.Mutex
		pendingMod = make(map[string]bool)
		pendingStr bool
		debounce   *time.Timer
	)
	flush := func() {
		pendingMu.Lock()
		if len(pendingMod) == 0 && !pendingStr {
			pendingMu.Unlock()
			return
		}
		ev := DirEvent{
			Dir:              w.dir,
			ModifiedKeys:     pendingMod,
			StructureChanged: pendingStr,
		}
		pendingMod = make(map[string]bool)
		pendingStr = false
		pendingMu.Unlock()

		w.mu.Lock()
		isClosed := w.closed
		w.mu.Unlock()
		if !isClosed && w.onEvent != nil {
			w.onEvent(ev)
		}
	}
	defer func() {
		pendingMu.Lock()
		if debounce != nil {
			debounce.Stop()
		}
		pendingMu.Unlock()
	}()

	for {
		*ov = windows.Overlapped{}
		err := windows.ReadDirectoryChanges(w.hDir, &buf[0], uint32(len(buf)), false, filter, nil, ov, 0)
		if err != nil && err != windows.ERROR_IO_PENDING {
			return
		}

		var n uint32
		var key uintptr
		var gotOv *windows.Overlapped
		if err := windows.GetQueuedCompletionStatus(w.iocp, &n, &key, &gotOv, windows.INFINITE); err != nil {
			return
		}
		if key == iocpKeyStop {
			return
		}
		w.mu.Lock()
		isClosed := w.closed
		w.mu.Unlock()
		if isClosed {
			return
		}
		if n == 0 {
			continue
		}

		var offset uint32
		triggered := false
		for {
			if int(offset)+int(unsafe.Sizeof(windows.FileNotifyInformation{})) > int(n) {
				break
			}
			fni := (*windows.FileNotifyInformation)(unsafe.Pointer(&buf[offset]))
			nameLen := int(fni.FileNameLength / 2)
			if nameLen > 0 {
				nameSlice := unsafe.Slice(&fni.FileName, nameLen)
				rel := windows.UTF16ToString(nameSlice)
				if imgcodec.IsSupportedPath(rel) || strings.Contains(rel, ".") {
					full := filepath.Join(w.dir, rel)
					k := normKey(full)
					pendingMu.Lock()
					switch fni.Action {
					case windows.FILE_ACTION_MODIFIED:
						pendingMod[k] = true
						triggered = true
					case windows.FILE_ACTION_ADDED, windows.FILE_ACTION_REMOVED,
						windows.FILE_ACTION_RENAMED_OLD_NAME, windows.FILE_ACTION_RENAMED_NEW_NAME:
						pendingStr = true
						triggered = true
					}
					pendingMu.Unlock()
				}
			}
			if fni.NextEntryOffset == 0 {
				break
			}
			offset += fni.NextEntryOffset
		}

		if triggered {
			pendingMu.Lock()
			if debounce != nil {
				debounce.Reset(150 * time.Millisecond)
			} else {
				debounce = time.AfterFunc(150*time.Millisecond, flush)
			}
			pendingMu.Unlock()
		}
	}
}

// Close cancels pending directory reads, signals IOCP stop, waits for exit, and closes handles.
func (w *DirWatcher) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	hDir := w.hDir
	iocp := w.iocp
	w.mu.Unlock()

	_ = windows.CancelIoEx(hDir, nil)
	_ = windows.PostQueuedCompletionStatus(iocp, 0, iocpKeyStop, nil)
	w.wg.Wait()
	_ = windows.CloseHandle(hDir)
	_ = windows.CloseHandle(iocp)
}
