package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type heartbeatTestClock struct{ now time.Time }

func (c heartbeatTestClock) Now() time.Time { return c.now }

type panicHeartbeatStore struct {
	txCalls    atomic.Int64
	queryCalls atomic.Int64
}

func (s *panicHeartbeatStore) Queries() *sqlc.Queries {
	s.queryCalls.Add(1)
	panic("unexpected Queries() call on heartbeat path")
}

func (s *panicHeartbeatStore) WithTx(_ context.Context, _ func(q *sqlc.Queries) error) error {
	s.txCalls.Add(1)
	panic("unexpected WithTx() call on heartbeat path")
}

func (s *panicHeartbeatStore) WithScope(_ context.Context, _ store.Scope, _ func(q *sqlc.Queries) error) error {
	s.txCalls.Add(1)
	panic("unexpected WithScope() call on heartbeat path")
}

func (s *panicHeartbeatStore) WithScopeTx(_ context.Context, _ store.Scope, _ func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txCalls.Add(1)
	panic("unexpected WithScopeTx() call on heartbeat path")
}

type inInstanceMessageCtxKey struct{}

type heartbeatTestDB struct {
	mu                 sync.Mutex
	instances          map[string]*sqlc.GetInstanceTunnelIdentityRow
	identityErr        error
	rttDelay           time.Duration
	rtts               atomic.Int64
	queries            atomic.Int64
	instanceMsgQueries atomic.Int64
}

func (db *heartbeatTestDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (db *heartbeatTestDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	db.queries.Add(1)
	if ctx.Value(inInstanceMessageCtxKey{}) != nil {
		db.instanceMsgQueries.Add(1)
	}
	db.rtts.Add(1)
	if db.rttDelay > 0 {
		time.Sleep(db.rttDelay)
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if !strings.Contains(query, "-- name: ListInstanceTunnelIdentitiesByIDs ") {
		return nil, errors.New("unexpected query: " + query)
	}
	if db.identityErr != nil {
		return nil, db.identityErr
	}
	idsArg := args[0].([]string)
	rows := make([]sqlc.ListInstanceTunnelIdentitiesByIDsRow, 0, len(idsArg))
	for _, id := range idsArg {
		if inst, ok := db.instances[id]; ok {
			rows = append(rows, sqlc.ListInstanceTunnelIdentitiesByIDsRow{
				ID:                 inst.ID,
				TargetID:           inst.TargetID,
				NodeID:             inst.NodeID,
				State:              inst.State,
				DataGeneration:     inst.DataGeneration,
				TunnelCertSerial:   inst.TunnelCertSerial,
				TunnelCertV1Serial: inst.TunnelCertV1Serial,
			})
		}
	}
	return &tunnelIdentityBatchRows{rows: rows, idx: -1}, nil
}

func (db *heartbeatTestDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	db.queries.Add(1)
	if ctx.Value(inInstanceMessageCtxKey{}) != nil {
		db.instanceMsgQueries.Add(1)
	}
	db.rtts.Add(1)
	if db.rttDelay > 0 {
		time.Sleep(db.rttDelay)
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: GetInstanceTunnelIdentity "):
		if db.identityErr != nil {
			return heartbeatFuncRow{err: db.identityErr}
		}
		instID := args[0].(string)
		inst, ok := db.instances[instID]
		if !ok {
			return heartbeatFuncRow{err: pgx.ErrNoRows}
		}
		cp := *inst
		return heartbeatFuncRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*pgtype.Text) = cp.TargetID
			*dest[3].(*pgtype.Text) = cp.NodeID
			*dest[4].(*string) = cp.State
			*dest[5].(*int32) = cp.DataGeneration
			*dest[6].(*string) = cp.TunnelCertSerial
			*dest[7].(*string) = cp.TunnelCertV1Serial
			*dest[8].(*pgtype.Text) = cp.ActiveMigrationID
			return nil
		}}
	case strings.Contains(query, "-- name: LockInstanceTunnelIdentity "):
		if db.identityErr != nil {
			return heartbeatFuncRow{err: db.identityErr}
		}
		instID := args[0].(string)
		inst, ok := db.instances[instID]
		if !ok {
			return heartbeatFuncRow{err: pgx.ErrNoRows}
		}
		cp := *inst
		return heartbeatFuncRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*pgtype.Text) = cp.TargetID
			*dest[3].(*pgtype.Text) = cp.NodeID
			*dest[4].(*string) = cp.State
			*dest[5].(*int32) = cp.DataGeneration
			*dest[6].(*string) = ""
			*dest[7].(*bool) = false
			*dest[8].(*bool) = false
			*dest[9].(*string) = cp.TunnelCertSerial
			*dest[10].(*string) = cp.TunnelCertV1Serial
			*dest[11].(*pgtype.Text) = cp.ActiveMigrationID
			*dest[12].(*pgtype.Int4) = pgtype.Int4{}
			*dest[13].(*bool) = false
			*dest[14].(*pgtype.Timestamptz) = pgtype.Timestamptz{}
			return nil
		}}
	default:
		return heartbeatFuncRow{err: errors.New("unexpected queryrow: " + query)}
	}
}

