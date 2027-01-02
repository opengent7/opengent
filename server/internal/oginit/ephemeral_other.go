//go:build !linux

package oginit

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

var errNonLinuxTmpfsUnavailable = errors.New("tmpfs verification requires Linux")

func verifyTmpfsDirPlatformWithSnapshot(dir string, expectedUID, expectedGID uint32, _ *tmpfsProcSnapshot) error {
	return verifyTmpfsDirPlatform(dir, expectedUID, expectedGID)
}

func verifyTmpfsDirPlatform(dir string, expectedUID, expectedGID uint32) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat ephemeral directory %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("ephemeral directory %s must not be a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("ephemeral path %s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("ephemeral directory %s permissions %#o must be 0700", dir, perm)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if expectedUID > 0 && st.Uid != expectedUID {
			return fmt.Errorf("ephemeral directory %s owner uid %d does not match %d", dir, st.Uid, expectedUID)
		}
		if expectedGID > 0 && st.Gid != expectedGID {
			return fmt.Errorf("ephemeral directory %s group gid %d does not match %d", dir, st.Gid, expectedGID)
		}
	}
	return errNonLinuxTmpfsUnavailable
}
