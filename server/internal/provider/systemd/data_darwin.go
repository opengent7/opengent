package systemd

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func directoryID(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0o7777 != 0o700 {
		return "", unix.ENOTDIR
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d", st.Dev, st.Ino, st.Btim.Sec, st.Btim.Nsec, st.Uid, st.Gid, st.Mode), nil
}

func publishNoReplace(src, dst string) error {
	return unix.RenamexNp(src, dst, unix.RENAME_EXCL)
}
