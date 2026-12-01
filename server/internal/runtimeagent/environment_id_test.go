package runtimeagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/oginit"
)

// og-init 的 write-files 接受环境 ID 文件，并覆盖成员改过的内容（plan-client-instance-environment §6.2）。
func TestEnvironmentIDFileWrittenByOgInit(t *testing.T) {
	home := t.TempDir()
	dst := filepath.Join(home, ".t3", "userdata", "environment-id")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o700))
	require.NoError(t, os.WriteFile(dst, []byte("member-edited\n"), 0o600))

	f := EnvironmentIDFile("ea59a095-3a71-56f1-bba3-3f5fb120672c")
	require.NoError(t, oginit.ValidateFiles([]oginit.File{f}))
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	require.NoError(t, err)
	defer func() { _ = input.Close() }()
	require.NoError(t, json.NewEncoder(input).Encode([]oginit.File{f}))
	_, err = input.Seek(0, 0)
	require.NoError(t, err)
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	os.Stdin = input
	require.NoError(t, oginit.WriteFilesFromStdin(home, filepath.Join(home, ".t3")))

	got, err := os.ReadFile(dst) //nolint:gosec // 测试临时目录
	require.NoError(t, err)
	require.Equal(t, "ea59a095-3a71-56f1-bba3-3f5fb120672c\n", string(got))
	info, err := os.Stat(dst)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
