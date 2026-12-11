package app

import (
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
)

var quietLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestServeGRPCReportsUnexpectedExit(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop, errc := gatewayapp.ServeGRPC(grpc.NewServer(), lis, "test", quietLogger)
	defer stop()
	_ = lis.Close()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("expected an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("unexpected Serve exit was not reported")
	}
}

func TestServeGRPCStopIsNotAnError(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop, errc := gatewayapp.ServeGRPC(grpc.NewServer(), lis, "test", quietLogger)
	time.Sleep(20 * time.Millisecond)
	stop()
	select {
	case err := <-errc:
		t.Fatalf("graceful stop must not be reported as a failure: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestServeGRPCStopIsBoundedWithOpenStreams(t *testing.T) {
	old := gatewayapp.GRPCStopGrace
	gatewayapp.GRPCStopGrace = 50 * time.Millisecond
	t.Cleanup(func() { gatewayapp.GRPCStopGrace = old })

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	healthpb.RegisterHealthServer(gs, health.NewServer())
	stop, _ := gatewayapp.ServeGRPC(gs, lis, "test", quietLogger)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	watch, err := healthpb.NewHealthClient(conn).Watch(t.Context(), &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := watch.Recv(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(gatewayapp.GRPCStopGrace + 5*time.Second):
		t.Fatal("stop blocked on an open stream")
	}
}
