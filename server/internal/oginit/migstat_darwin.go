//go:build darwin

package oginit

import (
	"os"
	"syscall"
)

func statFileKeyFromInfo(info os.FileInfo) (fileStatKey, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return fileStatKey{}, false
	}
	return fileStatKey{
		exists:      true,
		dev:         uint64(st.Dev), //nolint:gosec // filesystem device identifier
		ino:         st.Ino,
		size:        st.Size,
		modTimeSec:  st.Mtimespec.Sec,
		modTimeNsec: st.Mtimespec.Nsec,
		chgTimeSec:  st.Ctimespec.Sec,
		chgTimeNsec: st.Ctimespec.Nsec,
		mode:        uint32(st.Mode),
		uid:         st.Uid,
		gid:         st.Gid,
	}, true
}
