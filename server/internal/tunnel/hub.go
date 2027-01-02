package tunnel

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/opengent7/opengent/server/internal/pki"
	tunnelstream "github.com/opengent7/opengent/server/internal/tunnel/stream"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var ErrNodeOffline = errors.New("node is not connected")

var ErrNotPermitted = errors.New("not permitted on an instance tunnel")

var ErrNodeRemoved = errors.New("node has been removed")

var ErrDurableStopAckRequired = errors.New("node session does not advertise durable_stop_ack")

var ErrDataProtectionRequired = errors.New("node session does not advertise required data protection capabilities")

type sessionConnectedAtKey struct{}

func WithSessionConnectedAt(ctx context.Context, connectedAt time.Time) context.Context {
	if connectedAt.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, sessionConnectedAtKey{}, connectedAt)
}

func SessionConnectedAt(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(sessionConnectedAtKey{}).(time.Time)
	return t, ok && !t.IsZero()
}

const (
	helloTimeout      = 10 * time.Second
	sendQueueDepth    = 64
	disconnectTimeout = 5 * time.Second
)

type NodeHandler interface {
	NodeConnected(ctx context.Context, nodeID string, serial string, hello *tunnelv1.Hello) (connectedAt time.Time, err error)
	NodeMessage(ctx context.Context, nodeID string, msg *tunnelv1.AgentMessage) error
	NodeDisconnected(ctx context.Context, nodeID string, connectedAt time.Time)
}

type InstanceHandler interface {
	InstanceConnected(ctx context.Context, instanceID, serial string) error
	InstanceMessage(ctx context.Context, instanceID string, msg *tunnelv1.AgentMessage) error
	InstanceDisconnected(ctx context.Context, instanceID string)
	InstanceCertificateRenewed(ctx context.Context, instanceID, oldSerial, newSerial string) error
}

type InstanceCertificateRenewer interface {
	RenewInstanceCertificate(ctx context.Context, previous *x509.Certificate, csr *x509.CertificateRequest, sign func() (*x509.Certificate, error)) (*x509.Certificate, error)
}

type InstanceEgress interface {
	SetPolicy(instanceID string, p *tunnelv1.EgressPolicy) error
	Forget(instanceID string)
	Serve(ctx context.Context, instanceID, mode string, port uint16, conn net.Conn)
}

type HubConfig struct {
	Logger            *slog.Logger
	Handler           NodeHandler
	Instances         InstanceHandler
	Egress            InstanceEgress
	CA                *pki.CA
	CertTTL           time.Duration
	HeartbeatInterval time.Duration
	Owners            OwnerStore
	Self              string
	OwnerTTL          time.Duration
}

type OwnerStore interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	CompareAndExpire(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	CompareAndDelete(ctx context.Context, key, value string) (bool, error)
}

type BatchOwnerStore interface {
	CompareAndExpireBatch(ctx context.Context, keys []string, value string, ttl time.Duration) ([]bool, error)
}

type ConditionalOwnerStore interface {
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
}

func ownerKey(nodeID string) string { return "opengent:tunnel:owner:" + nodeID }

const (
	ownerOpTimeout                = 3 * time.Second
	hubMinRenewInterval           = time.Minute
	hubMaxRenewTrackSize          = 4096
	renewalSessionGrace           = 5 * time.Second
	InstanceRenewalRecoveryWindow = 90 * time.Second
	pendingShardCount             = 64
)

type pendingShard struct {
	mu sync.Mutex
	m  map[string]*pendingStream
	_  [48]byte
}

type Hub struct {
	tunnelv1.UnimplementedTunnelServiceServer
	cfg HubConfig

	mu            sync.RWMutex
	sessions      map[string]*session
	pending       [pendingShardCount]pendingShard
	sessionSeq    atomic.Uint64
	instanceLocks [256]sync.Mutex
	nodeOpLocks   [256]sync.Mutex

	renewMu   sync.Mutex
	lastRenew map[string]renewalWindow

	watcher     instanceWatcher
	nodeWatcher nodeOwnerWatcher
}

type renewalWindow struct {
	start    time.Time
	attempts int
	signed   bool
}

type queuedControl struct {
	msg  *tunnelv1.ControlMessage
	done chan error
}

type session struct {
	nodeID                string
	certSerial            string
	certBinding           string
	certExpiresAt         time.Time
	transport             *peer.Peer
	serialMu              sync.Mutex
	canceledBySerial      bool
	replacement           atomic.Pointer[string]
	gen                   string
	instance              bool
	durableStopAck        atomic.Bool
	dataProtection        atomic.Bool
	inPlaceIdentityRepair atomic.Bool
	send                  chan queuedControl
	done                  chan struct{}
	cancel                context.CancelFunc
}

type pendingStream struct {
	nodeID  string
	session *session
	ready   chan openResult
	done    chan struct{}
	claimed atomic.Bool
}

type openResult struct {
	conn net.Conn
	err  error
}

func NewHub(cfg HubConfig) *Hub {
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 15 * time.Second
	}
	if cfg.CertTTL <= 0 {
		cfg.CertTTL = 30 * 24 * time.Hour
	}
	if cfg.OwnerTTL <= 0 {
		cfg.OwnerTTL = 45 * time.Second
	}
	h := &Hub{
		cfg:       cfg,
		sessions:  map[string]*session{},
		lastRenew: map[string]renewalWindow{},
	}
	for i := range h.pending {
		h.pending[i].m = map[string]*pendingStream{}
	}
	return h
}

func (h *Hub) pendingShardFor(id string) *pendingShard {
	var hash uint64 = 14695981039346656037
	for i := range len(id) {
		hash ^= uint64(id[i])
		hash *= 1099511628211
	}
	return &h.pending[hash&(pendingShardCount-1)]
}

func (h *Hub) SetEgress(e InstanceEgress) { h.cfg.Egress = e }

func (h *Hub) Register(s *grpc.Server) { tunnelv1.RegisterTunnelServiceServer(s, h) }

func (h *Hub) Connected(nodeID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.sessions[nodeID]
	return ok
}

func (h *Hub) StreamGeneration(nodeID string) string {
	h.mu.RLock()
	s := h.sessions[nodeID]
	h.mu.RUnlock()
	if s == nil || h.checkInstanceSession(context.Background(), s, false) != nil {
		return ""
	}
	return s.gen
}

func (h *Hub) Send(ctx context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	h.mu.RLock()
	s, ok := h.sessions[nodeID]
	h.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	return h.sendToSession(ctx, nodeID, s, msg)
}

func protectedEnsure(ensure *tunnelv1.EnsureInstance) bool {
	return ensure != nil && (ensure.AllowCreateData != nil || ensure.GetInPlaceIdentityRepair())
}

