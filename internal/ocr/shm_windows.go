package ocr

import (
	"fmt"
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

type shmHandle struct {
	h      windows.Handle // ours, closed by close()
	remote uint64         // the read-only duplicate in the worker, closed there
}

// createFrameSHM copies pix into an unnamed pagefile-backed section and
// duplicates a read-only handle to it into the worker process target, so no
// other process can find the screenshot by name. The worker closes its handle
// once it has read the frame.
func createFrameSHM(pix []byte, target windows.Handle) (*shmHandle, error) {
	n := uint64(len(pix))
	if n == 0 || n > maxFrame {
		return nil, fmt.Errorf("invalid shm size %d", n)
	}
	h, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE, uint32(n>>32), uint32(n), nil)
	if err != nil {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, err
	}
	addr, err := windows.MapViewOfFile(h, windows.FILE_MAP_WRITE, 0, 0, uintptr(n))
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	copy(mappedBytes(addr, int(n)), pix)
	_ = windows.UnmapViewOfFile(addr)
	var remote windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), h, target, &remote, windows.FILE_MAP_READ, false, 0); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("DuplicateHandle: %w", err)
	}
	return &shmHandle{h: h, remote: uint64(remote)}, nil
}

func (s *shmHandle) close() {
	if s != nil && s.h != 0 {
		_ = windows.CloseHandle(s.h)
		s.h = 0
	}
}

// mapFrameSHM maps the section handle the client duplicated into this
// process read-only and returns a zero-copy view of it plus a cleanup that
// unmaps it and closes the handle. The handle is closed on failure too.
func mapFrameSHM(h windows.Handle, size int) ([]byte, func(), error) {
	if size <= 0 || uint32(size) > maxFrame {
		_ = windows.CloseHandle(h)
		return nil, nil, fmt.Errorf("invalid shm frame size %d", size)
	}
	addr, err := windows.MapViewOfFile(h, windows.FILE_MAP_READ, 0, 0, uintptr(size))
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, nil, fmt.Errorf("MapViewOfFile: %w", err)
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