type heartbeatFuncRow struct {
	err  error
	scan func(dest ...any) error
}

func (r heartbeatFuncRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return r.scan(dest...)
}

type heartbeatTestStore struct {
	db             *heartbeatTestDB
	rttDelay       time.Duration
	txs            atomic.Int64
	instanceMsgTxs atomic.Int64
	rtts           atomic.Int64
}

func (s *heartbeatTestStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *heartbeatTestStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *heartbeatTestStore) WithScope(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	if ctx.Value(inInstanceMessageCtxKey{}) != nil {
		s.instanceMsgTxs.Add(1)
	}
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	if err := fn(sqlc.New(s.db)); err != nil {
		return err
	}
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	return nil
}

func (s *heartbeatTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.txs.Add(1)
	return fn(sqlc.New(s.db), nil)
}

func (s *heartbeatTestStore) totalRTTs() int64 {
	return s.rtts.Load() + s.db.rtts.Load()
}

type heartbeatTestStream struct {
	grpc.ServerStream
	ctx       context.Context
	recvCh    chan *tunnelv1.AgentMessage
	sentCh    chan *tunnelv1.ControlMessage
	closed    chan struct{}
	closeOnce sync.Once
}

func newHeartbeatTestStream(ctx context.Context) *heartbeatTestStream {
	return &heartbeatTestStream{
		ctx:    ctx,
		recvCh: make(chan *tunnelv1.AgentMessage, 32),
		sentCh: make(chan *tunnelv1.ControlMessage, 32),
		closed: make(chan struct{}),
	}
}

func (s *heartbeatTestStream) Context() context.Context { return s.ctx }

func (s *heartbeatTestStream) close() {
	s.closeOnce.Do(func() { close(s.closed) })
}

func (s *heartbeatTestStream) Recv() (*tunnelv1.AgentMessage, error) {
	select {
	case msg, ok := <-s.recvCh:
		if !ok {
			return nil, io.EOF
		}
		return msg, nil
	case <-s.closed:
		return nil, io.EOF
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func (s *heartbeatTestStream) Send(msg *tunnelv1.ControlMessage) error {
	select {
	case s.sentCh <- msg:
		return nil
	case <-s.closed:
		return io.ErrClosedPipe
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

func (s *heartbeatTestStream) push(msg *tunnelv1.AgentMessage) bool {
	select {
	case s.recvCh <- msg:
		return true
	case <-s.closed:
		return false
	case <-s.ctx.Done():
		return false
	}
}

func instancePeerContext(ctx context.Context, instanceID string, serial int64) context.Context {
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		URIs:         []*url.URL{pki.InstanceURI(instanceID)},
	}
	leaf.Subject.CommonName = instanceID
	return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{leaf}},
	}}})
}

func nodePeerContext(ctx context.Context, nodeID string, serial int64) context.Context {
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		URIs:         []*url.URL{pki.NodeURI(nodeID)},
	}
	leaf.Subject.CommonName = nodeID
	return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
		VerifiedChains: [][]*x509.Certificate{{leaf}},
	}}})
}

type observingInstanceTunnelService struct {
	*InstanceTunnelService
	readyCh          chan string
	validateCh       chan error
	msgCh            chan *tunnelv1.AgentMessage
	validateCalls    atomic.Int64
	heartbeatHandled atomic.Int64
}

func (o *observingInstanceTunnelService) InstanceReady(ctx context.Context, instanceID string) {
	o.InstanceTunnelService.InstanceReady(ctx, instanceID)
	select {
	case o.readyCh <- instanceID:
	default:
	}
}

func (o *observingInstanceTunnelService) ValidateInstanceTunnel(ctx context.Context, instanceID, serial string) error {
	o.validateCalls.Add(1)
	err := o.InstanceTunnelService.ValidateInstanceTunnel(ctx, instanceID, serial)
	select {
	case o.validateCh <- err:
	default:
	}
	return err
}

