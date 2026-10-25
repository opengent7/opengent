package service

import (
	"context"
	"errors"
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