func (h *Hub) sendToSession(ctx context.Context, nodeID string, s *session, msg *tunnelv1.ControlMessage) error {
	if s.instance && !instanceControl(msg) {
		return fmt.Errorf("%w: %w: %T", ErrExplicitRejection, ErrNotPermitted, msg.GetPayload())
	}
	if err := h.checkInstanceSession(ctx, s, false); err != nil {
		return err
	}
	if ensure := msg.GetEnsure(); protectedEnsure(ensure) {
		if !s.dataProtection.Load() {
			return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrDataProtectionRequired)
		}
		if ensure.GetInPlaceIdentityRepair() && !s.inPlaceIdentityRepair.Load() {
			return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrDataProtectionRequired)
		}
	}
	requireSyncAck := false
	if stop := msg.GetStop(); stop != nil && stop.GetRequireDurableStopAck() {
		if !s.durableStopAck.Load() {
			return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrDurableStopAckRequired)
		}
		requireSyncAck = true
	}
	if s.instance && msg.GetEgressPolicy() != nil && h.cfg.Egress != nil {
		guard := h.instanceLock(nodeID)
		guard.Lock()
		defer guard.Unlock()
		h.mu.RLock()
		current := h.sessions[nodeID] == s && s.replacement.Load() == nil
		h.mu.RUnlock()
		if !current {
			return errInstanceSessionStale
		}
		return h.cfg.Egress.SetPolicy(nodeID, msg.GetEgressPolicy())
	}
	select {
	case <-s.done:
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	default:
	}
	q := queuedControl{msg: msg}
	if requireSyncAck {
		q.done = make(chan error, 1)
	}
	select {
	case s.send <- q:
	case <-s.done:
		return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	case <-ctx.Done():
		return ctx.Err()
	}
	if !requireSyncAck {
		return nil
	}
	select {
	case err := <-q.done:
		return err
	case <-s.done:
		select {
		case err := <-q.done:
			return err
		default:
			return fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func instanceControl(msg *tunnelv1.ControlMessage) bool {
	return msg.GetOpenStream() != nil || msg.GetEgressPolicy() != nil
}

func (h *Hub) OpenStream(ctx context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	h.mu.RLock()
	s, ok := h.sessions[nodeID]
	h.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
	}
	if s.instance && instanceID != nodeID {
		return nil, fmt.Errorf("%w: instance tunnel %s cannot open a stream to %s", ErrNotPermitted, nodeID, instanceID)
	}
	id := newStreamID()
	p := &pendingStream{nodeID: nodeID, session: s, ready: make(chan openResult), done: make(chan struct{})}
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
	err := h.sendToSession(ctx, nodeID, s, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_OpenStream{
		OpenStream: &tunnelv1.OpenStream{StreamId: id, InstanceId: instanceID, Port: port},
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
			return nil, fmt.Errorf("open stream to %s/%s: %w", nodeID, instanceID, ErrNodeOffline)
		}
	case <-ctx.Done():
		return nil, fmt.Errorf("open stream to %s/%s: %w", nodeID, instanceID, ctx.Err())
	}
}

func (h *Hub) install(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old := h.sessions[s.nodeID]; old != nil {
		old.cancel()
	}
	h.sessions[s.nodeID] = s
}

func (h *Hub) Connect(stream grpc.BidiStreamingServer[tunnelv1.AgentMessage, tunnelv1.ControlMessage]) error {
	nodeID, serial, instance, leaf, err := peerIdentityWithLeaf(stream.Context())
	if err != nil {
		return err
	}
	log := h.cfg.Logger.With("node_id", nodeID)
	ev, err := h.events(instance)
	if err != nil {
		return err
	}

	hello, err := recvHello(stream)
	if err != nil {
		return err
	}
	if instance && !time.Now().Before(leaf.NotAfter) {
		return status.Error(codes.Unauthenticated, "instance certificate expired")
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	connectedAt, err := ev.connected(ctx, nodeID, serial, hello)
	if err != nil {
		log.WarnContext(ctx, "node rejected", "error", err)
		return status.Error(codes.PermissionDenied, "node is not allowed to connect")
	}

	gen := strconv.FormatUint(h.sessionSeq.Add(1), 10)
	certBinding := ""
	if instance && leaf != nil {
		if ident, ierr := pki.InstanceIdentityFromCertificate(leaf); ierr == nil {
			certBinding = ident.BindingClaim
		}
	}
	s := &session{
		nodeID: nodeID, certSerial: serial, certBinding: certBinding, certExpiresAt: leaf.NotAfter, gen: gen, instance: instance,
		send: make(chan queuedControl, sendQueueDepth), done: make(chan struct{}), cancel: cancel,
	}
	s.durableStopAck.Store(hello.GetNode().GetDurableStopAck())
	s.dataProtection.Store(hello.GetNode().GetDataProtection())
	s.inPlaceIdentityRepair.Store(hello.GetNode().GetInPlaceIdentityRepair())
	var ownerDone <-chan struct{}
	if instance {
		s.transport, _ = peer.FromContext(ctx)
		if err := h.activateInstance(ctx, s); err != nil {
			return status.Error(codes.Unavailable, "instance tunnel owner unavailable")
		}
		context.AfterFunc(ctx, func() { close(s.done) })
		ownerDone = h.watchInstance(ctx, s)
	} else {
		var installed bool
		ownerDone, installed = h.activateNode(ctx, s, log)
		if !installed {
			if !h.Connected(nodeID) {
				disconnectCtx, disconnectCancel := context.WithTimeout(context.WithoutCancel(stream.Context()), disconnectTimeout)
				ev.disconnected(disconnectCtx, nodeID, connectedAt)
				disconnectCancel()
			}
			return status.Error(codes.Aborted, "session replaced or closed")
		}
	}
	log.InfoContext(ctx, "node connected", "hostname", hello.GetNode().GetHostname(), "agent_version", hello.GetNode().GetAgentVersion())
	var (
		msgMu     sync.Mutex
		msgClosed bool
		msgWg     sync.WaitGroup
	)
	defer func() {
		if instance {
			cancel()
		} else {
			close(s.done)
		}
		for {
			select {
			case pending := <-s.send:
				if pending.done != nil {
					pending.done <- fmt.Errorf("%w: %w", ErrExplicitRejection, ErrNodeOffline)
				}
			default:
				goto drained
			}
		}
	drained:
		h.mu.Lock()
		replaced := h.sessions[nodeID] != s
		if !replaced {
			delete(h.sessions, nodeID)
		}
		h.mu.Unlock()
		cancel()
		<-ownerDone
		msgMu.Lock()
		msgClosed = true
		msgMu.Unlock()
		msgWg.Wait()
		if instance && !replaced {
			h.releaseInstance(ctx, nodeID)
		}
		if replaced {
			log.Info("node session replaced")
			return
		}
		disconnectCtx, disconnectCancel := context.WithTimeout(context.WithoutCancel(stream.Context()), disconnectTimeout)
		ev.disconnected(disconnectCtx, nodeID, connectedAt)
		disconnectCancel()
		log.Info("node disconnected")
	}()

	if err := stream.Send(&tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_HelloAck{HelloAck: &tunnelv1.HelloAck{
		NodeId: nodeID, HeartbeatIntervalSeconds: int32(min(h.cfg.HeartbeatInterval/time.Second, 3600)), //nolint:gosec // 已限制在 1 小时以内
		SupportsControlReject: true,
	}}}); err != nil {
		return err
	}

	if instance {
		if ready, ok := h.cfg.Instances.(InstanceReadyHandler); ok && h.checkInstanceSession(ctx, s, false) == nil {
			ready.InstanceReady(ctx, nodeID)
		}
		if ctx.Err() != nil {
			return status.Error(codes.Aborted, "session replaced or closed")
		}
	}

	msgCtx := WithSessionConnectedAt(ctx, connectedAt)
	var certExpiry <-chan time.Time
	if !s.certExpiresAt.IsZero() {
		timer := time.NewTimer(time.Until(s.certExpiresAt))
		defer timer.Stop()
		certExpiry = timer.C
	}
	recvErr := make(chan error, 1)
	go func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			if instance {
				if s.replacement.Load() != nil {
					continue
				}
				if msg.GetHeartbeat() == nil && h.checkInstanceSession(ctx, s, false) != nil {
					if s.replacement.Load() != nil && !isCertExpired(s, time.Now()) {
						continue
					}
					recvErr <- status.Error(codes.PermissionDenied, "instance session replaced")
					return
				}
				if err := checkInstanceMessage(nodeID, msg); err != nil {
					log.WarnContext(ctx, "closing instance tunnel that sent another instance's event", "error", err)
					recvErr <- status.Error(codes.PermissionDenied, err.Error())
					return
				}
			}
			if ni := msg.GetNodeInfo(); ni != nil {
				s.durableStopAck.Store(ni.GetDurableStopAck())
				s.dataProtection.Store(ni.GetDataProtection())
				s.inPlaceIdentityRepair.Store(ni.GetInPlaceIdentityRepair())
			}
			if rej := msg.GetOpenStreamRejected(); rej != nil {
				h.failPendingStream(s, rej.GetStreamId(), rej.GetError())
				continue
			}
			msgMu.Lock()
			if msgClosed || ctx.Err() != nil {
				msgMu.Unlock()
				recvErr <- cmp.Or(ctx.Err(), io.EOF)
				return
			}
			msgWg.Add(1)
			msgMu.Unlock()
			err = ev.message(msgCtx, nodeID, msg)
			msgWg.Done()
			if errors.Is(err, ErrNodeRemoved) {
				recvErr <- status.Error(codes.PermissionDenied, "node has been removed")
				return
			}
			if instance && err != nil {
				recvErr <- status.Error(codes.Unavailable, "instance session validation failed")
				return
			}
			if err != nil {
				log.WarnContext(ctx, "handle node message", "error", err)
			}
		}
	}()
	for {
		select {
		case q := <-s.send:
			if s.replacement.Load() != nil {
				continue
			}
			if stop := q.msg.GetStop(); stop != nil && stop.GetRequireDurableStopAck() && !s.durableStopAck.Load() {
				log.WarnContext(ctx, "rejecting stop command requiring durable_stop_ack before stream write on downgraded session",
					"operation_id", stop.GetOperationId(), "instance_id", stop.GetInstanceId())
				if q.done != nil {
					q.done <- fmt.Errorf("%w: %w", ErrExplicitRejection, ErrDurableStopAckRequired)
				}
				continue
			}
			err := stream.Send(q.msg)
			if q.done != nil {
				q.done <- err
			}
			if err != nil {
				return err
			}
		case err := <-recvErr:
			if status.Code(err) == codes.PermissionDenied {
				log.InfoContext(ctx, "closing session of a removed node")
			}
			return ignoreClosed(err)
		case <-certExpiry:
			return status.Error(codes.Unauthenticated, "node certificate expired")
		case <-ctx.Done():
			return status.Error(codes.Aborted, "session replaced or closed")
		}
	}
}