func (o *observingInstanceTunnelService) ValidateInstanceTunnelWithBinding(ctx context.Context, instanceID, serial, bindingClaim string) error {
	o.validateCalls.Add(1)
	err := o.InstanceTunnelService.ValidateInstanceTunnelWithBinding(ctx, instanceID, serial, bindingClaim)
	select {
	case o.validateCh <- err:
	default:
	}
	return err
}

func (o *observingInstanceTunnelService) ValidateInstanceTunnels(ctx context.Context, checks []tunnel.InstanceTunnelCheck) (map[tunnel.InstanceTunnelCheck]bool, error) {
	o.validateCalls.Add(1)
	res, err := o.InstanceTunnelService.ValidateInstanceTunnels(ctx, checks)
	reportErr := err
	if reportErr == nil {
		for _, c := range checks {
			if !res[c] {
				reportErr = errInstanceTunnelClosed
				break
			}
		}
	}
	select {
	case o.validateCh <- reportErr:
	default:
	}
	return res, err
}

func (o *observingInstanceTunnelService) InstanceMessage(ctx context.Context, instanceID string, msg *tunnelv1.AgentMessage) error {
	taggedCtx := context.WithValue(ctx, inInstanceMessageCtxKey{}, true)
	err := o.InstanceTunnelService.InstanceMessage(taggedCtx, instanceID, msg)
	if msg.GetHeartbeat() != nil {
		o.heartbeatHandled.Add(1)
	}
	select {
	case o.msgCh <- msg:
	default:
	}
	return err
}

func TestInstanceTunnelHeartbeatMessagePerformsZeroDBCalls(t *testing.T) {
	st := &panicHeartbeatStore{}
	svc := NewInstanceTunnelService(
		st,
		heartbeatTestClock{now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)},
		InstallInfo{},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)

	msg := &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}},
	}
	if err := svc.InstanceMessage(context.Background(), "ins_hb_1", msg); err != nil {
		t.Fatalf("InstanceMessage(heartbeat) returned error: %v", err)
	}
	if got := st.txCalls.Load(); got != 0 {
		t.Fatalf("tx calls = %d, want 0", got)
	}
	if got := st.queryCalls.Load(); got != 0 {
		t.Fatalf("query calls = %d, want 0", got)
	}
}

func TestInstanceTunnelNonHeartbeatMessageLogsDebugAndZeroDBCalls(t *testing.T) {
	st := &panicHeartbeatStore{}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := NewInstanceTunnelService(
		st,
		heartbeatTestClock{now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)},
		InstallInfo{},
		logger,
	)

	msg := &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Status{
			Status: &tunnelv1.InstanceStatus{InstanceId: "ins_nonhb_1", State: "running"},
		},
	}
	if err := svc.InstanceMessage(context.Background(), "ins_nonhb_1", msg); err != nil {
		t.Fatalf("InstanceMessage(status) returned error: %v", err)
	}
	if got := st.txCalls.Load(); got != 0 {
		t.Fatalf("tx calls = %d, want 0", got)
	}
	if got := st.queryCalls.Load(); got != 0 {
		t.Fatalf("query calls = %d, want 0", got)
	}
	logged := logBuf.String()
	for _, want := range []string{
		"level=DEBUG",
		"instance tunnel message",
		"instance_id=ins_nonhb_1",
		"type=*tunnelv1.AgentMessage_Status",
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("debug log %q missing %q", logged, want)
		}
	}
}

func drainValidationEvents(ch <-chan error) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func waitReadyAndInitialHeartbeat(
	t *testing.T,
	stream *heartbeatTestStream,
	obs *observingInstanceTunnelService,
	connectErr <-chan error,
) {
	t.Helper()
	select {
	case <-obs.readyCh:
	case err := <-connectErr:
		t.Fatalf("Connect exited before InstanceReady: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for InstanceReady")
	}

	if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}) {
		t.Fatal("stream closed before initial heartbeat")
	}
	select {
	case msg := <-obs.msgCh:
		if msg.GetHeartbeat() == nil {
			t.Fatalf("expected initial heartbeat message, got %T", msg.GetPayload())
		}
	case err := <-connectErr:
		t.Fatalf("Connect exited before initial heartbeat delivery: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial heartbeat delivery")
	}
	drainValidationEvents(obs.validateCh)
}

