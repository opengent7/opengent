package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"google.golang.org/grpc/metadata"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	MigrationManagementPort = uint32(7444)
	FenceLeaseTTL           = 10 * time.Second
	maxMigrationDialTries   = 3

	dialErrCodeStaleSession      = "STALE_SESSION"
	dialErrCodeOfflineBeforeSend = "OFFLINE_BEFORE_SEND"
	dialErrCodeAuthDenied        = "AUTH_DENIED"
	dialErrCodeInvalidTarget     = "INVALID_TARGET"
	dialErrCodeDialFailed        = "DIAL_FAILED"
)

var ErrInvalidMigrationTarget = errors.New("invalid migration stream target")

type MigrationStreamTarget struct {
	Purpose           tunnelv1.MigrationStreamPurpose
	MigrationID       string
	MigrationFenceSeq uint64
	LeaseRole         tunnelv1.MigrationLeaseRole
	LeaseID           string
	PlacementID       string
}

func (t MigrationStreamTarget) Validate(port uint32) error {
	if port != MigrationManagementPort {
		return fmt.Errorf("%w: migration stream only allows port %d, got %d", ErrInvalidMigrationTarget, MigrationManagementPort, port)
	}
	if t.MigrationID == "" {
		return fmt.Errorf("%w: migration_id is required", ErrInvalidMigrationTarget)
	}
	switch t.Purpose {
	case tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_CANDIDATE_RESTORE,
		tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_PRE_CUTOVER_SOURCE_MANAGE:
		if t.PlacementID == "" || t.LeaseID != "" || t.LeaseRole != tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED {
			return fmt.Errorf("%w: sandbox migration stream requires placement_id and forbids node lease fields", ErrInvalidMigrationTarget)
		}
		return nil
	case tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_NODE_CANDIDATE_RESTORE,
		tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_RETIRED_SOURCE_DIGEST_VERIFY,
		tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_NODE_PRE_CUTOVER_SOURCE_MANAGE:
		if t.LeaseID == "" || t.LeaseRole == tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED || t.MigrationFenceSeq == 0 {
			return fmt.Errorf("%w: node migration stream requires lease_id, migration_lease_role and migration_fence_seq", ErrInvalidMigrationTarget)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported migration stream purpose %v", ErrInvalidMigrationTarget, t.Purpose)
	}
}

func (t MigrationStreamTarget) OwnerKey(nodeID, instanceID string) string {
	switch t.Purpose {
	case tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_CANDIDATE_RESTORE:
		return t.PlacementID
	case tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_PRE_CUTOVER_SOURCE_MANAGE:
		return instanceID
	default:
		return nodeID
	}
}

type MigrationStreamOpener interface {
	OpenMigrationStream(ctx context.Context, nodeID, instanceID string, port uint32, target MigrationStreamTarget) (net.Conn, error)
}

var (
	_ MigrationStreamOpener = (*Hub)(nil)
	_ MigrationStreamOpener = (*Router)(nil)
	_ MigrationStreamOpener = (*ControlClient)(nil)
	_ MigrationStreamOpener = (*leasedPeerControl)(nil)
)

func (h *Hub) OpenMigrationStream(ctx context.Context, nodeID, instanceID string, port uint32, target MigrationStreamTarget) (net.Conn, error) {
	if err := target.Validate(port); err != nil {
		return nil, err
	}
	sessionKey := target.OwnerKey(nodeID, instanceID)
	h.mu.RLock()
	s, ok := h.sessions[sessionKey]
	h.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	if s.instance && target.Purpose == tunnelv1.MigrationStreamPurpose_MIGRATION_STREAM_PURPOSE_SANDBOX_PRE_CUTOVER_SOURCE_MANAGE && instanceID != sessionKey {
		return nil, fmt.Errorf("%w: instance tunnel %s cannot open migration stream to %s", ErrNotPermitted, sessionKey, instanceID)
	}
	id := newStreamID()
	p := &pendingStream{nodeID: sessionKey, session: s, ready: make(chan openResult), done: make(chan struct{})}
	shard := h.pendingShardFor(id)
	shard.mu.Lock()
	shard.m[id] = p
	shard.mu.Unlock()
	defer func() {
		close(p.done)
		if !p.claimed.Load() {
			shard.mu.Lock()
			delete(shard.m, id)
			shard.mu.Unlock()
		}
	}()
	err := h.sendToSession(ctx, sessionKey, s, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_OpenStream{
		OpenStream: &tunnelv1.OpenStream{
			StreamId:           id,
			InstanceId:         instanceID,
			Port:               port,
			MigrationId:        target.MigrationID,
			MigrationFenceSeq:  target.MigrationFenceSeq,
			MigrationLeaseRole: target.LeaseRole,
			LeaseId:            target.LeaseID,
			PlacementId:        target.PlacementID,
		},
	}})
	if err != nil {
		return nil, err
	}
	select {
	case r := <-p.ready:
		return r.conn, r.err
	case <-s.done:
		select {
		case r := <-p.ready:
			return r.conn, r.err
		default:
			return nil, fmt.Errorf("open migration stream to %s/%s: %w", sessionKey, instanceID, ErrNodeOffline)
		}
	case <-ctx.Done():
		return nil, fmt.Errorf("open migration stream to %s/%s: %w", sessionKey, instanceID, ctx.Err())
	}
}

