package oginit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	DefaultManagedPolicyPath     = domain.ManagedPolicyRuntimePath
	DefaultManagedPolicyLinkPath = domain.ManagedPolicySystemPath
)

func ValidateManagedPolicy(raw json.RawMessage) error {
	return domain.ValidateManagedPolicyJSON(raw)
}

func managedPolicyReady(targetPath, linkPath string) bool {
	if targetPath == "" {
		return false
	}
	info, err := os.Stat(filepath.Dir(targetPath))
	if err != nil || !info.IsDir() {
		return false
	}
	// 父目录（生产为 /run/opengent）必须归当前进程用户（生产为 root UID 0）所有且无组/其他写权限，
	// 防止 agent（10001）或 og-runtime（10002）删除、替换或抢占策略文件。
	if info.Mode().Perm()&0o022 != 0 {
		return false
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return false
	}
	if linkPath == "" || filepath.Clean(linkPath) == filepath.Clean(targetPath) {
		return true
	}
	dest, err := os.Readlink(linkPath)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(dest) {
		dest = filepath.Join(filepath.Dir(linkPath), dest)
	}
	return filepath.Clean(dest) == filepath.Clean(targetPath)
}

// 仅由 og-init（UID 0）在 root:root 0755 目录中原子写入 0644 只读策略文件，agent（10001）可读不可篡改。
func writeManagedPolicyFile(targetPath string, raw []byte) error {
	if targetPath == "" {
		return errors.New("managed policy path is not configured")
	}
	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("managed policy target must not be a symlink")
		}
		if info.IsDir() {
			return errors.New("managed policy target must not be a directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat managed policy target: %w", err)
	}
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".t3code-policy-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp managed policy: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	payload := append(bytes.TrimSpace(raw), '\n')
	if _, err := tmp.Write(payload); err != nil {
		cleanup()
		return fmt.Errorf("write temp managed policy: %w", err)
	}
	// T3（agent 10001）须可读，父目录属 root 0755 保证其不可删除或替换。
	if err := tmp.Chmod(0o644); err != nil { //nolint:gosec // 只读非敏感策略文件，agent 需只读权限
		cleanup()
		return fmt.Errorf("chmod temp managed policy: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp managed policy: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp managed policy: %w", err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("install managed policy: %w", err)
	}
	return nil
}