func startInstanceHubSession(
	t *testing.T,
	hub *tunnel.Hub,
	instanceID string,
	serial int64,
) (*heartbeatTestStream, <-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	stream := newHeartbeatTestStream(instancePeerContext(ctx, instanceID, serial))
	connectErr := make(chan error, 1)
	go func() {
		err := hub.Connect(stream)
		stream.close()
		connectErr <- err
	}()
	if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{Hello: &tunnelv1.Hello{}}}) {
		t.Fatal("failed to send Hello")
	}
	select {
	case ack := <-stream.sentCh:
		if ack.GetHelloAck().GetNodeId() != instanceID {
			t.Fatalf("HelloAck node_id = %q, want %q", ack.GetHelloAck().GetNodeId(), instanceID)
		}
	case err := <-connectErr:
		t.Fatalf("Hub.Connect exited before HelloAck: %v", err)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for HelloAck: %v", ctx.Err())
	}
	return stream, connectErr, cancel
}

func TestInstanceTunnelHubIdleHeartbeatsZeroInstanceMessageDBCalls(t *testing.T) {
	t.Run("heartbeat_burst_hits_zero_db_transactions_and_queries", func(t *testing.T) {
		id := ids.New(ids.Instance)
		db := &heartbeatTestDB{
			instances: map[string]*sqlc.GetInstanceTunnelIdentityRow{
				id: {ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "1"},
			},
		}
		st := &heartbeatTestStore{db: db}
		svc := NewInstanceTunnelService(st, heartbeatTestClock{now: time.Now()}, InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		obs := &observingInstanceTunnelService{
			InstanceTunnelService: svc,
			readyCh:               make(chan string, 1),
			validateCh:            make(chan error, 128),
			msgCh:                 make(chan *tunnelv1.AgentMessage, 64),
		}
		hub := tunnel.NewHub(tunnel.HubConfig{
			Logger:    svc.logger,
			Instances: obs,
			Owners:    cache.NewMemory(),
			Self:      "hub-a",
			OwnerTTL:  30 * time.Second,
		})

		stream, connectErr, cancel := startInstanceHubSession(t, hub, id, 1)
		defer cancel()

		select {
		case <-obs.readyCh:
		case err := <-connectErr:
			t.Fatalf("Connect exited before InstanceReady: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for InstanceReady")
		}

		validateBefore := obs.validateCalls.Load()
		const heartbeats = 50
		for range heartbeats {
			if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}) {
				t.Fatal("stream closed while pushing heartbeats")
			}
			select {
			case <-obs.msgCh:
			case err := <-connectErr:
				t.Fatalf("Connect exited unexpectedly during heartbeats: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for heartbeat delivery")
			}
		}

		if got := obs.heartbeatHandled.Load(); got != heartbeats {
			t.Fatalf("heartbeats handled = %d, want %d", got, heartbeats)
		}
		if got := st.instanceMsgTxs.Load(); got != 0 {
			t.Fatalf("InstanceMessage DB transactions during %d idle heartbeats = %d, want 0", heartbeats, got)
		}
		if got := db.instanceMsgQueries.Load(); got != 0 {
			t.Fatalf("InstanceMessage DB queries during %d idle heartbeats = %d, want 0", heartbeats, got)
		}
		if validateDelta := obs.validateCalls.Load() - validateBefore; validateDelta >= heartbeats/5 {
			t.Fatalf("ValidateInstanceTunnel calls during %d heartbeats = %d, expected only background watcher ticks (<< %d)", heartbeats, validateDelta, heartbeats)
		}
		if !hub.Connected(id) {
			t.Fatal("healthy instance tunnel disconnected unexpectedly")
		}

		stream.close()
		select {
		case err := <-connectErr:
			if !errors.Is(err, io.EOF) {
				t.Fatalf("expected clean EOF on stream close, got %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Hub.Connect shutdown")
		}
	})

	t.Run("watchInstance_validates_while_instanceMessage_does_zero_db_calls", func(t *testing.T) {
		id := ids.New(ids.Instance)
		db := &heartbeatTestDB{
			instances: map[string]*sqlc.GetInstanceTunnelIdentityRow{
				id: {ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "1"},
			},
		}
		st := &heartbeatTestStore{db: db}
		svc := NewInstanceTunnelService(st, heartbeatTestClock{now: time.Now()}, InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		obs := &observingInstanceTunnelService{
			InstanceTunnelService: svc,
			readyCh:               make(chan string, 1),
			validateCh:            make(chan error, 128),
			msgCh:                 make(chan *tunnelv1.AgentMessage, 32),
		}
		hub := tunnel.NewHub(tunnel.HubConfig{
			Logger:    svc.logger,
			Instances: obs,
			Owners:    cache.NewMemory(),
			Self:      "hub-a",
			OwnerTTL:  300 * time.Millisecond,
		})

		stream, connectErr, cancel := startInstanceHubSession(t, hub, id, 1)
		defer cancel()

		select {
		case <-obs.readyCh:
		case err := <-connectErr:
			t.Fatalf("Connect exited before InstanceReady: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for InstanceReady")
		}
		drainValidationEvents(obs.validateCh)

		for range 5 {
			if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}) {
				t.Fatal("stream closed while pushing heartbeats")
			}
			select {
			case <-obs.msgCh:
			case err := <-connectErr:
				t.Fatalf("Connect exited unexpectedly: %v", err)
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for heartbeat")
			}
		}

		watchTicks := 0
		deadline := time.After(3 * time.Second)
		for watchTicks < 2 {
			select {
			case err := <-obs.validateCh:
				if err != nil {
					t.Fatalf("unexpected ValidateInstanceTunnel error while healthy: %v", err)
				}
				watchTicks++
			case err := <-connectErr:
				t.Fatalf("Connect exited unexpectedly: %v", err)
			case <-deadline:
				t.Fatalf("expected >= 2 post-ready watchInstance validations, got %d", watchTicks)
			}
		}

		if got := st.instanceMsgTxs.Load(); got != 0 {
			t.Fatalf("InstanceMessage DB tx count = %d, want 0", got)
		}
		if got := db.instanceMsgQueries.Load(); got != 0 {
			t.Fatalf("InstanceMessage DB query count = %d, want 0", got)
		}
		if !hub.Connected(id) {
			t.Fatal("healthy instance tunnel disconnected unexpectedly")
		}

		stream.close()
		select {
		case err := <-connectErr:
			if !errors.Is(err, io.EOF) {
				t.Fatalf("expected clean EOF, got %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Hub.Connect shutdown")
		}
	})
}

