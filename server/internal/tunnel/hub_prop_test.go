package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
	"github.com/opengent7/opengent/server/internal/pki"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const propWaitTimeout = 3 * time.Second

func propNodeID(i int) string {
	return fmt.Sprintf("nod_%026d", i)
}

func propNodeContext(nodeID string, serial int64) (context.Context, context.CancelFunc) {
	cert := &x509.Certificate{
		Subject:      pkix.Name{CommonName: nodeID},
		SerialNumber: big.NewInt(serial),
		URIs:         []*url.URL{pki.NodeURI(nodeID)},
	}
	ctx, cancel := context.WithCancel(context.Background())
	ctx = peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}},
	}})
	return ctx, cancel
}

type propDisconnectEvent struct {
	nodeID      string
	sessionID   string
	connectedAt time.Time
}

type propNodeHandler struct {
	mu                 sync.Mutex
	removed            map[string]bool
	nextEpoch          int64
	connectedByTime    map[time.Time]string
	connectedBySession map[string]time.Time
	disconnects        []propDisconnectEvent
}

func newPropNodeHandler() *propNodeHandler {
	return &propNodeHandler{
		removed:            map[string]bool{},
		connectedByTime:    map[time.Time]string{},
		connectedBySession: map[string]time.Time{},
	}
}

func (h *propNodeHandler) NodeConnected(_ context.Context, nodeID, _ string, hello *tunnelv1.Hello) (time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.removed[nodeID] {
		return time.Time{}, ErrNodeRemoved
	}
	h.nextEpoch++
	ts := time.Unix(1700000000, h.nextEpoch)
	sid := hello.GetNode().GetHostname()
	h.connectedByTime[ts] = sid
	h.connectedBySession[sid] = ts
	return ts, nil
}

func (h *propNodeHandler) NodeMessage(_ context.Context, nodeID string, _ *tunnelv1.AgentMessage) error {
	h.mu.Lock()
	removed := h.removed[nodeID]
	h.mu.Unlock()
	if removed {
		return ErrNodeRemoved
	}
	return nil
}

func (h *propNodeHandler) NodeDisconnected(_ context.Context, nodeID string, connectedAt time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disconnects = append(h.disconnects, propDisconnectEvent{
		nodeID:      nodeID,
		sessionID:   h.connectedByTime[connectedAt],
		connectedAt: connectedAt,
	})
}

func (h *propNodeHandler) markRemoved(nodeID string) {
	h.mu.Lock()
	h.removed[nodeID] = true
	h.mu.Unlock()
}

func (h *propNodeHandler) connectedAtOf(sessionID string) time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connectedBySession[sessionID]
}

func (h *propNodeHandler) snapshotDisconnects() []propDisconnectEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.disconnects)
}

type propControlStream struct {
	grpc.ServerStream

	ctx       context.Context
	cancelCtx context.CancelFunc
	sessionID string
	durable   bool

	helloSent atomic.Bool
	inCh      chan *tunnelv1.AgentMessage
	closeRecv chan struct{}
	closeOnce sync.Once

	helloAck chan *tunnelv1.HelloAck
	ctrlCh   chan *tunnelv1.ControlMessage

	sendMu   sync.Mutex
	sendErr  error
	holdSend chan struct{}
	heldAck  chan struct{}

	connectDone chan error
	connectErr  error
	connectWait sync.Once
}

func newPropControlStream(nodeID, sessionID string, serial int64, durable bool) *propControlStream {
	ctx, cancel := propNodeContext(nodeID, serial)
	return &propControlStream{
		ctx:         ctx,
		cancelCtx:   cancel,
		sessionID:   sessionID,
		durable:     durable,
		inCh:        make(chan *tunnelv1.AgentMessage, 8),
		closeRecv:   make(chan struct{}),
		helloAck:    make(chan *tunnelv1.HelloAck, 1),
		ctrlCh:      make(chan *tunnelv1.ControlMessage, 128),
		connectDone: make(chan error, 1),
	}
}

func (s *propControlStream) Context() context.Context { return s.ctx }

