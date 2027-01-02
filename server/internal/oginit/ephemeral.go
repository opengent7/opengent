package oginit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxT3SecretStoreKeyBytes = 4 << 10

func VerifyEphemeralTmpfs(dir string, expectedUID, expectedGID uint32) error {
	return verifyTmpfsDirWithSnapshot(dir, expectedUID, expectedGID, nil)
}

func verifyTmpfsDirWithSnapshot(dir string, expectedUID, expectedGID uint32, snap *tmpfsProcSnapshot) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("ephemeral directory path is empty")
	}
	return verifyTmpfsDirPlatformWithSnapshot(dir, expectedUID, expectedGID, snap)
}

func VerifyNoSymlinksUnder(root, rel string) error {
	cleanRoot := filepath.Clean(root)
	cleanRel := filepath.Clean(rel)
	if cleanRel == "." || cleanRel == "" {
		info, err := os.Lstat(cleanRoot)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path %s must not be a symlink", cleanRoot)
		}
		if !info.IsDir() {
			return fmt.Errorf("path %s is not a directory", cleanRoot)
		}
		return nil
	}
	if filepath.IsAbs(cleanRel) || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("relative path %q escapes root %s", rel, root)
	}
	cur := cleanRoot
	if info, err := os.Lstat(cur); err != nil {
		return err
	} else if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("path %s must not be a symlink", cur)
	} else if !info.IsDir() {
		return fmt.Errorf("path %s is not a directory", cur)
	}
	for part := range strings.SplitSeq(filepath.ToSlash(cleanRel), "/") {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("path %s must not be a symlink", cur)
		}
		if !info.IsDir() {
			return fmt.Errorf("path %s is not a directory", cur)
		}
	}
	return nil
}

func PrepareRuntimeIdentityDir(stateDir string) error {
	if strings.TrimSpace(stateDir) == "" {
		return errors.New("runtime state directory path is empty")
	}
	info, err := os.Lstat(stateDir)
	if err != nil {
		return fmt.Errorf("stat runtime state directory %s: %w", stateDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("runtime state directory %s must not be a symlink", stateDir)
	}
	if !info.IsDir() {
		return fmt.Errorf("runtime state path %s is not a directory", stateDir)
	}
	identityDir := filepath.Join(stateDir, "identity")
	if idInfo, statErr := os.Lstat(identityDir); errors.Is(statErr, os.ErrNotExist) {
		if mkErr := os.Mkdir(identityDir, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return fmt.Errorf("create runtime identity directory %s: %w", identityDir, mkErr)
		}
	} else if statErr != nil {
		return fmt.Errorf("stat runtime identity directory %s: %w", identityDir, statErr)
	} else {
		if idInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("runtime identity directory %s must not be a symlink", identityDir)
		}
		if !idInfo.IsDir() {
			return fmt.Errorf("runtime identity path %s is not a directory", identityDir)
		}
		if idInfo.Mode().Perm() != 0o700 {
			if chErr := os.Chmod(identityDir, 0o700); chErr != nil { //nolint:gosec // identity directory requires 0700
				return fmt.Errorf("chmod runtime identity directory %s: %w", identityDir, chErr)
			}
		}
	}
	if err := VerifyNoSymlinksUnder(stateDir, "identity"); err != nil {
		return err
	}
	return VerifyEphemeralTmpfs(stateDir, uint32(os.Geteuid()), uint32(os.Getegid())) //nolint:gosec // effective uid/gid are non-negative on Unix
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