func TestInstanceTunnelHubIdleHeartbeatsDisconnectOnDeletionOrClosedState(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(db *heartbeatTestDB, id string)
	}{
		{
			name: "state_delete_pending",
			mutate: func(db *heartbeatTestDB, id string) {
				db.mu.Lock()
				db.instances[id].State = string(domain.StateDeletePending)
				db.mu.Unlock()
			},
		},
		{
			name: "state_deleting",
			mutate: func(db *heartbeatTestDB, id string) {
				db.mu.Lock()
				db.instances[id].State = string(domain.StateDeleting)
				db.mu.Unlock()
			},
		},
		{
			name: "state_purged",
			mutate: func(db *heartbeatTestDB, id string) {
				db.mu.Lock()
				db.instances[id].State = string(domain.StatePurged)
				db.mu.Unlock()
			},
		},
		{
			name: "row_deleted_err_no_rows",
			mutate: func(db *heartbeatTestDB, id string) {
				db.mu.Lock()
				delete(db.instances, id)
				db.mu.Unlock()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := ids.New(ids.Instance)
			db := &heartbeatTestDB{
				instances: map[string]*sqlc.GetInstanceTunnelIdentityRow{
					id: {ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "1"},
				},
			}
			st := &heartbeatTestStore{db: db}
			svc := NewInstanceTunnelService(st, heartbeatTestClock{now: time.Now()}, InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			obs := &observingInstanceTunnelService{
				InstanceTunnelService: svc,
				readyCh:               make(chan string, 1),
				validateCh:            make(chan error, 128),
				msgCh:                 make(chan *tunnelv1.AgentMessage, 32),
			}
			owners := cache.NewMemory()
			hub := tunnel.NewHub(tunnel.HubConfig{
				Logger:    svc.logger,
				Instances: obs,
				Owners:    owners,
				Self:      "hub-a",
				OwnerTTL:  300 * time.Millisecond,
			})

			stream, connectErr, cancel := startInstanceHubSession(t, hub, id, 1)
			defer cancel()

			waitReadyAndInitialHeartbeat(t, stream, obs, connectErr)
			tc.mutate(db, id)

			hbStop := make(chan struct{})
			hbDone := make(chan struct{})
			go func() {
				defer close(hbDone)
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-hbStop:
						return
					case <-ticker.C:
						if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}) {
							return
						}
					}
				}
			}()

			select {
			case err := <-connectErr:
				close(hbStop)
				<-hbDone
				if status.Code(err) != codes.Aborted {
					t.Fatalf("Connect error = %v (code=%v), want codes.Aborted", err, status.Code(err))
				}
			case <-time.After(3 * time.Second):
				close(hbStop)
				<-hbDone
				t.Fatal("idle instance tunnel did not disconnect after deletion/closed state")
			}

			var sawClosedErr bool
		drainClosedValidate:
			for {
				select {
				case verr := <-obs.validateCh:
					if errors.Is(verr, errInstanceTunnelClosed) {
						sawClosedErr = true
						break drainClosedValidate
					}
				default:
					break drainClosedValidate
				}
			}
			if !sawClosedErr {
				t.Fatal("expected post-ready watchInstance ValidateInstanceTunnel error matching errInstanceTunnelClosed")
			}
			if got := st.instanceMsgTxs.Load(); got != 0 {
				t.Fatalf("InstanceMessage DB tx count = %d, want 0", got)
			}
			if hub.Connected(id) {
				t.Fatal("instance tunnel still marked connected after watchInstance disconnect")
			}
			if owner, ok, err := hub.Owner(context.Background(), id); err != nil || ok || owner != "" {
				t.Fatalf("expected owner lease released, got owner=%q ok=%v err=%v", owner, ok, err)
			}
		})
	}
}