func (s *propControlStream) Recv() (*tunnelv1.AgentMessage, error) {
	if s.helloSent.CompareAndSwap(false, true) {
		return &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_Hello{
				Hello: &tunnelv1.Hello{
					Node: &tunnelv1.NodeInfo{
						Hostname:       s.sessionID,
						DurableStopAck: s.durable,
					},
				},
			},
		}, nil
	}
	select {
	case msg := <-s.inCh:
		return msg, nil
	case <-s.closeRecv:
		return nil, status.Error(codes.Canceled, "client closed stream")
	case <-s.ctx.Done():
		return nil, status.Error(codes.Canceled, "stream context canceled")
	}
}

func (s *propControlStream) Send(msg *tunnelv1.ControlMessage) error {
	if ack := msg.GetHelloAck(); ack != nil {
		select {
		case s.helloAck <- ack:
		default:
		}
		return nil
	}
	s.sendMu.Lock()
	err := s.sendErr
	gate := s.holdSend
	held := s.heldAck
	s.sendMu.Unlock()
	if err != nil {
		return err
	}
	if gate != nil {
		if held != nil {
			select {
			case <-held:
			default:
				close(held)
			}
		}
		<-gate
		s.sendMu.Lock()
		err = s.sendErr
		s.sendMu.Unlock()
		if err != nil {
			return err
		}
	}
	select {
	case s.ctrlCh <- msg:
		return nil
	default:
		return status.Error(codes.ResourceExhausted, "prop stream control buffer full")
	}
}

func (s *propControlStream) armHoldSend() chan struct{} {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.holdSend = make(chan struct{})
	s.heldAck = make(chan struct{})
	return s.heldAck
}

func (s *propControlStream) closeClient() {
	s.closeOnce.Do(func() {
		s.sendMu.Lock()
		s.sendErr = status.Error(codes.Canceled, "client closed stream")
		gate := s.holdSend
		s.holdSend = nil
		s.sendMu.Unlock()
		if gate != nil {
			close(gate)
		}
		close(s.closeRecv)
	})
}

func (s *propControlStream) waitConnectDone(t *testing.T, what string) error {
	t.Helper()
	s.connectWait.Do(func() {
		select {
		case err := <-s.connectDone:
			s.connectErr = err
		case <-time.After(propWaitTimeout):
			t.Fatalf("timed out waiting for Hub.Connect(%s) to exit (%s)", s.sessionID, what)
		}
	})
	return s.connectErr
}

type propSessionState int

const (
	propSessionActive propSessionState = iota
	propSessionStale
	propSessionClosed
)

type propSession struct {
	id          string
	nodeID      string
	connectedAt time.Time
	durable     bool
	delayed     bool
	state       propSessionState
	stream      *propControlStream
	hubSession  *session
}

type hubRefModel struct {
	nodes       []string
	active      map[string]*propSession
	removed     map[string]bool
	all         []*propSession
	disconnects []propDisconnectEvent
	nextSession int
	nextOp      int
}

type hubMachine struct {
	hub     *Hub
	handler *propNodeHandler
	ref     *hubRefModel
}

func newHubMachine(g *proptest.Gen) *hubMachine {
	numNodes := g.Int(1, 4)
	nodes := make([]string, numNodes)
	for i := range numNodes {
		nodes[i] = propNodeID(i)
	}
	handler := newPropNodeHandler()
	hub := NewHub(HubConfig{
		Logger:            quiet,
		Handler:           handler,
		HeartbeatInterval: time.Second,
	})
	return &hubMachine{
		hub:     hub,
		handler: handler,
		ref: &hubRefModel{
			nodes:   nodes,
			active:  map[string]*propSession{},
			removed: map[string]bool{},
		},
	}
}

func (m *hubMachine) staleSessions() []*propSession {
	var out []*propSession
	for _, s := range m.ref.all {
		if s.state == propSessionStale {
			out = append(out, s)
		}
	}
	return out
}