type sessionEvents struct {
	connected    func(ctx context.Context, id, serial string, hello *tunnelv1.Hello) (time.Time, error)
	message      func(ctx context.Context, id string, msg *tunnelv1.AgentMessage) error
	disconnected func(ctx context.Context, id string, connectedAt time.Time)
}

func (h *Hub) events(instance bool) (sessionEvents, error) {
	if !instance {
		return sessionEvents{connected: h.cfg.Handler.NodeConnected, message: h.cfg.Handler.NodeMessage, disconnected: h.cfg.Handler.NodeDisconnected}, nil
	}
	if h.cfg.Instances == nil {
		return sessionEvents{}, status.Error(codes.PermissionDenied, "instance tunnels are not enabled")
	}
	in := h.cfg.Instances
	return sessionEvents{
		connected: func(ctx context.Context, id, serial string, _ *tunnelv1.Hello) (time.Time, error) {
			return time.Time{}, in.InstanceConnected(ctx, id, serial)
		},
		message:      in.InstanceMessage,
		disconnected: func(ctx context.Context, id string, _ time.Time) { in.InstanceDisconnected(ctx, id) },
	}, nil
}

func checkInstanceMessage(instanceID string, msg *tunnelv1.AgentMessage) error {
	switch m := msg.GetPayload().(type) {
	case *tunnelv1.AgentMessage_Heartbeat:
		return nil
	case *tunnelv1.AgentMessage_Status:
		if m.Status.GetInstanceId() == instanceID {
			return nil
		}
		return fmt.Errorf("%w: status of %s", ErrNotPermitted, m.Status.GetInstanceId())
	case *tunnelv1.AgentMessage_EgressBlocks:
		for _, b := range m.EgressBlocks.GetBlocks() {
			if b.GetInstanceId() != instanceID {
				return fmt.Errorf("%w: egress block of %s", ErrNotPermitted, b.GetInstanceId())
			}
		}
		return nil
	case *tunnelv1.AgentMessage_OpenStreamRejected:
		return nil
	case *tunnelv1.AgentMessage_Reconcile:
		for _, st := range m.Reconcile.GetInstances() {
			if st.GetInstanceId() != instanceID {
				return fmt.Errorf("%w: reconcile entry of %s", ErrNotPermitted, st.GetInstanceId())
			}
		}
		return nil
	}
	return fmt.Errorf("%w: %T", ErrNotPermitted, msg.GetPayload())
}

