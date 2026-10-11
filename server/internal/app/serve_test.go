package app

import (
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
)

var quietLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestServeGRPCReportsUnexpectedExit(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop, errc := serveGRPC(grpc.NewServer(), lis, "test", quietLogger)
	defer stop()
	_ = lis.Close() // 监听被意外关闭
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
	stop, errc := serveGRPC(grpc.NewServer(), lis, "test", quietLogger)
	time.Sleep(50 * time.Millisecond)
	stop()
	select {
	case err := <-errc:
		t.Fatalf("graceful stop must not be reported as a failure: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}
