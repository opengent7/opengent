//go:build darwin

package snapshot

import (
	"math"
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

func setFileMtime(root *os.Root, rel string, f *os.File, mtime time.Time) error {
	if mtime.IsZero() {
		return nil
	}
	if mtime.Unix() < 0 || mtime.Nanosecond()%1000 != 0 {
		return root.Chtimes(rel, mtime, mtime)
	}
	rawFD := f.Fd()
	if rawFD > math.MaxInt {
		return root.Chtimes(rel, mtime, mtime)
	}
	fd := int(rawFD)
	tv := unix.Timeval{
		Sec:  mtime.Unix(),
		Usec: int32(mtime.Nanosecond() / 1000), //nolint:gosec // Nanosecond() is bounded in [0, 999_999_999]
	}
	times := []unix.Timeval{tv, tv}
	var err error
	for {
		err = unix.Futimes(fd, times)
		if err != unix.EINTR {
			break
		}
	}
	runtime.KeepAlive(f)
	if err == nil {
		return nil
	}
	if err == unix.ENOSYS {
		return root.Chtimes(rel, mtime, mtime)
	}
	return &os.PathError{Op: "chtimes", Path: rel, Err: err}
}