func TestInstanceTunnelHubIdleHeartbeatsFailClosedOnDBError(t *testing.T) {
	id := ids.New(ids.Instance)
	db := &heartbeatTestDB{
		instances: map[string]*sqlc.GetInstanceTunnelIdentityRow{
			id: {ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "1"},
		},
	}
	st := &heartbeatTestStore{db: db}
	svc := NewInstanceTunnelService(st, heartbeatTestClock{now: time.Now()}, InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	obs := &observingInstanceTunnelService{
		InstanceTunnelService: svc,
		readyCh:               make(chan string, 1),
		validateCh:            make(chan error, 128),
		msgCh:                 make(chan *tunnelv1.AgentMessage, 32),
	}
	hub := tunnel.NewHub(tunnel.HubConfig{
		Logger:    svc.logger,
		Instances: obs,
		Owners:    cache.NewMemory(),
		Self:      "hub-a",
		OwnerTTL:  300 * time.Millisecond,
	})

	stream, connectErr, cancel := startInstanceHubSession(t, hub, id, 1)
	defer cancel()

	waitReadyAndInitialHeartbeat(t, stream, obs, connectErr)

	dbErr := errors.New("postgres unavailable")
	db.mu.Lock()
	db.identityErr = dbErr
	db.mu.Unlock()

	hbStop := make(chan struct{})
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-ticker.C:
				if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}) {
					return
				}
			}
		}
	}()

	select {
	case err := <-connectErr:
		close(hbStop)
		<-hbDone
		if status.Code(err) != codes.Aborted {
			t.Fatalf("Connect error = %v (code=%v), want codes.Aborted", err, status.Code(err))
		}
	case <-time.After(3 * time.Second):
		close(hbStop)
		<-hbDone
		t.Fatal("idle instance tunnel did not fail closed on sustained DB error")
	}

	var sawDBErr bool
drainDBValidate:
	for {
		select {
		case verr := <-obs.validateCh:
			if errors.Is(verr, dbErr) {
				sawDBErr = true
				break drainDBValidate
			}
		default:
			break drainDBValidate
		}
	}
	if !sawDBErr {
		t.Fatal("expected post-ready watchInstance ValidateInstanceTunnel error matching injected DB error")
	}
	if got := st.instanceMsgTxs.Load(); got != 0 {
		t.Fatalf("InstanceMessage DB tx count = %d, want 0", got)
	}
	if hub.Connected(id) {
		t.Fatal("instance tunnel still marked connected after DB error fail-closed")
	}
}

