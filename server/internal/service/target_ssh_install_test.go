package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type sshInstallRecordingStore struct {
	Store
	db *sshInstallRecordingDB
}

func (s sshInstallRecordingStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(s.db))
}

type sshInstallRecordingDB struct {
	sqlc.DBTX
	t        *testing.T
	finished bool
}

func (db *sshInstallRecordingDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if err := ctx.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	if strings.Contains(query, "name: FinishSSHInstall") {
		db.finished = true
		if args[0] != "failed" {
			db.t.Errorf("finish status = %v, want failed", args[0])
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > sshInstallFinishTimeout {
			db.t.Error("finish context must have a bounded deadline")
		}
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestRunSSHInstallRecordsCanceledDial(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db := &sshInstallRecordingDB{t: t}
	svc := &TargetService{
		store: sshInstallRecordingStore{db: db},
		sshDial: func(context.Context, string, *ssh.ClientConfig) (*ssh.Client, error) {
			cancel()
			return nil, context.Canceled
		},
	}
	svc.runSSHInstall(ctx, sqlc.TargetSshInstall{ID: "ssi_test", TenantID: "tnt_test"}, SSHInstallInput{}, "ogn_test", "ssh")
	if !db.finished {
		t.Fatal("canceled installation did not record its failure and clear temporary credentials")
	}
}

type stalledSSHSessionConn struct {
	ssh.Conn
	opened chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (c *stalledSSHSessionConn) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	close(c.opened)
	<-c.closed
	return nil, nil, net.ErrClosed
}

func (c *stalledSSHSessionConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *stalledSSHSessionConn) Wait() error {
	<-c.closed
	return net.ErrClosed
}

func TestRunSSHInstallCancelsStalledSessionOpen(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := &stalledSSHSessionConn{opened: make(chan struct{}), closed: make(chan struct{})}
	defer func() { _ = conn.Close() }()
	channels := make(chan ssh.NewChannel)
	requests := make(chan *ssh.Request)
	close(channels)
	close(requests)
	client := ssh.NewClient(conn, channels, requests)
	db := &sshInstallRecordingDB{t: t}
	svc := &TargetService{
		store: sshInstallRecordingStore{db: db},
		sshDial: func(context.Context, string, *ssh.ClientConfig) (*ssh.Client, error) {
			return client, nil
		},
	}
	done := make(chan struct{})
	go func() {
		svc.runSSHInstall(ctx, sqlc.TargetSshInstall{ID: "ssi_test", TenantID: "tnt_test"}, SSHInstallInput{}, "ogn_test", "ssh")
		close(done)
	}()
	select {
	case <-conn.opened:
	case <-time.After(time.Second):
		t.Fatal("installation did not try opening an SSH session")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SSH session open ignored cancellation")
	}
	if !db.finished {
		t.Fatal("canceled installation did not record its failure")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("test did not cancel the installation context")
	}
}

func TestLockedBufferKeepsDiagnosticTail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size int
	}{
		{name: "single large write", size: 4 * sshInstallOutputMB},
		{name: "rolling writes", size: 97},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out lockedBuffer
			chunk := []byte(strings.Repeat("x", tc.size))
			for written := 0; written < 4*sshInstallOutputMB; written += len(chunk) {
				n, err := out.Write(chunk)
				if err != nil || n != len(chunk) {
					t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(chunk))
				}
				if got := len(out.String()); got > sshInstallOutputMB {
					t.Fatalf("retained output = %d bytes, limit = %d", got, sshInstallOutputMB)
				}
			}
			const diagnostic = "\ninstallation failed: disk full\n"
			out.WriteString(diagnostic)
			want := strings.Repeat("x", sshInstallOutputMB-len(diagnostic)) + diagnostic
			if out.String() != want {
				t.Fatal("output did not preserve the most recent diagnostic tail")
			}
		})
	}
}

func TestLockedBufferRedactsBeforeTruncation(t *testing.T) {
	t.Parallel()
	const token = "ogn_test_00000000000000000000"
	for _, tc := range []struct {
		name   string
		suffix int
	}{
		{name: "token retained", suffix: 100},
		{name: "truncation inside token", suffix: sshInstallOutputMB - len(token)/2},
		{name: "token discarded", suffix: sshInstallOutputMB},
	} {
		for split := 1; split < len(token); split++ {
			t.Run(fmt.Sprintf("%s/split_%d", tc.name, split), func(t *testing.T) {
				out := lockedBuffer{token: token}
				prefix := strings.Repeat("x", 2*sshInstallOutputMB)
				suffix := strings.Repeat("y", tc.suffix)
				out.WriteString(prefix + token[:split])
				before := out.String()
				if before != strings.Repeat("x", sshInstallOutputMB-len("[token]"))+"[token]" {
					t.Fatal("snapshot exposed an incomplete token prefix")
				}
				out.WriteString(token[split:] + suffix)
				want := prefix + "[token]" + suffix
				want = want[len(want)-sshInstallOutputMB:]
				if out.String() != want {
					t.Fatal("output differs from redacting the complete stream before truncation")
				}
			})
		}
	}
}

func TestLockedBufferRedactionAcrossInternalChunks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		token     string
		input     string
		writeSize int
	}{
		{name: "internal chunk boundary", token: "ogn_secret", input: strings.Repeat("x", sshInstallOutputMB-3) + "ogn_secret"},
		{name: "repeated tokens", token: "ogn_secret", input: strings.Repeat("ogn_secret", 4*sshInstallOutputMB)},
		{name: "overlapping prefixes", token: "ababac", input: "ababababac!", writeSize: 1},
		{name: "prefix followed by mismatch", token: "ogn_secret", input: "ogn_separate!", writeSize: 1},
		{name: "empty token", input: "ordinary output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := lockedBuffer{token: tc.token}
			size := tc.writeSize
			if size == 0 {
				size = len(tc.input)
			}
			for offset := 0; offset < len(tc.input); offset += size {
				out.WriteString(tc.input[offset:min(offset+size, len(tc.input))])
			}
			want := tc.input
			if tc.token != "" {
				want = strings.ReplaceAll(want, tc.token, "[token]")
			}
			if len(want) > sshInstallOutputMB {
				want = want[len(want)-sshInstallOutputMB:]
			}
			if out.String() != want {
				t.Fatal("streaming redaction changed the diagnostic tail")
			}
			if out.buf.Cap() > 2*sshInstallOutputMB {
				t.Fatalf("buffer capacity = %d, want at most %d", out.buf.Cap(), 2*sshInstallOutputMB)
			}
		})
	}
}

func TestLockedBufferConcurrentWritesAndSnapshots(t *testing.T) {
	t.Parallel()
	const token = "ogn_test_00000000000000000000"
	out := lockedBuffer{token: token}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for range 1000 {
				out.WriteString("output " + token + "\n")
			}
		})
	}
	wg.Go(func() {
		for range 1000 {
			text := out.String()
			if len(text) > sshInstallOutputMB || strings.Contains(text, token) {
				t.Error("concurrent snapshot exceeded the limit or exposed a token")
				return
			}
		}
	})
	wg.Wait()
	want := strings.Repeat("output [token]\n", 2000)
	want = want[len(want)-sshInstallOutputMB:]
	if out.String() != want {
		t.Fatal("concurrent writes lost or changed the diagnostic tail")
	}
}
