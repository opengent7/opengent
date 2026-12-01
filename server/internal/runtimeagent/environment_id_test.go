package runtimeagent

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func descriptorClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return &Client{Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
}

func TestEnvironmentIDDescriptor(t *testing.T) {
	ctx := context.Background()
	ok := descriptorClient(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, EnvironmentDescriptorPath, r.URL.Path)
		_, _ = w.Write([]byte(`{"environmentId":"env-1","label":"x"}`))
	})
	id, err := ok.EnvironmentID(ctx)
	require.NoError(t, err)
	require.Equal(t, "env-1", id)

	// 不跟随重定向；错误不带实例返回的正文。
	followed := false
	redirect := descriptorClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != EnvironmentDescriptorPath {
			followed = true
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	_, err = redirect.EnvironmentID(ctx)
	var de *DescriptorError
	require.ErrorAs(t, err, &de)
	require.Equal(t, "status", de.Category)
	require.Equal(t, http.StatusFound, de.Status)
	require.False(t, followed)

	leaky := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "SECRET-BODY", http.StatusInternalServerError)
	})
	_, err = leaky.EnvironmentID(ctx)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "SECRET")

	invalid := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`SECRET-NOT-JSON`))
	})
	_, err = invalid.EnvironmentID(ctx)
	require.ErrorAs(t, err, &de)
	require.Equal(t, "invalid_descriptor", de.Category)
	require.NotContains(t, err.Error(), "SECRET")

	for _, body := range []string{
		`{"environmentId":"env-1"} trailing`,
		`{"environmentId":"env-1"}{"environmentId":"env-2"}`,
		`{"environmentId":"env-1","pad":"` + strings.Repeat("x", 64<<10) + `"}`,
	} {
		c := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		_, err = c.EnvironmentID(ctx)
		require.ErrorAs(t, err, &de)
		require.Equal(t, "invalid_descriptor", de.Category)
	}
	ws := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{\"environmentId\":\"env-1\"}\n"))
	})
	id, err = ws.EnvironmentID(ctx)
	require.NoError(t, err)
	require.Equal(t, "env-1", id)
}
