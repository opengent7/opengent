//go:build linux

package snapshot

import (
	"math"
	"os"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func setFileMtime(root *os.Root, rel string, f *os.File, mtime time.Time) error {
	if mtime.IsZero() {
		return nil
	}
	rawFD := f.Fd()
	if rawFD > math.MaxInt {
		return root.Chtimes(rel, mtime, mtime)
	}
	ts := unix.Timespec{
		Sec:  mtime.Unix(),
		Nsec: int64(mtime.Nanosecond()),
	}
	times := [2]unix.Timespec{ts, ts}
	var errno unix.Errno
	for {
		// external: Go x/sys/unix does not wrap Linux futimens(2); utimensat(fd, NULL, times, 0) is the kernel ABI.
		_, _, errno = unix.Syscall6(unix.SYS_UTIMENSAT, rawFD, 0, uintptr(unsafe.Pointer(&times[0])), 0, 0, 0) //nolint:gosec // G103: Linux futimens(2) kernel ABI
		if errno != unix.EINTR {
			break
		}
	}
	runtime.KeepAlive(f)
	runtime.KeepAlive(&times)
	if errno == 0 {
		return nil
	}
	if errno == unix.ENOSYS {
		return root.Chtimes(rel, mtime, mtime)
	}
	return &os.PathError{Op: "chtimes", Path: rel, Err: errno}
}
