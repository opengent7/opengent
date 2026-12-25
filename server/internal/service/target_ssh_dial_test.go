package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/egress"
)

func TestDialSSHInterruptsSilentHandshake(t *testing.T) {
	for _, mode := range []string{"client_timeout", "context_deadline", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			accepted := make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				close(accepted)
				_, _ = io.Copy(io.Discard, conn)
			}()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cfg := &ssh.ClientConfig{User: "test", HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error {
				return errors.New("silent test peer must never complete host-key exchange")
			}}
			want := context.DeadlineExceeded
			switch mode {
			case "client_timeout":
				cfg.Timeout = 100 * time.Millisecond
			case "context_deadline":
				var deadlineCancel context.CancelFunc
				ctx, deadlineCancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer deadlineCancel()
			case "cancel":
				want = context.Canceled
			}
			result := make(chan error, 1)
			go func() {
				client, err := dialSSHWithOptions(ctx, listener.Addr().String(), cfg, sshDialOptions{})
				if client != nil {
					_ = client.Close()
				}
				result <- err
			}()
			select {
			case <-accepted:
			case <-time.After(2 * time.Second):
				t.Fatal("TCP connection was not accepted")
			}
			if mode == "cancel" {
				cancel()
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("dialSSH error = %v, want %v", err, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("silent SSH handshake ignored cancellation")
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("SSH socket remained open")
			}
		})
	}
}

func TestDialSSHSuccessDetachesHandshakeCancellation(t *testing.T) {
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &ssh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	done := make(chan error, 1)
	go func() {
		raw, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = raw.Close() }()
		conn, channels, requests, err := ssh.NewServerConn(raw, serverConfig)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = conn.Close() }()
		go func() {
			for channel := range channels {
				_ = channel.Reject(ssh.UnknownChannelType, "unused")
			}
		}()
		for req := range requests {
			if err := req.Reply(true, []byte("pong")); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	client, err := dialSSHWithOptions(ctx, listener.Addr().String(), &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: 150 * time.Millisecond}, sshDialOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	<-ctx.Done()
	result := make(chan error, 1)
	go func() {
		ok, body, err := client.SendRequest("ping", true, nil)
		if err == nil && (!ok || string(body) != "pong") {
			err = errors.New("unexpected ping reply")
		}
		result <- err
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("established client lost after handshake: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("established client request blocked")
	}
	_ = client.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("SSH server did not stop")
	}
}

func TestDialSSHWithOptionsBlockPrivate(t *testing.T) {
	cfg := &ssh.ClientConfig{
		User:            "test",
		HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
		Timeout:         time.Second,
	}
	_, err := dialSSHWithOptions(context.Background(), "10.255.255.1:22", cfg, sshDialOptions{
		blockLoopback: true,
		blockPrivate:  true,
	})
	if !errors.Is(err, egress.ErrForbiddenDestination) {
		t.Fatalf("dialSSHWithOptions(blockPrivate=true) err = %v, want ErrForbiddenDestination", err)
	}
}
