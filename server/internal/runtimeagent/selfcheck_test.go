package runtimeagent

import (
	"context"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSelfCheckPlatformOnlyAndClient(t *testing.T) {
	h := start(t)
	pc, nc := h.platformCert(t), h.nodeCert(t)
	require.Equal(t, http.StatusForbidden, do(t, h.http(&nc), http.MethodGet, "https://"+h.ctl+"/v1/selfcheck", nil))
	c := &Client{Cert: pc, Dial: func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", h.ctl) }}
	checks, err := c.SelfCheck(context.Background())
	require.NoError(t, err)
	require.Equal(t, []Check{{Name: "t3", Status: "pass", Detail: "1.0.0"}}, checks)
	h.init.mu.Lock()
	defer h.init.mu.Unlock()
	require.Equal(t, "selfcheck", h.init.reqs[len(h.init.reqs)-1].Op)
}

func TestLogsPlatformOnlyAndClient(t *testing.T) {
	h := start(t)
	pc, nc := h.platformCert(t), h.nodeCert(t)
	require.Equal(t, http.StatusForbidden, do(t, h.http(&nc), http.MethodGet, "https://"+h.ctl+"/v1/logs", nil))
	require.Equal(t, http.StatusBadRequest, do(t, h.http(&pc), http.MethodGet, "https://"+h.ctl+"/v1/logs?tail=0", nil))
	c := &Client{Cert: pc, Dial: func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", h.ctl) }}
	logs, err := c.Logs(context.Background(), 200)
	require.NoError(t, err)
	require.Equal(t, LogTail{Lines: []string{"line 200"}, Truncated: true}, logs)
	h.init.mu.Lock()
	defer h.init.mu.Unlock()
	last := h.init.reqs[len(h.init.reqs)-1]
	require.Equal(t, "logs", last.Op)
	require.Equal(t, 200, last.Tail)
}
