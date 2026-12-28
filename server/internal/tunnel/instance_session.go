package tunnel

import (
	"context"
	"fmt"
	"hash/crc32"
	"sync"
	"time"

	"google.golang.org/grpc/peer"
)

type InstanceSessionValidator interface {
	ValidateInstanceTunnel(ctx context.Context, id, serial string) error
	ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error
}

type InstanceBindingSessionValidator interface {
	ValidateInstanceTunnelWithBinding(ctx context.Context, id, serial, bindingClaim string) error
	ClaimInstanceTunnelWithBinding(ctx context.Context, id, serial, bindingClaim string, publish func() error) error
}

type InstanceReadyHandler interface {
	InstanceReady(ctx context.Context, instanceID string)
}

var errInstanceSessionStale = fmt.Errorf("%w: %w: instance session is no longer current", ErrExplicitRejection, ErrNodeOffline)

func (s *session) matchesPeer(ctx context.Context, serial string, instance bool) bool {
	p, ok := peer.FromContext(ctx)
	return s.instance == instance && s.certSerial == serial && (!instance || (ok && s.transport == p))
}

func (h *Hub) instanceLock(id string) *sync.Mutex {
	return &h.instanceLocks[crc32.ChecksumIEEE([]byte(id))%uint32(len(h.instanceLocks))]
}

func (h *Hub) tracksOwners() bool {
	return h.cfg.Owners != nil && h.cfg.Self != ""
}

func (h *Hub) activateInstance(ctx context.Context, s *session) error {
	guard := h.instanceLock(s.nodeID)
	guard.Lock()
	defer guard.Unlock()
	ctx, cancel := context.WithTimeout(ctx, ownerOpTimeout)
	defer cancel()
	publish := func() error {
		if !h.tracksOwners() {
			return nil
		}
		return h.cfg.Owners.Set(ctx, ownerKey(s.nodeID), h.cfg.Self, h.cfg.OwnerTTL)
	}
	if validator, ok := h.cfg.Instances.(InstanceBindingSessionValidator); ok {
		if err := validator.ClaimInstanceTunnelWithBinding(ctx, s.nodeID, s.certSerial, s.certBinding, publish); err != nil {
			return err
		}
	} else if validator, ok := h.cfg.Instances.(InstanceSessionValidator); ok {
		if err := validator.ClaimInstanceTunnel(ctx, s.nodeID, s.certSerial, publish); err != nil {
			return err
		}
	} else if err := publish(); err != nil {
		return err
	}
	h.install(s)
	return nil
}

func (h *Hub) releaseInstance(ctx context.Context, id string) {
	guard := h.instanceLock(id)
	guard.Lock()
	defer guard.Unlock()
	if h.Connected(id) {
		return
	}
	if h.cfg.Egress != nil {
		h.cfg.Egress.Forget(id)
	}
	if h.tracksOwners() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ownerOpTimeout)
		defer cancel()
		if _, err := h.cfg.Owners.CompareAndDelete(ctx, ownerKey(id), h.cfg.Self); err != nil {
			h.cfg.Logger.WarnContext(ctx, "release instance tunnel owner failed", "instance_id", id)
		}
	}
}

func (h *Hub) checkInstanceSession(ctx context.Context, s *session, keepAlive bool) error {
	if !s.instance {
		return nil
	}
	select {
	case <-s.done:
		return errInstanceSessionStale
	default:
	}
	replacement := s.replacement.Load()
	if replacement != nil && !keepAlive {
		return errInstanceSessionStale
	}
	if !s.certExpiresAt.IsZero() && !time.Now().Before(s.certExpiresAt) {
		if ctx.Err() == nil {
			s.cancel()
		}
		return errInstanceSessionStale
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var err error
	if validator, ok := h.cfg.Instances.(InstanceBindingSessionValidator); ok {
		serial := s.certSerial
		if replacement != nil {
			serial = *replacement
		}
		err = validator.ValidateInstanceTunnelWithBinding(checkCtx, s.nodeID, serial, s.certBinding)
	} else if validator, ok := h.cfg.Instances.(InstanceSessionValidator); ok {
		serial := s.certSerial
		if replacement != nil {
			serial = *replacement
		}
		err = validator.ValidateInstanceTunnel(checkCtx, s.nodeID, serial)
	}
	if err == nil {
		err = h.checkInstanceOwner(checkCtx, s, keepAlive)
	}
	if err != nil || (!s.certExpiresAt.IsZero() && !time.Now().Before(s.certExpiresAt)) {
		if ctx.Err() == nil {
			s.cancel()
		} else if err != nil {
			return ctx.Err()
		}
		return errInstanceSessionStale
	}
	h.mu.RLock()
	current := h.sessions[s.nodeID] == s
	h.mu.RUnlock()
	if !current || (s.replacement.Load() != nil && !keepAlive) {
		return errInstanceSessionStale
	}
	select {
	case <-s.done:
		return errInstanceSessionStale
	default:
		return ctx.Err()
	}
}

func (h *Hub) checkInstanceOwner(ctx context.Context, s *session, keepAlive bool) error {
	if !h.tracksOwners() {
		return nil
	}
	var ok bool
	var err error
	if keepAlive {
		ok, err = h.cfg.Owners.CompareAndExpire(ctx, ownerKey(s.nodeID), h.cfg.Self, h.cfg.OwnerTTL)
	} else {
		var owner string
		owner, ok, err = h.Owner(ctx, s.nodeID)
		ok = ok && owner == h.cfg.Self
	}
	if err != nil || !ok {
		return errInstanceSessionStale
	}
	return nil
}

func (h *Hub) watchInstance(ctx context.Context, s *session) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(max(time.Millisecond, min(2*time.Second, h.cfg.OwnerTTL/3)))
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := h.checkInstanceSession(ctx, s, true); err != nil {
					s.cancel()
					return
				}
			}
		}
	}()
	return done
}
