//go:build !linux

package snapshot

import (
	"os"
	"syscall"
)

const syncFSNative = false

func syncFSFD(int) error {
	return errSyncFSUnsupported
}

func fileDeviceID(f *os.File) (uint64, bool) {
	info, err := f.Stat()
	if err != nil {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Dev < 0 {
		return 0, false
	}
	return uint64(st.Dev), true
}