func (m *hubMachine) Step(g *proptest.Gen) proptest.Action {
	// Bias action selection so replacements, stale disconnects, sends, and removals all occur densely.
	roll := g.Int(0, 99)
	stale := m.staleSessions()
	switch {
	case roll < 32:
		nodeID := proptest.OneOf(g, m.ref.nodes...)
		durable := g.Bool()
		delayOld := g.Bool()
		m.ref.nextSession++
		sid := fmt.Sprintf("S%d", m.ref.nextSession)
		serial := int64(m.ref.nextSession)
		return proptest.Action{
			Name: fmt.Sprintf("Connect(%s,%s,durable=%v,delayOld=%v)", shortNode(nodeID), sid, durable, delayOld),
			Run: func(t *testing.T) {
				m.runConnect(t, nodeID, sid, serial, durable, delayOld)
			},
		}

	case roll < 60 && len(stale) > 0:
		sess := proptest.OneOf(g, stale...)
		return proptest.Action{
			Name: fmt.Sprintf("DisconnectStale(%s,%s)", shortNode(sess.nodeID), sess.id),
			Run: func(t *testing.T) {
				m.runDisconnect(t, sess)
			},
		}

	case roll < 70 && len(m.ref.all) > 0:
		sess := proptest.OneOf(g, m.ref.all...)
		return proptest.Action{
			Name: fmt.Sprintf("Disconnect(%s,%s)", shortNode(sess.nodeID), sess.id),
			Run: func(t *testing.T) {
				m.runDisconnect(t, sess)
			},
		}

	case roll < 92:
		nodeID := proptest.OneOf(g, m.ref.nodes...)
		requireDurable := g.Bool()
		m.ref.nextOp++
		opID := fmt.Sprintf("op_%d", m.ref.nextOp)
		return proptest.Action{
			Name: fmt.Sprintf("SendControl(%s,%s,syncStop=%v)", shortNode(nodeID), opID, requireDurable),
			Run: func(t *testing.T) {
				m.runSendControl(t, nodeID, opID, requireDurable)
			},
		}

	default:
		nodeID := proptest.OneOf(g, m.ref.nodes...)
		return proptest.Action{
			Name: fmt.Sprintf("RemoveNode(%s)", shortNode(nodeID)),
			Run: func(t *testing.T) {
				m.runRemoveNode(t, nodeID)
			},
		}
	}
}

func shortNode(nodeID string) string {
	if len(nodeID) > 6 {
		return "n" + nodeID[len(nodeID)-1:]
	}
	return nodeID
}

func (m *hubMachine) runConnect(t *testing.T, nodeID, sid string, serial int64, durable, delayOld bool) {
	t.Helper()
	if m.ref.removed[nodeID] {
		stream := newPropControlStream(nodeID, sid, serial, durable)
		go func() {
			stream.connectDone <- m.hub.Connect(stream)
		}()
		err := stream.waitConnectDone(t, "rejected connect for removed node")
		stream.closeClient()
		stream.cancelCtx()
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("Connect on removed node %s = %v, want PermissionDenied", nodeID, err)
		}
		select {
		case ack := <-stream.helloAck:
			t.Fatalf("removed node %s unexpectedly received HelloAck: %v", nodeID, ack)
		default:
		}
		return
	}

	old := m.ref.active[nodeID]
	if old != nil && delayOld {
		// Park old session inside stream.Send so its Connect defer runs AFTER replacement,
		// when a subsequent DisconnectStale(nodeID, old.id) releases it out of order.
		heldAck := old.stream.armHoldSend()
		ctx, cancel := context.WithTimeout(context.Background(), propWaitTimeout)
		err := m.hub.Send(ctx, nodeID, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Ensure{
				Ensure: &tunnelv1.EnsureInstance{OperationId: "hold_probe_" + old.id},
			},
		})
		cancel()
		if err != nil {
			t.Fatalf("arm delayed eviction probe on %s/%s: %v", nodeID, old.id, err)
		}
		select {
		case <-heldAck:
		case <-time.After(propWaitTimeout):
			t.Fatalf("timed out waiting for %s/%s to enter held Send", nodeID, old.id)
		}
		old.delayed = true
	}

	stream := newPropControlStream(nodeID, sid, serial, durable)
	go func() {
		stream.connectDone <- m.hub.Connect(stream)
	}()
	select {
	case ack := <-stream.helloAck:
		if ack.GetNodeId() != nodeID {
			t.Fatalf("HelloAck node_id = %q, want %q", ack.GetNodeId(), nodeID)
		}
	case err := <-stream.connectDone:
		stream.closeClient()
		stream.cancelCtx()
		t.Fatalf("Connect(%s, %s) exited before HelloAck: %v", nodeID, sid, err)
	case <-time.After(propWaitTimeout):
		t.Fatalf("timed out waiting for HelloAck on (%s, %s)", nodeID, sid)
	}

	m.hub.mu.Lock()
	hubSess := m.hub.sessions[nodeID]
	m.hub.mu.Unlock()
	if hubSess == nil {
		t.Fatalf("Connect(%s, %s) succeeded HelloAck but hub.sessions[%s] is nil", nodeID, sid, nodeID)
	}

	sess := &propSession{
		id:          sid,
		nodeID:      nodeID,
		connectedAt: m.handler.connectedAtOf(sid),
		durable:     durable,
		state:       propSessionActive,
		stream:      stream,
		hubSession:  hubSess,
	}
	m.ref.active[nodeID] = sess
	m.ref.all = append(m.ref.all, sess)

	if old != nil {
		old.state = propSessionStale
		if !old.delayed {
			// Wait for non-delayed replaced session's Connect to finish its defer; its client Recv
			// remains open until a later DisconnectStale closes it.
			oldErr := old.stream.waitConnectDone(t, "immediate eviction after replacement")
			if status.Code(oldErr) != codes.Aborted {
				t.Fatalf("evicted session %s/%s Connect error = %v, want Aborted", nodeID, old.id, oldErr)
			}
		}
	}
}

