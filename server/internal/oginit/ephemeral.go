package oginit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxT3SecretStoreKeyBytes = 4 << 10

func VerifyEphemeralTmpfs(dir string, expectedUID, expectedGID uint32) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("ephemeral directory path is empty")
	}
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
	return verifyTmpfsMount(dir)
}

func WriteT3EphemeralKeyFromStdin(dir string) error {
	return writeT3EphemeralKey(os.Stdin, dir)
}

func writeT3EphemeralKey(r io.Reader, dir string) error {
	if err := VerifyEphemeralTmpfs(dir, uint32(os.Geteuid()), uint32(os.Getegid())); err != nil { //nolint:gosec // effective uid/gid are non-negative on Unix
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxT3SecretStoreKeyBytes+1))
	if err != nil {
		return fmt.Errorf("read t3 secret store key: %w", err)
	}
	if len(raw) > maxT3SecretStoreKeyBytes {
		return errors.New("t3 secret store key exceeds maximum size")
	}
	dst := filepath.Join(dir, T3SecretStoreKeyFile)
	if len(raw) == 0 {
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := writeAtomicFile(dst, raw, 0o400); err != nil {
		return err
	}
	return nil
}