func TestInstanceTunnelHubNonHeartbeatMessageImmediatelyRejectedOnRevokedOrClosedSession(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(db *heartbeatTestDB, id string)
	}{
		{
			name: "certificate_serial_replaced",
			mutate: func(db *heartbeatTestDB, id string) {
				db.mu.Lock()
				db.instances[id].TunnelCertSerial = "2"
				db.mu.Unlock()
			},
		},
		{
			name: "instance_deleting",
			mutate: func(db *heartbeatTestDB, id string) {
				db.mu.Lock()
				db.instances[id].State = string(domain.StateDeleting)
				db.mu.Unlock()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := ids.New(ids.Instance)
			db := &heartbeatTestDB{
				instances: map[string]*sqlc.GetInstanceTunnelIdentityRow{
					id: {ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "1"},
				},
			}
			st := &heartbeatTestStore{db: db}
			svc := NewInstanceTunnelService(st, heartbeatTestClock{now: time.Now()}, InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
			obs := &observingInstanceTunnelService{
				InstanceTunnelService: svc,
				readyCh:               make(chan string, 1),
				validateCh:            make(chan error, 16),
				msgCh:                 make(chan *tunnelv1.AgentMessage, 16),
			}
			hub := tunnel.NewHub(tunnel.HubConfig{
				Logger:    svc.logger,
				Instances: obs,
				Owners:    cache.NewMemory(),
				Self:      "hub-a",
				OwnerTTL:  30 * time.Second,
			})

			stream, connectErr, cancel := startInstanceHubSession(t, hub, id, 1)
			defer cancel()

			select {
			case <-obs.readyCh:
			case err := <-connectErr:
				t.Fatalf("Connect exited before InstanceReady: %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for InstanceReady")
			}

		drainValidate:
			for {
				select {
				case <-obs.validateCh:
				default:
					break drainValidate
				}
			}

			tc.mutate(db, id)

			if !stream.push(&tunnelv1.AgentMessage{
				Payload: &tunnelv1.AgentMessage_Status{
					Status: &tunnelv1.InstanceStatus{InstanceId: id, State: "running"},
				},
			}) {
				t.Fatal("failed to send non-heartbeat message")
			}

			select {
			case err := <-connectErr:
				if code := status.Code(err); code != codes.PermissionDenied && code != codes.Aborted {
					t.Fatalf("Connect error = %v (code=%v), want codes.PermissionDenied or codes.Aborted", err, code)
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("non-heartbeat message was not immediately rejected on revoked/closed session")
			}

			select {
			case verr := <-obs.validateCh:
				if verr == nil {
					t.Fatal("expected synchronous ValidateInstanceTunnel error on revoked/closed session")
				}
			default:
				t.Fatal("expected synchronous ValidateInstanceTunnel call for non-heartbeat message")
			}

			select {
			case msg := <-obs.msgCh:
				t.Fatalf("InstanceMessage should not have been called for rejected non-heartbeat message %T", msg.GetPayload())
			default:
			}
			if hub.Connected(id) {
				t.Fatal("revoked/closed instance session still marked connected")
			}
		})
	}
}

type heartbeatNodeHandlerStub struct {
	msgCh chan *tunnelv1.AgentMessage
}

func (h *heartbeatNodeHandlerStub) NodeConnected(_ context.Context, _, _ string, _ *tunnelv1.Hello) (time.Time, error) {
	return time.Now(), nil
}

func (h *heartbeatNodeHandlerStub) NodeMessage(_ context.Context, _ string, msg *tunnelv1.AgentMessage) error {
	h.msgCh <- msg
	return nil
}

func (h *heartbeatNodeHandlerStub) NodeDisconnected(_ context.Context, _ string, _ time.Time) {}

type customValidatingInstanceHandlerStub struct {
	msgCh chan *tunnelv1.AgentMessage
}

var (
	_ tunnel.InstanceHandler          = (*customValidatingInstanceHandlerStub)(nil)
	_ tunnel.InstanceSessionValidator = (*customValidatingInstanceHandlerStub)(nil)
)

func (h *customValidatingInstanceHandlerStub) InstanceConnected(_ context.Context, _, _ string) error {
	return nil
}

func (h *customValidatingInstanceHandlerStub) InstanceMessage(_ context.Context, _ string, msg *tunnelv1.AgentMessage) error {
	h.msgCh <- msg
	return nil
}

func (h *customValidatingInstanceHandlerStub) InstanceDisconnected(_ context.Context, _ string) {}

func (h *customValidatingInstanceHandlerStub) InstanceCertificateRenewed(_ context.Context, _, _, _ string) error {
	return nil
}

func (h *customValidatingInstanceHandlerStub) ValidateInstanceTunnel(_ context.Context, _, _ string) error {
	return nil
}

func (h *customValidatingInstanceHandlerStub) ClaimInstanceTunnel(_ context.Context, _, _ string, publish func() error) error {
	return publish()
}

func TestInstanceTunnelHubPreservesNodeAndCustomInstanceHeartbeatDelivery(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("regular_node_heartbeat_delivered", func(t *testing.T) {
		nodeID := ids.New(ids.Node)
		handler := &heartbeatNodeHandlerStub{msgCh: make(chan *tunnelv1.AgentMessage, 4)}
		hub := tunnel.NewHub(tunnel.HubConfig{
			Logger:   logger,
			Handler:  handler,
			OwnerTTL: 30 * time.Second,
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		stream := newHeartbeatTestStream(nodePeerContext(ctx, nodeID, 1))
		connectErr := make(chan error, 1)
		go func() {
			err := hub.Connect(stream)
			stream.close()
			connectErr <- err
		}()
		if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{Hello: &tunnelv1.Hello{}}}) {
			t.Fatal("failed to push Hello")
		}
		select {
		case ack := <-stream.sentCh:
			if ack.GetHelloAck().GetNodeId() != nodeID {
				t.Fatalf("HelloAck node_id = %q, want %q", ack.GetHelloAck().GetNodeId(), nodeID)
			}
		case err := <-connectErr:
			t.Fatalf("Connect exited before HelloAck: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for HelloAck")
		}

		if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}) {
			t.Fatal("failed to push node heartbeat")
		}
		select {
		case got := <-handler.msgCh:
			if got.GetHeartbeat() == nil {
				t.Fatalf("expected heartbeat message, got %T", got.GetPayload())
			}
		case err := <-connectErr:
			t.Fatalf("Connect exited before node heartbeat delivery: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for node heartbeat delivery")
		}

		stream.close()
		select {
		case err := <-connectErr:
			if !errors.Is(err, io.EOF) {
				t.Fatalf("expected clean EOF, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for node Connect shutdown")
		}
	})

	t.Run("custom_instance_session_validator_heartbeat_delivered", func(t *testing.T) {
		instanceID := ids.New(ids.Instance)
		custom := &customValidatingInstanceHandlerStub{msgCh: make(chan *tunnelv1.AgentMessage, 4)}
		hub := tunnel.NewHub(tunnel.HubConfig{
			Logger:    logger,
			Instances: custom,
			Owners:    cache.NewMemory(),
			Self:      "hub-a",
			OwnerTTL:  30 * time.Second,
		})

		stream, connectErr, cancel := startInstanceHubSession(t, hub, instanceID, 1)
		defer cancel()

		if !stream.push(&tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}}}) {
			t.Fatal("failed to push custom instance heartbeat")
		}
		select {
		case got := <-custom.msgCh:
			if got.GetHeartbeat() == nil {
				t.Fatalf("expected heartbeat message, got %T", got.GetPayload())
			}
		case err := <-connectErr:
			t.Fatalf("Connect exited before custom instance heartbeat delivery: %v", err)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for custom instance heartbeat delivery")
		}

		stream.close()
		select {
		case err := <-connectErr:
			if !errors.Is(err, io.EOF) {
				t.Fatalf("expected clean EOF, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for custom instance Connect shutdown")
		}
	})
}