const (
	nodeWatchBatchChunkSize        = 256
	nodeWatchOwnerBatchConcurrency = 8
	nodeWatchOwnerConcurrency      = 32
	nodeWatchRecoveryConcurrency   = 32
)

type watchedNodeOwner struct {
	nodeID          string
	session         *session
	ownerKey        string
	ctxDone         <-chan struct{}
	log             *slog.Logger
	active          bool
	inFlight        int
	drained         chan struct{}
	singleCancel    context.CancelFunc
	recoveryCancel  context.CancelFunc
	renewInFlight   atomic.Bool
	recoverInFlight atomic.Bool
}

func (e *watchedNodeOwner) canceled() bool {
	select {
	case <-e.ctxDone:
		return true
	default:
		return false
	}
}

type nodeOwnerWatcher struct {
	mu          sync.Mutex
	entries     map[*watchedNodeOwner]struct{}
	stopCancel  context.CancelFunc
	watcherDone chan struct{}
}

func (h *Hub) nodeOpLock(id string) *sync.Mutex {
	var hash uint64 = 14695981039346656037
	for i := range len(id) {
		hash ^= uint64(id[i])
		hash *= 1099511628211
	}
	return &h.nodeOpLocks[hash&uint64(len(h.nodeOpLocks)-1)]
}

func (h *Hub) nodeOwnerTTL() time.Duration {
	if h.cfg.OwnerTTL <= 0 {
		return 45 * time.Second
	}
	return h.cfg.OwnerTTL
}

func (h *Hub) nodeWatchInterval() time.Duration {
	return max(time.Millisecond, h.nodeOwnerTTL()/3)
}

func (h *Hub) setNodeOwner(ctx context.Context, key string, ttl time.Duration, log *slog.Logger) {
	octx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
	defer cancel()
	if err := h.cfg.Owners.Set(octx, key, h.cfg.Self, ttl); err != nil && log != nil {
		log.WarnContext(ctx, "record tunnel owner", "error", err)
	}
}

func (h *Hub) releaseNodeOwner(ctx context.Context, nodeID string, s *session, key string, log *slog.Logger) {
	guard := h.nodeOpLock(nodeID)
	guard.Lock()
	defer guard.Unlock()
	h.releaseNodeOwnerLocked(ctx, nodeID, s, key, log)
}

func (h *Hub) releaseNodeOwnerLocked(ctx context.Context, nodeID string, s *session, key string, log *slog.Logger) {
	h.mu.RLock()
	cur := h.sessions[nodeID]
	h.mu.RUnlock()
	if cur != nil && cur != s {
		return
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownerOpTimeout)
	defer cancel()
	if _, err := h.cfg.Owners.CompareAndDelete(dctx, key, h.cfg.Self); err != nil && log != nil {
		log.Warn("release tunnel owner", "error", err)
	}
}

func (h *Hub) isNodeOwnerCurrent(entry *watchedNodeOwner) bool {
	if entry.canceled() {
		return false
	}
	h.mu.RLock()
	cur := h.sessions[entry.nodeID]
	h.mu.RUnlock()
	if entry.session != nil {
		return cur == entry.session
	}
	return cur == nil
}

func (h *Hub) recoverNodeOwner(wCtx context.Context, entry *watchedNodeOwner) {
	if !h.isNodeOwnerCurrent(entry) {
		return
	}
	getCtx, getCancel := context.WithTimeout(wCtx, ownerOpTimeout)
	h.nodeWatcher.mu.Lock()
	if !entry.active || entry.canceled() {
		h.nodeWatcher.mu.Unlock()
		getCancel()
		return
	}
	entry.inFlight++
	entry.recoveryCancel = getCancel
	h.nodeWatcher.mu.Unlock()

	defer func() {
		h.nodeWatcher.mu.Lock()
		entry.recoveryCancel = nil
		entry.inFlight--
		if entry.inFlight == 0 && entry.drained != nil {
			close(entry.drained)
			entry.drained = nil
		}
		h.nodeWatcher.mu.Unlock()
		getCancel()
	}()

	_, found, gerr := h.cfg.Owners.Get(getCtx, entry.ownerKey)
	if gerr != nil || found || wCtx.Err() != nil || !h.isNodeOwnerCurrent(entry) {
		return
	}

	setCtx, setCancel := context.WithTimeout(wCtx, ownerOpTimeout)
	h.nodeWatcher.mu.Lock()
	if !entry.active || entry.canceled() {
		h.nodeWatcher.mu.Unlock()
		setCancel()
		return
	}
	entry.recoveryCancel = setCancel
	h.nodeWatcher.mu.Unlock()
	defer setCancel()

	ttl := h.nodeOwnerTTL()
	if cond, ok := h.cfg.Owners.(ConditionalOwnerStore); ok {
		if _, err := cond.SetNX(setCtx, entry.ownerKey, h.cfg.Self, ttl); err != nil && entry.log != nil {
			entry.log.WarnContext(setCtx, "record tunnel owner", "error", err)
		}
		return
	}
	if err := h.cfg.Owners.Set(setCtx, entry.ownerKey, h.cfg.Self, ttl); err != nil && entry.log != nil {
		entry.log.WarnContext(setCtx, "record tunnel owner", "error", err)
	}
}

func (h *Hub) registerNodeOwner(ctx context.Context, nodeID string, s *session, key string, log *slog.Logger) *watchedNodeOwner {
	entry := &watchedNodeOwner{
		nodeID:   nodeID,
		session:  s,
		ownerKey: key,
		ctxDone:  ctx.Done(),
		log:      log,
		active:   true,
	}
	h.nodeWatcher.mu.Lock()
	if h.nodeWatcher.entries == nil {
		h.nodeWatcher.entries = make(map[*watchedNodeOwner]struct{})
	}
	h.nodeWatcher.entries[entry] = struct{}{}
	if h.nodeWatcher.stopCancel == nil {
		wCtx, wCancel := context.WithCancel(context.Background())
		watcherDone := make(chan struct{})
		h.nodeWatcher.stopCancel = wCancel
		h.nodeWatcher.watcherDone = watcherDone
		go h.runNodeOwnerWatcher(wCtx, watcherDone)
	}
	h.nodeWatcher.mu.Unlock()
	return entry
}

