package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRunHealth(t *testing.T) {
	healthy := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		if !healthy {
			http.Error(w, "no connector session", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	if err := runHealth(context.Background(), addr, time.Second); err != nil {
		t.Fatalf("healthy relay: %v", err)
	}
	healthy = false
	if err := runHealth(context.Background(), addr, time.Second); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("unhealthy relay must fail with the status: %v", err)
	}
	srv.Close()
	if err := runHealth(context.Background(), addr, time.Second); err == nil {
		t.Fatal("unreachable metrics port must fail")
	}
}
