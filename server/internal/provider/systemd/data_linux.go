package systemd

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func directoryID(path string) (string, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0o7777 != 0o700 || st.Mask&(unix.STATX_INO|unix.STATX_BTIME) != (unix.STATX_INO|unix.STATX_BTIME) {
		return "", unix.ENOTDIR
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d:%d", st.Dev_major, st.Dev_minor, st.Ino, st.Btime.Sec, st.Btime.Nsec, st.Uid, st.Gid, st.Mode), nil
}

func publishNoReplace(src, dst string) error {
	return unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE)
}