func (h *Hub) unregisterNodeOwner(entry *watchedNodeOwner) {
	var (
		drained        chan struct{}
		singleCancel   context.CancelFunc
		recoveryCancel context.CancelFunc
		stopCancel     context.CancelFunc
		watcherDone    chan struct{}
	)
	h.nodeWatcher.mu.Lock()
	if entry.active {
		entry.active = false
		delete(h.nodeWatcher.entries, entry)
	}
	singleCancel = entry.singleCancel
	recoveryCancel = entry.recoveryCancel
	if entry.inFlight > 0 {
		if entry.drained == nil {
			entry.drained = make(chan struct{})
		}
		drained = entry.drained
	}
	if len(h.nodeWatcher.entries) == 0 && h.nodeWatcher.stopCancel != nil {
		stopCancel = h.nodeWatcher.stopCancel
		watcherDone = h.nodeWatcher.watcherDone
		h.nodeWatcher.stopCancel = nil
		h.nodeWatcher.watcherDone = nil
	}
	h.nodeWatcher.mu.Unlock()

	if singleCancel != nil {
		singleCancel()
	}
	if recoveryCancel != nil {
		recoveryCancel()
	}
	if stopCancel != nil {
		stopCancel()
	}
	if drained != nil {
		<-drained
	}
	if watcherDone != nil {
		<-watcherDone
	}
}

func (h *Hub) releaseNodeOwnerEntry(entry *watchedNodeOwner) {
	entry.renewInFlight.Store(false)
	h.nodeWatcher.mu.Lock()
	entry.inFlight--
	if entry.inFlight == 0 && entry.drained != nil {
		close(entry.drained)
		entry.drained = nil
	}
	h.nodeWatcher.mu.Unlock()
}

func (h *Hub) releaseNodeOwnerEntriesBatch(entries []*watchedNodeOwner) {
	if len(entries) == 0 {
		return
	}
	h.nodeWatcher.mu.Lock()
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		entry.renewInFlight.Store(false)
		entry.inFlight--
		if entry.inFlight == 0 && entry.drained != nil {
			close(entry.drained)
			entry.drained = nil
		}
	}
	h.nodeWatcher.mu.Unlock()
}

func (h *Hub) runNodeOwnerWatcher(wCtx context.Context, watcherDone chan struct{}) {
	recovery := newNodeOwnerRecoveryPool(h)
	pool := newNodeOwnerPool(h, recovery)
	defer func() {
		pool.drainAndWait()
		recovery.drainAndWait()
		close(watcherDone)
	}()
	tick := time.NewTicker(h.nodeWatchInterval())
	defer tick.Stop()
	for {
		select {
		case <-wCtx.Done():
			return
		default:
		}
		select {
		case <-wCtx.Done():
			return
		case <-tick.C:
			if wCtx.Err() != nil {
				return
			}
			h.runNodeOwnerTick(wCtx, pool)
		}
	}
}

func (h *Hub) runNodeOwnerTick(wCtx context.Context, pool *nodeOwnerPool) {
	var toRenew []*watchedNodeOwner
	h.nodeWatcher.mu.Lock()
	if len(h.nodeWatcher.entries) > 0 {
		toRenew = make([]*watchedNodeOwner, 0, len(h.nodeWatcher.entries))
	}
	for entry := range h.nodeWatcher.entries {
		if !entry.active || entry.canceled() {
			continue
		}
		if entry.renewInFlight.CompareAndSwap(false, true) {
			entry.inFlight++
			toRenew = append(toRenew, entry)
		}
	}
	h.nodeWatcher.mu.Unlock()

	if len(toRenew) > 0 {
		pool.enqueue(wCtx, toRenew)
	}
}

type nodeOwnerRecoveryPool struct {
	hub        *Hub
	maxWorkers int
	mu         sync.Mutex
	queue      []*watchedNodeOwner
	workers    int
	busy       int
	wake       chan struct{}
	wg         sync.WaitGroup
}

func newNodeOwnerRecoveryPool(hub *Hub) *nodeOwnerRecoveryPool {
	return &nodeOwnerRecoveryPool{
		hub:        hub,
		maxWorkers: nodeWatchRecoveryConcurrency,
		wake:       make(chan struct{}, nodeWatchRecoveryConcurrency),
	}
}

func (p *nodeOwnerRecoveryPool) signal(n int) {
	for range min(n, p.maxWorkers) {
		select {
		case p.wake <- struct{}{}:
		default:
			return
		}
	}
}

func (p *nodeOwnerRecoveryPool) enqueue(ctx context.Context, entries []*watchedNodeOwner) {
	if len(entries) == 0 {
		return
	}
	if ctx.Err() != nil {
		for _, entry := range entries {
			entry.recoverInFlight.Store(false)
		}
		return
	}
	p.mu.Lock()
	p.queue = append(p.queue, entries...)
	queued := len(p.queue)
	want := min(p.maxWorkers, p.busy+queued)
	for p.workers < want {
		p.workers++
		p.wg.Add(1)
		go p.worker(ctx)
	}
	wakeCount := min(queued, p.workers)
	p.mu.Unlock()
	p.signal(wakeCount)
}

func (p *nodeOwnerRecoveryPool) pop() *watchedNodeOwner {
	p.mu.Lock()
	if len(p.queue) == 0 {
		p.mu.Unlock()
		return nil
	}
	entry := p.queue[0]
	p.queue[0] = nil
	p.queue = p.queue[1:]
	if len(p.queue) == 0 {
		p.queue = p.queue[:0]
	}
	p.busy++
	more := len(p.queue)
	p.mu.Unlock()
	if more > 0 {
		p.signal(1)
	}
	return entry
}

func (p *nodeOwnerRecoveryPool) worker(ctx context.Context) {
	defer p.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		entry := p.pop()
		if entry == nil {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
				continue
			}
		}
		p.runRecover(ctx, entry)
	}
}

func (p *nodeOwnerRecoveryPool) runRecover(ctx context.Context, entry *watchedNodeOwner) {
	defer func() {
		p.mu.Lock()
		p.busy--
		p.mu.Unlock()
		entry.recoverInFlight.Store(false)
	}()
	if ctx.Err() != nil || entry.canceled() {
		return
	}
	p.hub.recoverNodeOwner(ctx, entry)
}

func (p *nodeOwnerRecoveryPool) drainAndWait() {
	p.wg.Wait()
	p.mu.Lock()
	remaining := p.queue
	p.queue = nil
	p.mu.Unlock()
	for _, entry := range remaining {
		entry.recoverInFlight.Store(false)
	}
}

type nodeOwnerPool struct {
	hub         *Hub
	batchOwners BatchOwnerStore
	recovery    *nodeOwnerRecoveryPool
	maxWorkers  int
	mu          sync.Mutex
	queue       []*watchedNodeOwner
	batchQueue  [][]*watchedNodeOwner
	workers     int
	busy        int
	wake        chan struct{}
	wg          sync.WaitGroup
}