func (r *Router) OpenMigrationStream(ctx context.Context, nodeID, instanceID string, port uint32, target MigrationStreamTarget) (net.Conn, error) {
	if err := target.Validate(port); err != nil {
		return nil, err
	}
	ownerKey := target.OwnerKey(nodeID, instanceID)
	attempts := maxMigrationDialTries
	if isLocalOnly(ctx) {
		attempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var localErr error
		if r.Hub.Connected(ownerKey) || isLocalOnly(ctx) {
			conn, err := r.Hub.OpenMigrationStream(ctx, nodeID, instanceID, port, target)
			if (!errors.Is(err, errInstanceSessionStale) && !IsOfflineBeforeSend(err)) || isLocalOnly(ctx) {
				return conn, err
			}
			localErr = err
		}
		peer, err := r.peer(ctx, ownerKey)
		if err != nil {
			if localErr != nil && IsOfflineBeforeSend(err) {
				lastErr = localErr
			} else {
				lastErr = err
			}
			if !errors.Is(lastErr, errInstanceSessionStale) && !IsOfflineBeforeSend(lastErr) {
				return nil, lastErr
			}
			continue
		}
		opener, ok := peer.(MigrationStreamOpener)
		if !ok {
			return nil, fmt.Errorf("%w: peer control does not support migration streams", ErrRouteUnavailable)
		}
		conn, err := opener.OpenMigrationStream(metadata.AppendToOutgoingContext(ctx, forwardedKey, "1"), nodeID, instanceID, port, target)
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if !errors.Is(err, errInstanceSessionStale) && !IsOfflineBeforeSend(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (l *leasedPeerControl) OpenMigrationStream(ctx context.Context, nodeID, instanceID string, port uint32, target MigrationStreamTarget) (net.Conn, error) {
	e, err := l.peers.acquire(l.entry)
	if err != nil {
		return nil, routeUnavailable(err)
	}
	conn, err := e.client.OpenMigrationStream(ctx, nodeID, instanceID, port, target)
	if err != nil {
		l.peers.release(e)
		return nil, err
	}
	return &refCountedPeerConn{
		Conn:    conn,
		onClose: func() { l.peers.release(e) },
	}, nil
}

func classifyDialErrorCode(err error) (msg, code string) {
	switch {
	case errors.Is(err, errInstanceSessionStale):
		return errInstanceSessionStale.Error(), dialErrCodeStaleSession
	case IsOfflineBeforeSend(err):
		return ErrNodeOffline.Error(), dialErrCodeOfflineBeforeSend
	case errors.Is(err, ErrNotPermitted):
		return err.Error(), dialErrCodeAuthDenied
	case errors.Is(err, ErrInvalidMigrationTarget):
		return err.Error(), dialErrCodeInvalidTarget
	case errors.Is(err, ErrNodeOffline):
		return ErrNodeOffline.Error(), dialErrCodeDialFailed
	default:
		return "dial failed", dialErrCodeDialFailed
	}
}

func decodeDialFrameError(nodeID, instanceID string, f *tunnelv1.DataFrame) error {
	switch f.GetErrorCode() {
	case dialErrCodeStaleSession:
		return fmt.Errorf("%w: %s", errInstanceSessionStale, f.GetError())
	case dialErrCodeOfflineBeforeSend:
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	case dialErrCodeAuthDenied:
		return fmt.Errorf("%w: %s", ErrNotPermitted, f.GetError())
	case dialErrCodeInvalidTarget:
		return fmt.Errorf("%w: %s", ErrInvalidMigrationTarget, f.GetError())
	}
	if f.GetError() == ErrNodeOffline.Error() {
		return ErrNodeOffline
	}
	return fmt.Errorf("dial %s/%s: %s", nodeID, instanceID, f.GetError())
}

type FenceLeaseTracker struct {
	ttl          time.Duration
	lastVerified time.Time
}

func NewFenceLeaseTracker(now time.Time, ttl time.Duration) *FenceLeaseTracker {
	if ttl <= 0 {
		ttl = FenceLeaseTTL
	}
	return &FenceLeaseTracker{ttl: ttl, lastVerified: now}
}

func (f *FenceLeaseTracker) Refresh(now time.Time) {
	if now.After(f.lastVerified) {
		f.lastVerified = now
	}
}

func (f *FenceLeaseTracker) Expired(now time.Time) bool {
	return now.Sub(f.lastVerified) >= f.ttl
}
