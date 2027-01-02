package oginit

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"

	"github.com/opengent7/opengent/server/internal/domain"
)

type projectionRevocation struct {
	Revoked            bool   `json:"revoked"`
	RunOpID            string `json:"run_op_id"`
	ConfigSeq          int64  `json:"config_seq"`
	PolicyGeneration   int64  `json:"policy_generation"`
	CapabilityRevision int64  `json:"capability_revision"`
}

func revokeProjection(p *domain.ManagedProjection) *projectionRevocation {
	return &projectionRevocation{
		Revoked: true, RunOpID: p.RunOpID, ConfigSeq: p.ConfigSeq,
		PolicyGeneration: p.PolicyGeneration, CapabilityRevision: p.CapabilityRevision,
	}
}

func (s *Server) revokeCapabilities(req *domain.CapabilityRevocation) Response {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	p := s.projection
	if req == nil || !req.Valid() || p == nil || req.BootEpoch != s.bootEpoch() ||
		req.RunOpID != s.drain.RunOpID() || req.RunOpID != p.RunOpID || req.ConfigSeq != p.ConfigSeq ||
		req.PolicyGeneration != p.PolicyGeneration || req.CapabilityRevision != p.CapabilityRevision {
		return Response{Stale: true, Error: "stale capability revocation"}
	}
	s.revokedProjection = revokeProjection(p)
	s.clearWarmDigest()
	if s.projectionPending == nil {
		s.markProjectionPending(p, "capabilities_revoked")
	}
	if err := writeProjectionRecord(managedProjectionPath(s.ManagedProjectionPath), s.revokedProjection); err != nil {
		return Response{Error: "cannot install capability revocation"}
	}
	return Response{OK: true, CapabilityRevocation: req}
}

func (s *Server) activeProjectionOnDisk() bool {
	raw, err := readProjectionRecord(s.ManagedProjectionPath)
	if err != nil {
		return false
	}
	want := s.projectionJSON
	if want == nil {
		want, err = json.Marshal(s.projection)
		if err != nil {
			return false
		}
	}
	return bytes.Equal(bytes.TrimSpace(raw), want)
}

func (s *Server) checkProjectionRevocation(req Request) error {
	if s.revokedProjection == nil && s.projection != nil && !s.activeProjectionOnDisk() {
		s.revokedProjection = revokeProjection(s.projection)
	}
	if s.revokedProjection == nil && s.projection == nil && s.ManagedPolicyPath != "" {
		raw, err := readProjectionRecord(s.ManagedProjectionPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			var record projectionRevocation
			if json.Unmarshal(raw, &record) != nil || record.RunOpID == "" || record.ConfigSeq <= 0 || record.PolicyGeneration <= 0 || record.CapabilityRevision < 0 {
				return errors.New("invalid managed projection record")
			}
			if record.Revoked {
				s.revokedProjection = &record
			} else if _, err := loadManagedProjectionFile(s.ManagedProjectionPath); err != nil {
				return err
			}
		}
	}
	prev := s.revokedProjection
	if prev == nil {
		return nil
	}
	p := req.ManagedProjection
	if req.Op != OpStartRuntime || (req.AllowWarm && !req.WarmOrReserveOnly) || p == nil ||
		p.ConfigSeq <= prev.ConfigSeq || p.PolicyGeneration < prev.PolicyGeneration ||
		p.CapabilityRevision < prev.CapabilityRevision ||
		(p.PolicyGeneration == prev.PolicyGeneration && p.CapabilityRevision == prev.CapabilityRevision) {
		return errors.New("revoked capabilities require a newer cold start")
	}
	return nil
}