func newNodeOwnerPool(hub *Hub, recovery *nodeOwnerRecoveryPool) *nodeOwnerPool {
	batchOwners, _ := hub.cfg.Owners.(BatchOwnerStore)
	maxWorkers := nodeWatchOwnerConcurrency
	if batchOwners != nil {
		maxWorkers = nodeWatchOwnerBatchConcurrency
	}
	return &nodeOwnerPool{
		hub:         hub,
		batchOwners: batchOwners,
		recovery:    recovery,
		maxWorkers:  maxWorkers,
		wake:        make(chan struct{}, maxWorkers),
	}
}

func (p *nodeOwnerPool) signal(n int) {
	for range min(n, p.maxWorkers) {
		select {
		case p.wake <- struct{}{}:
		default:
			return
		}
	}
}

func (p *nodeOwnerPool) enqueue(ctx context.Context, entries []*watchedNodeOwner) {
	if len(entries) == 0 {
		return
	}
	if ctx.Err() != nil {
		p.hub.releaseNodeOwnerEntriesBatch(entries)
		return
	}
	if p.batchOwners != nil {
		p.mu.Lock()
		for start := 0; start < len(entries); start += nodeWatchBatchChunkSize {
			end := min(start+nodeWatchBatchChunkSize, len(entries))
			p.batchQueue = append(p.batchQueue, entries[start:end])
		}
		queued := len(p.batchQueue)
		want := min(p.maxWorkers, p.busy+queued)
		for p.workers < want {
			p.workers++
			p.wg.Add(1)
			go p.worker(ctx)
		}
		wakeCount := min(queued, p.workers)
		p.mu.Unlock()
		p.signal(wakeCount)
		return
	}
	p.mu.Lock()
	p.queue = append(p.queue, entries...)
	queued := len(p.queue)
	want := min(p.maxWorkers, p.busy+queued)
	for p.workers < want {
		p.workers++
		p.wg.Add(1)
		go p.worker(ctx)
	}
	wakeCount := min(queued, p.workers)
	p.mu.Unlock()
	p.signal(wakeCount)
}

func (p *nodeOwnerPool) pop() *watchedNodeOwner {
	p.mu.Lock()
	if len(p.queue) == 0 {
		p.mu.Unlock()
		return nil
	}
	entry := p.queue[0]
	p.queue[0] = nil
	p.queue = p.queue[1:]
	if len(p.queue) == 0 {
		p.queue = p.queue[:0]
	}
	p.busy++
	more := len(p.queue)
	p.mu.Unlock()
	if more > 0 {
		p.signal(1)
	}
	return entry
}

func (p *nodeOwnerPool) popBatch() []*watchedNodeOwner {
	p.mu.Lock()
	if len(p.batchQueue) == 0 {
		p.mu.Unlock()
		return nil
	}
	chunk := p.batchQueue[0]
	p.batchQueue[0] = nil
	p.batchQueue = p.batchQueue[1:]
	if len(p.batchQueue) == 0 {
		p.batchQueue = p.batchQueue[:0]
	}
	p.busy++
	more := len(p.batchQueue)
	p.mu.Unlock()
	if more > 0 {
		p.signal(1)
	}
	return chunk
}

func (p *nodeOwnerPool) worker(ctx context.Context) {
	defer p.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		if p.batchOwners != nil {
			chunk := p.popBatch()
			if chunk == nil {
				select {
				case <-ctx.Done():
					return
				case <-p.wake:
					continue
				}
			}
			p.runBatchRenew(ctx, chunk)
			continue
		}
		entry := p.pop()
		if entry == nil {
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
				continue
			}
		}
		p.runSingleRenew(ctx, entry)
	}
}

