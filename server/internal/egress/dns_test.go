package egress

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestDNSServerServeTCPStopsActiveConnections(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stop    func(context.CancelFunc, net.Listener)
		wantErr bool
	}{
		{name: "context cancellation", stop: func(cancel context.CancelFunc, _ net.Listener) { cancel() }},
		{
			name: "listener failure", wantErr: true,
			stop: func(_ context.CancelFunc, l net.Listener) { _ = l.Close() },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lc net.ListenConfig
			l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Close() }()
			s := &DNSServer{
				Tables: testTables(t, loopback), ProxyIP: loopback, TTL: 30,
				Report: &recordingReporter{}, Now: func() time.Time { return now }, Logger: slog.Default(),
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.ServeTCP(ctx, l) }()

			var d net.Dialer
			conn, err := d.DialContext(t.Context(), "tcp", l.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			query := dnsQuery(t, "github.com.", dnsmessage.TypeA)
			frame := binary.BigEndian.AppendUint16(nil, uint16(len(query))) //nolint:gosec // 固定测试域名的请求小于 64 KiB。
			if _, err := conn.Write(append(frame, query...)); err != nil {
				t.Fatal(err)
			}
			var size [2]byte
			if _, err := io.ReadFull(conn, size[:]); err != nil {
				t.Fatal(err)
			}
			if _, err := io.CopyN(io.Discard, conn, int64(binary.BigEndian.Uint16(size[:]))); err != nil {
				t.Fatal(err)
			}

			tc.stop(cancel, l)
			select {
			case err := <-done:
				if (err != nil) != tc.wantErr {
					t.Fatalf("ServeTCP error = %v, want error %v", err, tc.wantErr)
				}
			case <-time.After(time.Second):
				t.Fatal("ServeTCP did not stop")
			}
			if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Read(size[:]); !errors.Is(err, io.EOF) {
				t.Fatalf("active DNS connection was not closed: %v", err)
			}
		})
	}
}
