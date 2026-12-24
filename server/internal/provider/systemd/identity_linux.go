package systemd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openProcessIdentity(pid, dir string, r record, uid int) (*os.Root, error) {
	root, err := os.OpenRoot("/proc/" + pid + "/root")
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for rel, host := range map[string]string{".": r.Rootfs, "home/agent": filepath.Join(dir, "home"), "workspace": filepath.Join(dir, "workspace")} {
		src, err := os.Stat(host)
		if err != nil {
			return nil, err
		}
		actual, err := root.Lstat(rel)
		if err != nil || !actual.IsDir() || !os.SameFile(src, actual) {
			return nil, errors.New("SSH process root or data binds do not match the assigned instance")
		}
	}
	for _, rel := range []string{"var", "var/lib", "var/lib/opengent-runtime", "var/lib/opengent-runtime/identity"} {
		info, err := root.Lstat(rel)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errors.New("SSH identity path contains a non-directory or symlink")
		}
	}
	state, err := root.OpenFile("var/lib/opengent-runtime", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = state.Close() }()
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(state.Fd()), &fs); err != nil {
		return nil, err
	}
	const required = unix.ST_NOSUID | unix.ST_NODEV | unix.ST_NOEXEC
	if fs.Type != unix.TMPFS_MAGIC || fs.Flags&required != required || fs.Bsize <= 0 || fs.Blocks == 0 || fs.Blocks > (16<<20)/uint64(fs.Bsize) { //nolint:gosec // positive block size
		return nil, errors.New("SSH runtime state must be a restricted tmpfs of at most 16 MiB")
	}
	fd, err := unix.Openat(int(state.Fd()), "identity", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(fd) }()
	var mount uint64
	for _, descriptor := range []int{int(state.Fd()), fd} {
		var st unix.Statx_t
		if err := unix.Statx(descriptor, "", unix.AT_EMPTY_PATH, unix.STATX_BASIC_STATS|unix.STATX_MNT_ID, &st); err != nil {
			return nil, err
		}
		if st.Mode&0o7777 != 0o700 || int(st.Uid) != uid || int(st.Gid) != uid || st.Mnt_id == 0 || (mount != 0 && st.Mnt_id != mount) {
			return nil, errors.New("SSH identity requires a verified private runtime mount and runtime ownership")
		}
		mount = st.Mnt_id
	}
	return os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", fd))
}