func instanceMessageHeartbeatBeforeBaseline(ctx context.Context, s *InstanceTunnelService, instanceID string, msg *tunnelv1.AgentMessage) error {
	if msg.GetHeartbeat() == nil {
		return nil
	}
	if _, err := s.identity(ctx, instanceID); err != nil {
		if errors.Is(err, errInstanceTunnelClosed) {
			return fmt.Errorf("%w: %w", tunnel.ErrNodeRemoved, err)
		}
		return err
	}
	return nil
}

func BenchmarkInstanceTunnelHeartbeatMessage(b *testing.B) {
	ctx := context.Background()
	hbMsg := &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}},
	}
	const simRTT = time.Millisecond

	for _, fleetSize := range []int{100, 1000} {
		b.Run(fmt.Sprintf("Fleet_%d", fleetSize), func(b *testing.B) {
			instanceIDs := make([]string, fleetSize)
			instances := make(map[string]*sqlc.GetInstanceTunnelIdentityRow, fleetSize)
			for i := range fleetSize {
				id := fmt.Sprintf("ins_bench_%04d", i)
				instanceIDs[i] = id
				instances[id] = &sqlc.GetInstanceTunnelIdentityRow{
					ID:               id,
					TenantID:         "tnt_bench",
					State:            string(domain.StateRunning),
					TunnelCertSerial: "1",
				}
			}

			run := func(b *testing.B, optimized bool) {
				db := &heartbeatTestDB{
					instances: instances,
					rttDelay:  simRTT,
				}
				st := &heartbeatTestStore{
					db:       db,
					rttDelay: simRTT,
				}
				svc := NewInstanceTunnelService(
					st,
					heartbeatTestClock{now: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)},
					InstallInfo{},
					slog.New(slog.NewTextHandler(io.Discard, nil)),
				)

				b.ResetTimer()
				for range b.N {
					for _, id := range instanceIDs {
						var err error
						if optimized {
							err = svc.InstanceMessage(ctx, id, hbMsg)
						} else {
							err = instanceMessageHeartbeatBeforeBaseline(ctx, svc, id, hbMsg)
						}
						if err != nil {
							b.Fatalf("heartbeat failed for %s: %v", id, err)
						}
					}
				}
				b.StopTimer()

				b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
				b.ReportMetric(float64(st.totalRTTs())/float64(b.N), "rtts/op")
				b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
			}

			b.Run("Before_WithScope_3RTTs_1msRTT", func(b *testing.B) { run(b, false) })
			b.Run("After_NoDB_0RTTs", func(b *testing.B) { run(b, true) })
		})
	}
}
