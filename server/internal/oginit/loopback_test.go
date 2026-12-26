package oginit

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestT3LoopbackTransport(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := NewT3LoopbackClient(time.Second)
	defer client.CloseIdleConnections()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	for _, host := range []string{"127.0.0.1", "localhost", "LOCALHOST"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+net.JoinHostPort(host, strconv.Itoa(port))+"/redirect", nil)
		require.NoError(t, err)
		res, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		require.Equal(t, http.StatusTemporaryRedirect, res.StatusCode)
	}
	require.EqualValues(t, 3, requests.Load())
	for _, addr := range []string{"0.0.0.0:3773", "[::]:3773", "example.invalid:3773", "192.0.2.1:3773", "localhost.test:3773"} {
		conn, err := dialT3Loopback(t.Context(), "tcp", addr)
		require.Nil(t, conn)
		require.ErrorContains(t, err, "must be on loopback")
	}
}

func TestT3IPv6Loopback(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	t.Cleanup(func() { require.NoError(t, listener.Close()) })
	conn, err := dialT3Loopback(t.Context(), "tcp", listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}
