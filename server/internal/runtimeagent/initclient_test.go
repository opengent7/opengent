package runtimeagent

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

func TestSocketInitCancellationInterruptsPendingIO(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(context.Context, *SocketInit) error
	}{
		{
			name: "request",
			call: func(ctx context.Context, client *SocketInit) error {
				_, err := client.Do(ctx, oginit.Request{Op: oginit.OpStatus})
				return err
			},
		},
		{
			name: "pack",
			call: func(ctx context.Context, client *SocketInit) error {
				return client.PackVolumes(ctx, io.Discard, 1)
			},
		},
		{
			name: "unpack",
			call: func(ctx context.Context, client *SocketInit) error {
				return client.UnpackVolumes(ctx, strings.NewReader("snapshot"), 1)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// macOS 的 Unix socket 路径上限较短，不能使用较长的测试名作为目录名。
			dir, err := os.MkdirTemp("/tmp", "og-init-test-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.RemoveAll(dir) }()
			path := filepath.Join(dir, "init.sock")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			requested := make(chan error, 1)
			release := make(chan struct{})
			defer close(release)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					requested <- err
					return
				}
				defer func() { _ = conn.Close() }()
				var req oginit.Request
				requested <- json.NewDecoder(conn).Decode(&req)
				<-release
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tc.call(ctx, &SocketInit{Path: path}) }()
			select {
			case err := <-requested:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("og-init did not receive the request")
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("canceled operation unexpectedly succeeded")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("cancellation did not interrupt the pending socket operation")
			}
		})
	}
}
