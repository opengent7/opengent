package runtimeagent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClientUsesCallerContext(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))
	defer server.Close()
	defer close(release)

	client := &Client{
		Dial: func(ctx context.Context) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
		},
		Cert: server.TLS.Certificates[0],
	}
	if timeout := client.http().Timeout; timeout != 0 {
		t.Fatalf("client must rely on the caller context, got an internal timeout of %s", timeout)
	}
	if tr, ok := client.http().Transport.(*http.Transport); !ok || tr.ResponseHeaderTimeout != 0 {
		t.Fatalf("client transport must not set global ResponseHeaderTimeout, got %v", tr.ResponseHeaderTimeout)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.PutCapabilities(ctx, Capabilities{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request did not reach the server in time")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("PutCapabilities must stop when the caller cancels, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("PutCapabilities did not stop when the caller canceled")
	}
}

func TestPutConfigMapsStaleConflict(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime configuration"})
	}))
	defer server.Close()
	client := &Client{
		Dial: func(ctx context.Context) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
		},
		Cert: server.TLS.Certificates[0],
	}
	err := client.PutConfig(context.Background(), ConfigRequest{})
	if !errors.Is(err, ErrStaleConfiguration) {
		t.Fatalf("stale config conflict must be recognizable, got %v", err)
	}
}

func TestPutConfigWithResultAccepts200TimingsAndLegacy204(t *testing.T) {
	ms := func(v int64) *int64 { return &v }
	t.Run("200 with timings", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, SyncResult{
				Timings: &ConfigureTimings{ACPInstallMS: ms(12), ScrubMS: ms(0), TotalMS: ms(25)},
			})
		}))
		defer server.Close()
		client := &Client{
			Dial: func(ctx context.Context) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
			},
			Cert: server.TLS.Certificates[0],
		}
		res, err := client.PutConfigWithResult(context.Background(), ConfigRequest{})
		if err != nil {
			t.Fatalf("PutConfigWithResult: %v", err)
		}
		if res.Timings == nil || res.Timings.ACPInstallMS == nil || *res.Timings.ACPInstallMS != 12 ||
			res.Timings.ScrubMS == nil || *res.Timings.ScrubMS != 0 ||
			res.Timings.TotalMS == nil || *res.Timings.TotalMS != 25 ||
			res.Timings.CLIOverrideMS != nil {
			t.Fatalf("unexpected timings: %+v", res.Timings)
		}
	})
	t.Run("legacy 204", func(t *testing.T) {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		client := &Client{
			Dial: func(ctx context.Context) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
			},
			Cert: server.TLS.Certificates[0],
		}
		res, err := client.PutConfigWithResult(context.Background(), ConfigRequest{})
		if err != nil {
			t.Fatalf("PutConfigWithResult legacy 204: %v", err)
		}
		if res.Timings != nil {
			t.Fatalf("expected nil timings for 204, got %+v", res.Timings)
		}
	})
}
