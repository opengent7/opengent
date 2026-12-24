//go:build linux

package oginit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func openDirNoFollow(dir string) (int, unix.Stat_t, error) {
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(clean) {
		return -1, unix.Stat_t{}, fmt.Errorf("ephemeral directory %s must be an absolute path", dir)
	}
	curFD, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, unix.Stat_t{}, fmt.Errorf("open root for %s: %w", dir, err)
	}
	trimmed := strings.TrimPrefix(clean, "/")
	if trimmed != "" {
		current := "/"
		for part := range strings.SplitSeq(trimmed, "/") {
			if part == "" || part == "." {
				continue
			}
			current = filepath.Join(current, part)
			nextFD, oerr := unix.Openat(curFD, part, unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			_ = unix.Close(curFD)
			if oerr != nil {
				if errors.Is(oerr, unix.ELOOP) {
					return -1, unix.Stat_t{}, fmt.Errorf("ephemeral directory %s must not be a symlink", dir)
				}
				if errors.Is(oerr, unix.ENOTDIR) {
					if info, lerr := os.Lstat(current); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
						return -1, unix.Stat_t{}, fmt.Errorf("ephemeral directory %s must not be a symlink", dir)
					}
					return -1, unix.Stat_t{}, fmt.Errorf("ephemeral path %s is not a directory", dir)
				}
				return -1, unix.Stat_t{}, fmt.Errorf("open ephemeral directory %s: %w", dir, oerr)
			}
			curFD = nextFD
		}
	}
	var st unix.Stat_t
	if err := unix.Fstat(curFD, &st); err != nil {
		_ = unix.Close(curFD)
		return -1, unix.Stat_t{}, fmt.Errorf("stat ephemeral directory %s: %w", dir, err)
	}
	return curFD, st, nil
}

func verifyTmpfsDirPlatform(dir string, expectedUID, expectedGID uint32) error {
	fd, st, err := openDirNoFollow(dir)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("ephemeral path %s is not a directory", dir)
	}
	if perm := st.Mode & 0o7777; perm != 0o700 {
		return fmt.Errorf("ephemeral directory %s permissions %#o must be 0700", dir, perm)
	}
	if expectedUID > 0 && st.Uid != expectedUID {
		return fmt.Errorf("ephemeral directory %s owner uid %d does not match %d", dir, st.Uid, expectedUID)
	}
	if expectedGID > 0 && st.Gid != expectedGID {
		return fmt.Errorf("ephemeral directory %s group gid %d does not match %d", dir, st.Gid, expectedGID)
	}

	var sfs unix.Statfs_t
	if err := unix.Fstatfs(fd, &sfs); err != nil {
		if !errors.Is(err, unix.EBADF) && !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("statfs ephemeral directory %s: %w", dir, err)
		}
		var lst unix.Stat_t
		if lerr := unix.Lstat(filepath.Clean(dir), &lst); lerr != nil || lst.Dev != st.Dev || lst.Ino != st.Ino {
			return fmt.Errorf("ephemeral directory %s changed during verification", dir)
		}
		if serr := unix.Statfs(filepath.Clean(dir), &sfs); serr != nil {
			return fmt.Errorf("statfs ephemeral directory %s: %w", dir, serr)
		}
	}

	flags := uint64(sfs.Flags) //nolint:gosec // statfs flags bitmask
	flagsValid := flags&stValid != 0
	var mi mountInfoEntry
	if rawMountInfo, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		mi = parseMountInfo(string(rawMountInfo), dir)
		if !flagsValid && mi.found {
			flags = mi.flags
			flagsValid = true
		} else if flagsValid && mi.found {
			flags &= mi.flags | ^uint64(stNoExec|stNoSuid|stNoDev)
		}
	}
	var sizeBytes uint64
	if sfs.Blocks > 0 && sfs.Bsize > 0 {
		sizeBytes = uint64(sfs.Blocks) * uint64(sfs.Bsize) //nolint:gosec // positive blocks and block size
	}
	var noNewPrivs, capBndKnown bool
	var capBnd uint64
	if rawStatus, err := os.ReadFile("/proc/self/status"); err == nil {
		noNewPrivs, capBnd, capBndKnown = parseProcStatusSecurity(string(rawStatus))
	}
	return validateTmpfsMount(dir, tmpfsMountState{
		fsType:              int64(sfs.Type),
		flags:               flags,
		flagsValid:          flagsValid,
		sizeBytes:           sizeBytes,
		noNewPrivs:          noNewPrivs,
		capBnd:              capBnd,
		capBndKnown:         capBndKnown,
		allowK8sEmptyDir:    os.Getenv(EnvEphemeralTmpfsMode) == EphemeralTmpfsModeK8sEmptyDir, //nolint:forbidigo // pod-injected tmpfs mode set by K8s provider spec
		mountInfoFound:      mi.found,
		mountInfoFSType:     mi.fsType,
		mountInfoMountPoint: mi.mountPoint,
	})
}

func verifyTmpfsMount(dir string) error {
	return verifyTmpfsDirPlatform(dir, 0, 0)
}
