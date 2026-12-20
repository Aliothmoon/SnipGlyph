package ocr

import (
	"fmt"
	"os"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// shmThreshold is the minimum BGRA payload size that uses shared memory instead
// of an inline anonymous pipe write (Windows os.Pipe defaults to a 4 KB buffer,
// so a 31.6 MiB 4K frame otherwise incurs ~8,100 kernel pipe context switches).
const shmThreshold = 256 * 1024

// shmMagicWidth is a sentinel placed in the request frame's width field to
// signal that the frame carries a shared-memory descriptor rather than inline pixels.
const shmMagicWidth = 0xFFFFFFFF

var (
	shmSeq               atomic.Uint64
	kernel32DLL          = windows.NewLazySystemDLL("kernel32.dll")
	procOpenFileMappingW = kernel32DLL.NewProc("OpenFileMappingW")
)

type shmHandle struct {
	h    windows.Handle
	name string
}

// createFrameSHM allocates a pagefile-backed named section, copies pix into it,
// and unmaps the client view while keeping the handle alive until close() is called.
func createFrameSHM(pix []byte) (*shmHandle, error) {
	n := uint64(len(pix))
	if n == 0 || n > maxFrame {
		return nil, fmt.Errorf("invalid shm size %d", n)
	}
	name := fmt.Sprintf(`Local\SnipGlyphOCR_%d_%d`, os.Getpid(), shmSeq.Add(1))
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFileMapping(
		windows.InvalidHandle,
		nil,
		windows.PAGE_READWRITE,
		uint32(n>>32),
		uint32(n),
		namePtr,
	)
	if err != nil {
		return nil, err
	}
	addr, err := windows.MapViewOfFile(h, windows.FILE_MAP_WRITE, 0, 0, uintptr(n))
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	dst := mappedBytes(addr, int(n))
	copy(dst, pix)
	_ = windows.UnmapViewOfFile(addr)
	return &shmHandle{h: h, name: name}, nil
}

func (s *shmHandle) close() {
	if s != nil && s.h != 0 {
		_ = windows.CloseHandle(s.h)
		s.h = 0
	}
}

// mapFrameSHM opens a client-created shared-memory section read-only and returns
// a zero-copy byte slice over the mapped view plus a cleanup function that unmaps
// and closes the handle immediately after recognition.
func mapFrameSHM(name string, size int) ([]byte, func(), error) {
	if size <= 0 || uint32(size) > maxFrame {
		return nil, nil, fmt.Errorf("invalid shm frame size %d", size)
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, nil, err
	}
	r1, _, callErr := procOpenFileMappingW.Call(
		uintptr(windows.FILE_MAP_READ),
		0,
		uintptr(unsafe.Pointer(namePtr)),
	)
	if r1 == 0 {
		return nil, nil, fmt.Errorf("OpenFileMappingW(%s): %w", name, callErr)
	}
	h := windows.Handle(r1)
	addr, err := windows.MapViewOfFile(h, windows.FILE_MAP_READ, 0, 0, uintptr(size))
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, nil, fmt.Errorf("MapViewOfFile(%s): %w", name, err)
	}
	buf := mappedBytes(addr, size)
	cleanup := func() {
		_ = windows.UnmapViewOfFile(addr)
		_ = windows.CloseHandle(h)
	}
	return buf, cleanup, nil
}

// attachKillOnCloseJob binds the worker process to a Windows Job Object with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so the worker never outlives a crashed parent.
func attachKillOnCloseJob(pid int) windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	err = windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	return job
}

func closeJobHandle(h windows.Handle) {
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
}

// mappedBytes views a Win32 OS-mapped region (outside the Go heap) as a byte slice.
func mappedBytes(addr uintptr, n int) []byte {
	return unsafe.Slice((*byte)(unsafe.Add(nil, addr)), n)
}