func (m *hubMachine) runDisconnect(t *testing.T, sess *propSession) {
	t.Helper()
	switch sess.state {
	case propSessionActive:
		sess.stream.closeClient()
		err := sess.stream.waitConnectDone(t, "active session disconnect")
		sess.stream.cancelCtx()
		if err != nil {
			t.Fatalf("active session %s/%s clean disconnect error = %v, want nil", sess.nodeID, sess.id, err)
		}
		delete(m.ref.active, sess.nodeID)
		sess.state = propSessionClosed
		m.ref.disconnects = append(m.ref.disconnects, propDisconnectEvent{
			nodeID:      sess.nodeID,
			sessionID:   sess.id,
			connectedAt: sess.connectedAt,
		})

	case propSessionStale:
		sess.stream.closeClient()
		err := sess.stream.waitConnectDone(t, "stale session disconnect")
		sess.stream.cancelCtx()
		code := status.Code(err)
		if code != codes.Aborted && code != codes.Canceled {
			t.Fatalf("stale session %s/%s disconnect error = %v, want Aborted or Canceled", sess.nodeID, sess.id, err)
		}
		sess.state = propSessionClosed
		// NodeDisconnected must NOT be invoked for a stale/replaced session, nor for any active successor.

	case propSessionClosed:
		// Repeated disconnect on an already-closed session must be an idempotent no-op.
		sess.stream.closeClient()
	}
}

