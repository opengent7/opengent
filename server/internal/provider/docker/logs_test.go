package docker

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestEgressLogsCloseReleasesDockerStream(t *testing.T) {
	closed := make(chan struct{})
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(closed)
		w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
			return
		}
		<-r.Context().Done()
	}), Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, err := p.EgressLogs(ctx, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the returned reader did not close the Docker stream")
	}
}

func TestDialRejectsOverflowingPort(t *testing.T) {
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("invalid port must be rejected before accessing Docker")
		w.WriteHeader(http.StatusInternalServerError)
	}), Options{})
	for _, port := range []uint32{65536, 65536 + 443, 1<<32 - 1} {
		if conn, err := p.Dial(context.Background(), "ins_test", port); conn != nil || err == nil {
			t.Fatalf("Dial(%d) = %v, %v; want no connection and a validation error", port, conn, err)
		}
	}
}