func (p *nodeOwnerPool) runBatchRenew(ctx context.Context, chunk []*watchedNodeOwner) {
	defer func() {
		p.mu.Lock()
		p.busy--
		p.mu.Unlock()
		p.hub.releaseNodeOwnerEntriesBatch(chunk)
	}()
	if ctx.Err() != nil {
		return
	}
	active := chunk
	keys := make([]string, 0, len(chunk))
	for i, entry := range chunk {
		if entry.canceled() {
			if len(keys) == i {
				active = make([]*watchedNodeOwner, i, len(chunk)-1)
				copy(active, chunk[:i])
			}
			continue
		}
		if len(keys) != i {
			active = append(active, entry)
		}
		keys = append(keys, entry.ownerKey)
	}
	if len(keys) == 0 {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
	results, err := p.batchOwners.CompareAndExpireBatch(checkCtx, keys, p.hub.cfg.Self, p.hub.nodeOwnerTTL())
	cancel()
	if ctx.Err() != nil {
		return
	}
	if err != nil || len(results) != len(active) {
		if p.hub.cfg.Logger != nil {
			p.hub.cfg.Logger.WarnContext(ctx, "renew tunnel owner", "error", err, "batch_size", len(keys))
		}
		return
	}
	var toRecover []*watchedNodeOwner
	for i, entry := range active {
		if !results[i] && !entry.canceled() && entry.recoverInFlight.CompareAndSwap(false, true) {
			toRecover = append(toRecover, entry)
		}
	}
	if len(toRecover) > 0 {
		p.recovery.enqueue(ctx, toRecover)
	}
}

func (p *nodeOwnerPool) runSingleRenew(ctx context.Context, entry *watchedNodeOwner) {
	defer func() {
		p.mu.Lock()
		p.busy--
		p.mu.Unlock()
		p.hub.releaseNodeOwnerEntry(entry)
	}()
	if ctx.Err() != nil || entry.canceled() {
		return
	}
	ok, err, active := func() (bool, error, bool) {
		checkCtx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
		p.hub.nodeWatcher.mu.Lock()
		if !entry.active {
			p.hub.nodeWatcher.mu.Unlock()
			cancel()
			return false, nil, false
		}
		entry.singleCancel = cancel
		p.hub.nodeWatcher.mu.Unlock()
		defer func() {
			p.hub.nodeWatcher.mu.Lock()
			entry.singleCancel = nil
			p.hub.nodeWatcher.mu.Unlock()
			cancel()
		}()
		ok, err := p.hub.cfg.Owners.CompareAndExpire(checkCtx, entry.ownerKey, p.hub.cfg.Self, p.hub.nodeOwnerTTL())
		return ok, err, true
	}()
	if !active || ctx.Err() != nil || entry.canceled() {
		return
	}
	switch {
	case err != nil:
		if entry.log != nil {
			entry.log.WarnContext(ctx, "renew tunnel owner", "error", err)
		}
	case !ok:
		if entry.recoverInFlight.CompareAndSwap(false, true) {
			p.recovery.enqueue(ctx, []*watchedNodeOwner{entry})
		}
	}
}

func (p *nodeOwnerPool) drainAndWait() {
	p.wg.Wait()
	p.mu.Lock()
	remaining := p.queue
	p.queue = nil
	remainingBatches := p.batchQueue
	p.batchQueue = nil
	p.mu.Unlock()
	if len(remaining) > 0 {
		p.hub.releaseNodeOwnerEntriesBatch(remaining)
	}
	for _, chunk := range remainingBatches {
		p.hub.releaseNodeOwnerEntriesBatch(chunk)
	}
}

func (h *Hub) activateNode(ctx context.Context, s *session, log *slog.Logger) (<-chan struct{}, bool) {
	guard := h.nodeOpLock(s.nodeID)
	guard.Lock()
	defer guard.Unlock()
	return h.claimLocked(ctx, s.nodeID, s, log, true)
}

func (h *Hub) claim(ctx context.Context, nodeID string, log *slog.Logger) <-chan struct{} {
	guard := h.nodeOpLock(nodeID)
	guard.Lock()
	defer guard.Unlock()
	h.mu.RLock()
	s := h.sessions[nodeID]
	h.mu.RUnlock()
	done, _ := h.claimLocked(ctx, nodeID, s, log, false)
	return done
}

func (h *Hub) claimLocked(ctx context.Context, nodeID string, s *session, log *slog.Logger, installOnReady bool) (<-chan struct{}, bool) {
	done := make(chan struct{})
	if h.cfg.Owners == nil || h.cfg.Self == "" {
		if installOnReady {
			h.install(s)
		}
		close(done)
		return done, true
	}
	if log == nil {
		log = h.cfg.Logger
	}
	key, ttl := ownerKey(nodeID), h.nodeOwnerTTL()
	h.setNodeOwner(ctx, key, ttl, log)
	if ctx.Err() != nil {
		h.releaseNodeOwnerLocked(ctx, nodeID, s, key, log)
		close(done)
		return done, false
	}
	if installOnReady {
		h.install(s)
	}
	entry := h.registerNodeOwner(ctx, nodeID, s, key, log)
	context.AfterFunc(ctx, func() {
		defer close(done)
		h.unregisterNodeOwner(entry)
		h.releaseNodeOwner(ctx, nodeID, s, key, log)
	})
	return done, true
}

func (h *Hub) Owner(ctx context.Context, nodeID string) (string, bool, error) {
	if h.cfg.Owners == nil {
		return "", false, nil
	}
	octx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
	defer cancel()
	return h.cfg.Owners.Get(octx, ownerKey(nodeID))
}

func (h *Hub) failPendingStream(s *session, streamID, errText string) {
	if streamID == "" {
		return
	}
	shard := h.pendingShardFor(streamID)
	h.mu.RLock()
	var p *pendingStream
	var current bool
	if h.sessions[s.nodeID] == s {
		shard.mu.Lock()
		var ok bool
		p, ok = shard.m[streamID]
		current = ok && p.session == s
		if current {
			delete(shard.m, streamID)
			p.claimed.Store(true)
		}
		shard.mu.Unlock()
	}
	h.mu.RUnlock()
	if !current {
		return
	}
	if errText == "" {
		errText = "agent rejected open stream"
	}
	select {
	case p.ready <- openResult{err: fmt.Errorf("node %s could not open stream: %s", s.nodeID, errText)}:
	case <-p.done:
	}
}

func (h *Hub) OpenData(stream grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	nodeID, serial, instance, err := peerIdentity(stream.Context())
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	streamID := first.GetStreamId()
	shard := h.pendingShardFor(streamID)
	h.mu.RLock()
	curSess := h.sessions[nodeID]
	var p *pendingStream
	var current bool
	if curSess != nil && curSess.matchesPeer(stream.Context(), serial, instance) {
		shard.mu.Lock()
		var ok bool
		p, ok = shard.m[streamID]
		current = ok && p.nodeID == nodeID && p.session == curSess
		if current {
			delete(shard.m, streamID)
			p.claimed.Store(true)
		}
		shard.mu.Unlock()
	}
	h.mu.RUnlock()
	if !current {
		return status.Error(codes.NotFound, "unknown stream")
	}
	if h.checkInstanceSession(stream.Context(), p.session, false) != nil {
		select {
		case p.ready <- openResult{err: ErrNodeOffline}:
		case <-p.done:
		}
		return status.Error(codes.PermissionDenied, "instance session replaced")
	}
	if e := first.GetError(); e != "" {
		select {
		case p.ready <- openResult{err: fmt.Errorf("node %s could not open stream: %s", nodeID, e)}:
		case <-p.done:
		}
		return nil
	}
	done := make(chan struct{})
	conn := tunnelstream.NewConn(first.GetStreamId(), stream, func() { close(done) }, nil)
	select {
	case p.ready <- openResult{conn: conn}:
	case <-p.done:
		return nil
	}
	select {
	case <-done:
	case <-p.session.done:
		_ = conn.Close()
	case <-stream.Context().Done():
	}
	return nil
}

const egressMetadata = "og-egress"

func (h *Hub) Egress(stream grpc.BidiStreamingServer[tunnelv1.DataFrame, tunnelv1.DataFrame]) error {
	id, serial, instance, err := peerIdentity(stream.Context())
	if err != nil {
		return err
	}
	if !instance || h.cfg.Egress == nil {
		return status.Error(codes.PermissionDenied, "egress streams are only for instance tunnels")
	}
	h.mu.RLock()
	s, ok := h.sessions[id]
	h.mu.RUnlock()
	if !ok || !s.instance {
		return status.Error(codes.FailedPrecondition, "the instance tunnel is not connected to this hub")
	}
	if !s.matchesPeer(stream.Context(), serial, instance) || h.checkInstanceSession(stream.Context(), s, false) != nil {
		return status.Error(codes.PermissionDenied, "instance session replaced")
	}
	mode, port, err := parseEgressMode(metadataValue(stream.Context(), egressMetadata))
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	conn := tunnelstream.NewConn("egress", stream, cancel, nil)
	served := make(chan struct{})
	go func() {
		defer close(served)
		defer conn.StopTimers()
		h.cfg.Egress.Serve(ctx, id, mode, port, conn)
	}()
	// external: gRPC server-stream Send/Recv only unblocks after the handler returns, so return immediately on cancel.
	// 取消时直接返回释放流，并由 cancel 关掉 Proxy 上游连接使转发协程退出。
	select {
	case <-served:
	case <-s.done:
	case <-ctx.Done():
	}
	return nil
}

func parseEgressMode(v string) (string, uint16, error) {
	if v == "connect" {
		return v, 0, nil
	}
	if p, ok := strings.CutPrefix(v, "transparent:"); ok {
		n, err := strconv.ParseUint(p, 10, 16)
		if err == nil && n > 0 {
			return "transparent", uint16(n), nil
		}
	}
	return "", 0, fmt.Errorf("invalid egress mode %q", v)
}

func metadataValue(ctx context.Context, key string) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

func (h *Hub) RenewCertificate(ctx context.Context, req *tunnelv1.RenewCertificateRequest) (*tunnelv1.RenewCertificateResponse, error) {
	nodeID, serial, instance, leaf, err := peerIdentityWithLeaf(ctx)
	if err != nil {
		return nil, err
	}
	if h.cfg.CA == nil {
		return nil, status.Error(codes.Unimplemented, "certificate renewal is not configured")
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, status.Error(codes.Unauthenticated, "certificate is not valid")
	}
	lifetime := leaf.NotAfter.Sub(leaf.NotBefore)
	if leaf.NotAfter.Sub(now) > lifetime/2 {
		return nil, status.Error(codes.FailedPrecondition, "certificate renewal is not due yet")
	}
	if instance && h.cfg.Instances == nil {
		return nil, status.Error(codes.PermissionDenied, "instance tunnels are not enabled")
	}
	renewer, recoverable := h.cfg.Instances.(InstanceCertificateRenewer)
	recoverable = instance && recoverable
	interval := min(lifetime/4, hubMinRenewInterval)
	if err := h.allowRenewal(nodeID, interval, !recoverable); err != nil {
		return nil, err
	}
	var cert *x509.Certificate
	if recoverable {
		csr, parseErr := x509.ParseCertificateRequest(req.GetCsrDer())
		if parseErr != nil || csr.CheckSignature() != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid CSR")
		}
		cert, err = renewer.RenewInstanceCertificate(ctx, leaf, csr, func() (*x509.Certificate, error) {
			if err := h.allowRenewal(nodeID, interval, true); err != nil {
				return nil, err
			}
			if ident, ierr := pki.InstanceIdentityFromCertificate(leaf); ierr == nil && ident.BindingClaim != "" {
				return h.cfg.CA.SignInstanceWithPlacement(csr.Raw, nodeID, ident.BindingClaim, h.cfg.CertTTL)
			}
			return h.cfg.CA.SignInstance(csr.Raw, nodeID, h.cfg.CertTTL)
		})
		if status.Code(err) == codes.ResourceExhausted {
			return nil, status.Error(codes.ResourceExhausted, "certificate renewal requested too frequently")
		}
	} else {
		sign := h.cfg.CA.SignNode
		if instance {
			sign = h.cfg.CA.SignInstance
		}
		cert, err = sign(req.GetCsrDer(), nodeID, h.cfg.CertTTL)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "invalid CSR")
		}
		if instance {
			err = h.cfg.Instances.InstanceCertificateRenewed(ctx, nodeID, serial, cert.SerialNumber.Text(16))
		}
	}
	if instance {
		if err != nil || cert == nil || cert.CheckSignatureFrom(h.cfg.CA.Certificate()) != nil {
			h.cfg.Logger.WarnContext(ctx, "instance certificate renewal rejected", "instance_id", nodeID)
			return nil, status.Error(codes.PermissionDenied, "certificate renewal rejected")
		}
		h.mu.Lock()
		newSerial := cert.SerialNumber.Text(16)
		if s, ok := h.sessions[nodeID]; ok && s.certSerial == serial && s.setReplacement(newSerial) {
			time.AfterFunc(renewalSessionGrace, s.cancel)
		}
		h.mu.Unlock()
	}
	h.cfg.Logger.InfoContext(ctx, "node certificate renewed", "node_id", nodeID, "expires_at", cert.NotAfter)
	return &tunnelv1.RenewCertificateResponse{CertificateDer: cert.Raw, ExpiresAt: timestamppb.New(cert.NotAfter)}, nil
}