func (m *hubMachine) runSendControl(t *testing.T, nodeID, opID string, requireDurable bool) {
	t.Helper()
	var msg *tunnelv1.ControlMessage
	if requireDurable {
		msg = &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{
				Stop: &tunnelv1.StopInstance{
					OperationId:           opID,
					InstanceId:            "ins_prop",
					RequireDurableStopAck: true,
				},
			},
		}
	} else {
		msg = &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Ensure{
				Ensure: &tunnelv1.EnsureInstance{
					OperationId: opID,
					InstanceId:  "ins_prop",
				},
			},
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), propWaitTimeout)
	start := time.Now()
	err := m.hub.Send(ctx, nodeID, msg)
	elapsed := time.Since(start)
	cancel()

	cur := m.ref.active[nodeID]
	if cur == nil {
		if !errors.Is(err, ErrNodeOffline) || !errors.Is(err, ErrExplicitRejection) {
			t.Fatalf("Send to offline/removed node %s = %v, want ErrExplicitRejection+ErrNodeOffline", nodeID, err)
		}
		if elapsed > time.Second {
			t.Fatalf("Send to offline node %s blocked for %v", nodeID, elapsed)
		}
		return
	}

	if requireDurable && !cur.durable {
		if !errors.Is(err, ErrDurableStopAckRequired) || !errors.Is(err, ErrExplicitRejection) {
			t.Fatalf("Send(require_durable_stop_ack=true) on non-durable %s/%s = %v, want ErrDurableStopAckRequired", nodeID, cur.id, err)
		}
		return
	}

	if err != nil {
		t.Fatalf("Send(%s, %s) to active session %s failed: %v", nodeID, opID, cur.id, err)
	}
	select {
	case got := <-cur.stream.ctrlCh:
		var gotOp string
		if requireDurable {
			gotOp = got.GetStop().GetOperationId()
		} else {
			gotOp = got.GetEnsure().GetOperationId()
		}
		if gotOp != opID {
			t.Fatalf("active session %s/%s received op %q, want %q", nodeID, cur.id, gotOp, opID)
		}
	case <-time.After(propWaitTimeout):
		t.Fatalf("timed out waiting for active session %s/%s to receive op %q", nodeID, cur.id, opID)
	}
}

func (m *hubMachine) runRemoveNode(t *testing.T, nodeID string) {
	t.Helper()
	m.handler.markRemoved(nodeID)
	m.ref.removed[nodeID] = true

	cur := m.ref.active[nodeID]
	if cur == nil {
		return
	}
	// Trigger NodeMessage on the active stream so Hub observes ErrNodeRemoved and tears down the session.
	cur.stream.inCh <- &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}},
	}
	err := cur.stream.waitConnectDone(t, "active session removed via ErrNodeRemoved")
	cur.stream.closeClient()
	cur.stream.cancelCtx()
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("removed active session %s/%s error = %v, want PermissionDenied", nodeID, cur.id, err)
	}
	delete(m.ref.active, nodeID)
	cur.state = propSessionClosed
	m.ref.disconnects = append(m.ref.disconnects, propDisconnectEvent{
		nodeID:      nodeID,
		sessionID:   cur.id,
		connectedAt: cur.connectedAt,
	})

	// Subsequent Send on removed node must fail promptly without blocking.
	ctx, cancel := context.WithTimeout(context.Background(), propWaitTimeout)
	start := time.Now()
	sendErr := m.hub.Send(ctx, nodeID, &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "post_remove"}},
	})
	elapsed := time.Since(start)
	cancel()
	if !errors.Is(sendErr, ErrNodeOffline) {
		t.Fatalf("Send after RemoveNode(%s) = %v, want ErrNodeOffline", nodeID, sendErr)
	}
	if elapsed > time.Second {
		t.Fatalf("Send after RemoveNode(%s) blocked for %v", nodeID, elapsed)
	}
}

