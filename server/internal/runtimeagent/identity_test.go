package runtimeagent

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestIdentityRenewsThroughTheCredentialEndpoint(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("Test CA", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instanceID := ids.New(ids.Instance)
	key, csr, _ := pki.NewKeyAndCSR(instanceID)
	leaf, err := ca.SignInstance(csr, instanceID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	id := &Identity{dir: t.TempDir(), CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	if err := writeIdentity(id.dir, id.crt, ca.Certificate()); err != nil {
		t.Fatal(err)
	}
	var presented string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented = r.TLS.PeerCertificates[0].SerialNumber.Text(16)
		body, _ := io.ReadAll(r.Body)
		cert, err := ca.SignInstance(body, instanceID, 2*time.Hour)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(cert.Raw)
	}))
	serverCert, _ := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool()}
	srv.StartTLS()
	defer srv.Close()

	client, err := id.CredentialClient("credentials.test", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := id.renew(context.Background(), client, strings.TrimPrefix(srv.URL, "https://")); err != nil {
		t.Fatal(err)
	}
	renewed, _ := id.Certificate()
	if presented != leaf.SerialNumber.Text(16) || renewed.Leaf.SerialNumber.Cmp(leaf.SerialNumber) == 0 {
		t.Fatalf("renewal presented %s, got serial %s", presented, renewed.Leaf.SerialNumber.Text(16))
	}
	if loaded, err := loadIdentity(id.dir, instanceID, ""); err != nil || loaded.crt.Leaf.SerialNumber.Cmp(renewed.Leaf.SerialNumber) != 0 {
		t.Fatalf("reload after renewal: %v", err)
	}
	if _, err := loadIdentity(id.dir, instanceID, strings.Repeat("0", 64)); err == nil {
		t.Fatalf("loadIdentity must reject mismatched CA fingerprint")
	}
	if err := id.renew(context.Background(), client, strings.TrimPrefix(srv.URL, "https://")); err != nil || presented != renewed.Leaf.SerialNumber.Text(16) {
		t.Fatalf("second renewal presented %s: %v", presented, err)
	}
}

func TestDialViaProxyCancellation(t *testing.T) {
	for _, complete := range []bool{false, true} {
		name := "pending handshake"
		if complete {
			name = "completed handshake"
		}
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			requested := make(chan error, 1)
			accepted := make(chan net.Conn, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					requested <- err
					return
				}
				accepted <- conn
				defer func() { _ = conn.Close() }()
				reader := bufio.NewReader(conn)
				req, err := http.ReadRequest(reader)
				if err != nil {
					requested <- err
					return
				}
				_ = req.Body.Close()
				requested <- nil
				if complete {
					_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\nContent-Length: 0\r\n\r\n")
					_, _ = io.Copy(conn, reader)
				} else {
					_, _ = io.Copy(io.Discard, reader)
				}
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type result struct {
				conn net.Conn
				err  error
			}
			done := make(chan result, 1)
			go func() {
				conn, err := dialViaProxy(ctx, listener.Addr().String(), "example.com:443")
				done <- result{conn: conn, err: err}
			}()
			select {
			case err := <-requested:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("proxy did not receive CONNECT")
			}
			upstream := <-accepted
			defer func() { _ = upstream.Close() }()
			if !complete {
				cancel()
			}
			select {
			case got := <-done:
				if !complete {
					if got.conn != nil {
						_ = got.conn.Close()
					}
					if got.err == nil {
						t.Fatal("canceled CONNECT unexpectedly succeeded")
					}
					if errors.Is(got.err, errEgressRefused) {
						t.Fatalf("canceled CONNECT must not be classified as errEgressRefused: %v", got.err)
					}
					return
				}
				if got.err != nil {
					t.Fatal(got.err)
				}
				defer func() { _ = got.conn.Close() }()
				cancel()
				if err := got.conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(got.conn, "ping"); err != nil {
					t.Fatal(err)
				}
				var echo [4]byte
				if _, err := io.ReadFull(got.conn, echo[:]); err != nil || string(echo[:]) != "ping" {
					t.Fatalf("dial cancellation closed the completed tunnel: %q, %v", echo, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("CONNECT did not return promptly")
			}
		})
	}
}

func TestDialViaProxyClassifiesHandshakeDropsAnd403AsEgressRefused(t *testing.T) {
	cases := []struct {
		name      string
		respond   func(conn net.Conn)
		wantCause error
	}{
		{
			name: "403 forbidden",
			respond: func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err == nil {
					_ = req.Body.Close()
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
			},
		},
		{
			name: "eof before response",
			respond: func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err == nil {
					_ = req.Body.Close()
				}
			},
			wantCause: io.ErrUnexpectedEOF,
		},
		{
			name: "tcp reset during handshake",
			respond: func(conn net.Conn) {
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err == nil {
					_ = req.Body.Close()
				}
				if tc, ok := conn.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
				_ = conn.Close()
			},
			wantCause: syscall.ECONNRESET,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()

			done := make(chan struct{})
			go func() {
				defer close(done)
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				tc.respond(conn)
			}()

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			conn, err := dialViaProxy(ctx, ln.Addr().String(), "storage.example.com:443")
			if conn != nil {
				_ = conn.Close()
			}
			<-done

			if !errors.Is(err, errEgressRefused) {
				t.Fatalf("dialViaProxy error = %v, want errors.Is(err, errEgressRefused)", err)
			}
			if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
				t.Fatalf("dialViaProxy error = %v, want underlying %v", err, tc.wantCause)
			}
		})
	}
	if !isConnectHandshakeRefusal(io.EOF) || !isConnectHandshakeRefusal(io.ErrUnexpectedEOF) || !isConnectHandshakeRefusal(syscall.ECONNRESET) {
		t.Fatal("isConnectHandshakeRefusal must match EOF, ErrUnexpectedEOF, and ECONNRESET")
	}
	if isConnectHandshakeRefusal(context.Canceled) || isConnectHandshakeRefusal(net.ErrClosed) {
		t.Fatal("isConnectHandshakeRefusal must not match cancellation or local close errors")
	}
}