func (h *Hub) allowRenewal(id string, interval time.Duration, signing bool) error {
	h.renewMu.Lock()
	defer h.renewMu.Unlock()
	now := time.Now()
	w := h.lastRenew[id]
	if now.Sub(w.start) >= interval {
		w = renewalWindow{start: now}
	}
	if signing {
		if w.signed {
			return status.Error(codes.ResourceExhausted, "certificate renewal requested too frequently")
		}
		w.signed = true
	} else {
		if w.attempts >= 16 {
			return status.Error(codes.ResourceExhausted, "certificate renewal requested too frequently")
		}
		w.attempts++
	}
	if _, tracked := h.lastRenew[id]; !tracked && len(h.lastRenew) >= hubMaxRenewTrackSize {
		for k, old := range h.lastRenew {
			if now.Sub(old.start) >= hubMinRenewInterval {
				delete(h.lastRenew, k)
			}
		}
		if len(h.lastRenew) >= hubMaxRenewTrackSize {
			return status.Error(codes.ResourceExhausted, "certificate renewal capacity exceeded")
		}
	}
	h.lastRenew[id] = w
	return nil
}

func peerIdentity(ctx context.Context) (id, serial string, instance bool, err error) {
	id, serial, instance, _, err = peerIdentityWithLeaf(ctx)
	return id, serial, instance, err
}

func peerIdentityWithLeaf(ctx context.Context) (id, serial string, instance bool, leaf *x509.Certificate, err error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", "", false, nil, status.Error(codes.Unauthenticated, "no peer")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 || len(info.State.VerifiedChains[0]) == 0 {
		return "", "", false, nil, status.Error(codes.Unauthenticated, "client certificate required")
	}
	leaf = info.State.VerifiedChains[0][0]
	serial = leaf.SerialNumber.Text(16)
	if id, err := pki.NodeIDFromCertificate(leaf); err == nil {
		return id, serial, false, leaf, nil
	}
	if id, err := pki.InstanceIDFromCertificate(leaf); err == nil {
		return id, serial, true, leaf, nil
	}
	return "", "", false, nil, status.Error(codes.Unauthenticated, "not a node or instance certificate")
}

func recvHello(stream grpc.BidiStreamingServer[tunnelv1.AgentMessage, tunnelv1.ControlMessage]) (*tunnelv1.Hello, error) {
	type result struct {
		msg *tunnelv1.AgentMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		m, err := stream.Recv()
		ch <- result{m, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		if r.msg.GetHello() == nil {
			return nil, status.Error(codes.InvalidArgument, "first message must be Hello")
		}
		return r.msg.GetHello(), nil
	case <-time.After(helloTimeout):
		return nil, status.Error(codes.DeadlineExceeded, "hello timeout")
	}
}

func ignoreClosed(err error) error {
	if status.Code(err) == codes.Canceled {
		return nil
	}
	return err
}

func newStreamID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