func (m *hubMachine) Check(t *testing.T) {
	t.Helper()

	// 1. Hub connected node set must match the reference model identically.
	for _, nodeID := range m.ref.nodes {
		wantConn := m.ref.active[nodeID] != nil
		if gotConn := m.hub.Connected(nodeID); gotConn != wantConn {
			t.Fatalf("Hub.Connected(%s) = %v, want %v", nodeID, gotConn, wantConn)
		}
	}

	m.hub.mu.Lock()
	hubCount := len(m.hub.sessions)
	for nodeID, hs := range m.hub.sessions {
		wantSess := m.ref.active[nodeID]
		if wantSess == nil {
			m.hub.mu.Unlock()
			t.Fatalf("hub.sessions contains unexpected offline/removed node %s", nodeID)
		}
		if m.ref.removed[nodeID] {
			m.hub.mu.Unlock()
			t.Fatalf("removed node %s is still present in hub.sessions", nodeID)
		}
		if hs != wantSess.hubSession {
			m.hub.mu.Unlock()
			t.Fatalf("hub.sessions[%s] pointer mismatch: active ref session is %s", nodeID, wantSess.id)
		}
	}
	m.hub.mu.Unlock()
	if hubCount != len(m.ref.active) {
		t.Fatalf("len(hub.sessions) = %d, want %d", hubCount, len(m.ref.active))
	}

	// 2. NodeDisconnected callbacks must match reference model verbatim (no callback for replaced/active sessions).
	gotDisconnects := m.handler.snapshotDisconnects()
	if !slices.Equal(gotDisconnects, m.ref.disconnects) {
		t.Fatalf("NodeDisconnected mismatch:\ngot:  %+v\nwant: %+v", gotDisconnects, m.ref.disconnects)
	}
	for _, cur := range m.ref.active {
		for _, ev := range gotDisconnects {
			if ev.nodeID == cur.nodeID && ev.sessionID == cur.id {
				t.Fatalf("NodeDisconnected was invoked for active session %s/%s", cur.nodeID, cur.id)
			}
		}
	}

	// 3. No stray control messages on any session (stale, closed, or non-target).
	for _, sess := range m.ref.all {
		if n := len(sess.stream.ctrlCh); n != 0 {
			t.Fatalf("session %s/%s (state=%d) has %d unexpected buffered control messages", sess.nodeID, sess.id, sess.state, n)
		}
		if sess.state == propSessionClosed {
			select {
			case <-sess.hubSession.done:
			default:
				t.Fatalf("closed session %s/%s still has open done channel", sess.nodeID, sess.id)
			}
		}
	}
}

func (m *hubMachine) shutdown(t *testing.T) {
	t.Helper()
	if t.Failed() {
		for _, sess := range m.ref.all {
			sess.stream.closeClient()
			sess.stream.cancelCtx()
		}
		return
	}
	// Release all stale sessions first so any delayed defers run while active sessions are still live.
	for _, sess := range m.ref.all {
		if sess.state == propSessionStale {
			m.runDisconnect(t, sess)
		}
	}
	m.Check(t)
	// Disconnect all remaining active sessions cleanly.
	for _, nodeID := range m.ref.nodes {
		if cur := m.ref.active[nodeID]; cur != nil {
			m.runDisconnect(t, cur)
		}
	}
	m.Check(t)
}

func TestPropHubSessionLifecycleAndStaleDisconnect(t *testing.T) {
	var prev *hubMachine
	t.Cleanup(func() {
		if prev != nil {
			prev.shutdown(t)
		}
	})

	proptest.RunStateMachine(t, 80, 40, func(g *proptest.Gen) proptest.Machine {
		if prev != nil {
			prev.shutdown(t)
		}
		m := newHubMachine(g)
		prev = m
		return m
	})
}

