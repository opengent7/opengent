//go:build darwin

package oginit

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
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

func pathHasAccessACL(p string) bool {
	for _, attr := range []string{"system.posix_acl_access", "system.nfs4_acl", "system.richacl"} {
		_, err := unix.Lgetxattr(p, attr, nil)
		if err == nil {
			return true
		}
		if errors.Is(err, unix.ENOATTR) || errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
			continue
		}
		return true
	}
	return false
}