func TestPropHubEvictedSessionSendNeverBlocksAndOwnerStaysValid(t *testing.T) {
	proptest.Check(t, 60, func(t *testing.T, g *proptest.Gen) {
		nodeID := propNodeID(g.Int(0, 3))
		owners := cache.NewMemory()
		handler := newPropNodeHandler()
		hub := NewHub(HubConfig{
			Logger:            quiet,
			Handler:           handler,
			HeartbeatInterval: time.Second,
			Owners:            owners,
			Self:              "hub-prop",
			OwnerTTL:          time.Minute,
		})

		// 1. Connect S1 (durable_stop_ack=true) and park S1 inside stream.Send so we can queue messages behind it.
		s1 := newPropControlStream(nodeID, "S1", 1, true)
		go func() { s1.connectDone <- hub.Connect(s1) }()
		select {
		case <-s1.helloAck:
		case <-time.After(propWaitTimeout):
			t.Fatal("S1 HelloAck timeout")
		}
		hub.mu.Lock()
		evicted := hub.sessions[nodeID]
		hub.mu.Unlock()

		heldAck := s1.armHoldSend()
		if err := hub.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "hold_s1"}},
		}); err != nil {
			t.Fatalf("send hold probe to S1: %v", err)
		}
		select {
		case <-heldAck:
		case <-time.After(propWaitTimeout):
			t.Fatal("S1 did not enter held Send")
		}

		// Queue 0..sendQueueDepth-1 async messages plus 1 synchronous Stop(require_durable_stop_ack=true) on S1.
		fillCount := g.Int(0, sendQueueDepth-1)
		for i := range fillCount {
			if err := hub.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Ensure{
					Ensure: &tunnelv1.EnsureInstance{OperationId: fmt.Sprintf("fill_%d", i)},
				},
			}); err != nil {
				t.Fatalf("fill send %d: %v", i, err)
			}
		}

		syncErrCh := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), propWaitTimeout)
			defer cancel()
			syncErrCh <- hub.Send(ctx, nodeID, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Stop{
					Stop: &tunnelv1.StopInstance{
						OperationId:           "sync_stop_s1",
						InstanceId:            "ins_1",
						RequireDurableStopAck: true,
					},
				},
			})
		}()
		deadline := time.Now().Add(propWaitTimeout)
		for len(evicted.send) < fillCount+1 {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for sync Stop to enqueue on S1 (len=%d, want=%d)", len(evicted.send), fillCount+1)
			}
			time.Sleep(time.Millisecond)
		}

		// 2. Replace S1 with S2 while S1 still has queued sync Stop and parked Send.
		s2 := newPropControlStream(nodeID, "S2", 2, g.Bool())
		go func() { s2.connectDone <- hub.Connect(s2) }()
		select {
		case <-s2.helloAck:
		case <-time.After(propWaitTimeout):
			t.Fatal("S2 HelloAck timeout")
		}

		// 3. Stale disconnect of S1: must drain S1's sync Stop promptly with ErrNodeOffline without disconnecting S2.
		s1.closeClient()
		s1Err := s1.waitConnectDone(t, "evicted S1 exit")
		s1.cancelCtx()
		if code := status.Code(s1Err); code != codes.Aborted && code != codes.Canceled {
			t.Fatalf("evicted S1 exit error = %v, want Aborted or Canceled", s1Err)
		}

		select {
		case err := <-syncErrCh:
			if !errors.Is(err, ErrNodeOffline) || !errors.Is(err, ErrExplicitRejection) {
				t.Fatalf("in-flight sync Stop on evicted S1 = %v, want ErrExplicitRejection+ErrNodeOffline", err)
			}
		case <-time.After(propWaitTimeout):
			t.Fatal("in-flight sync Stop on evicted S1 blocked after eviction")
		}

		// S2 must remain connected, owner record must stay intact, and NodeDisconnected must NOT have fired.
		if !hub.Connected(nodeID) {
			t.Fatalf("node %s disconnected after stale S1 exit while S2 is active", nodeID)
		}
		if owner, ok, err := hub.Owner(context.Background(), nodeID); err != nil || !ok || owner != "hub-prop" {
			t.Fatalf("Owner(%s) = (%q, %v, %v), want (hub-prop, true, nil)", nodeID, owner, ok, err)
		}
		if ds := handler.snapshotDisconnects(); len(ds) != 0 {
			t.Fatalf("NodeDisconnected unexpectedly called after Connect(S1)->Connect(S2)->Disconnect(S1): %+v", ds)
		}

		// SendControl must deliver to S2, never S1.
		if err := hub.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "for_s2"}},
		}); err != nil {
			t.Fatalf("Send to S2 failed: %v", err)
		}
		select {
		case got := <-s2.ctrlCh:
			if got.GetEnsure().GetOperationId() != "for_s2" {
				t.Fatalf("S2 got %q, want for_s2", got.GetEnsure().GetOperationId())
			}
		case <-time.After(propWaitTimeout):
			t.Fatal("S2 did not receive control message")
		}
		if len(s1.ctrlCh) != 0 {
			t.Fatalf("evicted S1 unexpectedly received %d control messages", len(s1.ctrlCh))
		}

		// 4. Fill S2's send queue completely while parked, then disconnect S2 and verify a blocked Send fails promptly.
		s2Held := s2.armHoldSend()
		if err := hub.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "hold_s2"}},
		}); err != nil {
			t.Fatalf("hold probe S2: %v", err)
		}
		select {
		case <-s2Held:
		case <-time.After(propWaitTimeout):
			t.Fatal("S2 did not enter held Send")
		}
		for i := range sendQueueDepth {
			if err := hub.Send(context.Background(), nodeID, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Ensure{
					Ensure: &tunnelv1.EnsureInstance{OperationId: fmt.Sprintf("s2_fill_%d", i)},
				},
			}); err != nil {
				t.Fatalf("fill S2 queue %d: %v", i, err)
			}
		}
		blockedSend := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), propWaitTimeout)
			defer cancel()
			if s2.durable {
				blockedSend <- hub.Send(ctx, nodeID, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_Stop{
						Stop: &tunnelv1.StopInstance{
							OperationId:           "s2_overflow_sync",
							InstanceId:            "ins_1",
							RequireDurableStopAck: true,
						},
					},
				})
				return
			}
			blockedSend <- hub.Send(ctx, nodeID, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "s2_overflow_async"}},
			})
		}()
		s2.closeClient()
		_ = s2.waitConnectDone(t, "S2 full-queue disconnect")
		s2.cancelCtx()
		select {
		case err := <-blockedSend:
			if s2.durable {
				// Sync durable-stop must NEVER silently return nil when the session closes during queue drain.
				if !errors.Is(err, ErrNodeOffline) || !errors.Is(err, ErrExplicitRejection) {
					t.Fatalf("blocked sync Send on closing full-queue S2 = %v, want ErrExplicitRejection+ErrNodeOffline", err)
				}
			} else if err != nil && (!errors.Is(err, ErrNodeOffline) || !errors.Is(err, ErrExplicitRejection)) {
				// Async Send racing with concurrent close/drain may either see s.done or enqueue into the drained queue,
				// but must return promptly without blocking or unexpected error.
				t.Fatalf("blocked async Send on closing full-queue S2 = %v, want nil or ErrExplicitRejection+ErrNodeOffline", err)
			}
		case <-time.After(propWaitTimeout):
			t.Fatal("blocked Send on closing full-queue S2 hung")
		}

		// After S2 disconnect, every subsequent Send must immediately fail with ErrExplicitRejection+ErrNodeOffline.
		for range 5 {
			ctx, cancel := context.WithTimeout(context.Background(), propWaitTimeout)
			err := hub.Send(ctx, nodeID, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "after_s2_closed"}},
			})
			cancel()
			if !errors.Is(err, ErrNodeOffline) || !errors.Is(err, ErrExplicitRejection) {
				t.Fatalf("Send after S2 closed = %v, want ErrExplicitRejection+ErrNodeOffline", err)
			}
		}

		// An already-ended session with a full send buffer must still reject Send immediately without blocking.
		endedFull := &session{nodeID: nodeID, send: make(chan queuedControl, sendQueueDepth), done: make(chan struct{})}
		for range sendQueueDepth {
			endedFull.send <- queuedControl{msg: &tunnelv1.ControlMessage{}}
		}
		close(endedFull.done)
		hub.mu.Lock()
		hub.sessions[nodeID] = endedFull
		hub.mu.Unlock()
		for range 20 {
			ctx, cancel := context.WithTimeout(context.Background(), propWaitTimeout)
			err := hub.Send(ctx, nodeID, &tunnelv1.ControlMessage{
				Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "ended_full"}},
			})
			cancel()
			if !errors.Is(err, ErrNodeOffline) || !errors.Is(err, ErrExplicitRejection) {
				t.Fatalf("Send on full ended session = %v, want ErrExplicitRejection+ErrNodeOffline", err)
			}
		}
		hub.mu.Lock()
		delete(hub.sessions, nodeID)
		hub.mu.Unlock()

		// S2 disconnect must have released owner and fired exactly 1 NodeDisconnected for S2.
		if hub.Connected(nodeID) {
			t.Fatalf("node %s still connected after S2 closed", nodeID)
		}
		if _, ok, err := hub.Owner(context.Background(), nodeID); err != nil || ok {
			t.Fatalf("Owner(%s) after S2 disconnect = (present=%v, err=%v), want absent", nodeID, ok, err)
		}
		ds := handler.snapshotDisconnects()
		if len(ds) != 1 || ds[0].nodeID != nodeID || ds[0].sessionID != "S2" {
			t.Fatalf("NodeDisconnected after S2 disconnect = %+v, want single S2 event", ds)
		}
	})
}
