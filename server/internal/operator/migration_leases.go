package operator

import (
	"context"
	"errors"
	"sync"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type MigrationLeaseRecord struct {
	LeaseID                string
	MigrationID            string
	InstanceID             string
	Role                   tunnelv1.MigrationLeaseRole
	FenceSeq               uint64
	ExpectedDataGeneration int32
	ExpectedDataOwnerOpID  string
	ExpectedCRUID          string
	ExpectedPVCUID         string
	ExpectedPodUID         string
	UpdatedAt              time.Time
}

type MigrationLeaseStore struct {
	mu            sync.RWMutex
	leases        map[string]map[string]*MigrationLeaseRecord
	revokedFences map[string]map[string]uint64
}

func NewMigrationLeaseStore() *MigrationLeaseStore {
	return &MigrationLeaseStore{
		leases:        map[string]map[string]*MigrationLeaseRecord{},
		revokedFences: map[string]map[string]uint64{},
	}
}

func (s *MigrationLeaseStore) Sync(req *tunnelv1.SyncMigrationLease) error {
	if req == nil || req.GetInstanceId() == "" || req.GetMigrationLeaseId() == "" || req.GetMigrationFenceSeq() == 0 {
		return errors.New("instance_id, migration_lease_id, and positive migration_fence_seq are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	instID, leaseID, fenceSeq := req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq()
	var existingFence uint64
	if byLease := s.leases[instID]; byLease != nil && byLease[leaseID] != nil {
		existingFence = byLease[leaseID].FenceSeq
	}
	var revokedFence uint64
	if byRev := s.revokedFences[instID]; byRev != nil {
		revokedFence = byRev[leaseID]
	}
	if req.GetRevoke() {
		if fenceSeq < existingFence || fenceSeq < revokedFence {
			return errors.New("STALE_MIGRATION_FENCE_SEQ")
		}
		if byLease := s.leases[instID]; byLease != nil {
			delete(byLease, leaseID)
			if len(byLease) == 0 {
				delete(s.leases, instID)
			}
		}
		if s.revokedFences[instID] == nil {
			s.revokedFences[instID] = map[string]uint64{}
		}
		s.revokedFences[instID][leaseID] = fenceSeq
		return nil
	}
	if fenceSeq < existingFence || fenceSeq <= revokedFence {
		return errors.New("STALE_MIGRATION_FENCE_SEQ")
	}
	byLease := s.leases[instID]
	if byLease == nil {
		byLease = map[string]*MigrationLeaseRecord{}
		s.leases[instID] = byLease
	}
	byLease[leaseID] = &MigrationLeaseRecord{
		LeaseID:                leaseID,
		MigrationID:            req.GetMigrationId(),
		InstanceID:             instID,
		Role:                   req.GetMigrationLeaseRole(),
		FenceSeq:               fenceSeq,
		ExpectedDataGeneration: req.GetExpectedDataGeneration(),
		ExpectedDataOwnerOpID:  req.GetExpectedDataOwnerOpId(),
		ExpectedCRUID:          req.GetExpectedCrUid(),
		ExpectedPVCUID:         req.GetExpectedPvcUid(),
		ExpectedPodUID:         req.GetExpectedPodUid(),
		UpdatedAt:              time.Now().UTC(),
	}
	return nil
}

func (s *MigrationLeaseStore) Get(instanceID, leaseID string) (MigrationLeaseRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if byLease := s.leases[instanceID]; byLease != nil {
		if rec := byLease[leaseID]; rec != nil {
			return *rec, true
		}
	}
	return MigrationLeaseRecord{}, false
}

type StorageSealProber interface {
	InspectInstanceResourcesReadOnly(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) (*tunnelv1.ProbeInstanceStorageSealResponse, error)
}

type SourceVolumeSealReport struct {
	VolumeTreeDigest string
	ReadOnlySealed   bool
	AllVolumesUnmod  bool
	SealedCRUID      string
	SealedPVCUID     string
	SealedPodUID     string
	IdentityMismatch bool
	PostCutoverMod   bool
	ErrorCode        string
	ErrorMessage     string
}

type SourceVolumeSealer interface {
	AcquireSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
	VerifyDigest(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
	ReleaseSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) error
}

func (a *Agent) SetMigrationHandlers(prober StorageSealProber, sealer SourceVolumeSealer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sealProber = prober
	a.volumeSealer = sealer
}

func (a *Agent) ensureMigrationLeases() *MigrationLeaseStore {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.migrationLeases == nil {
		a.migrationLeases = NewMigrationLeaseStore()
	}
	return a.migrationLeases
}

func (a *Agent) sendMigrationMsg(ctx context.Context, msg *tunnelv1.AgentMessage) {
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = s.Send(sctx, msg)
}

func (a *Agent) handleSyncMigrationLease(ctx context.Context, msg *tunnelv1.SyncMigrationLease) {
	if msg == nil {
		return
	}
	err := a.ensureMigrationLeases().Sync(msg)
	res := &tunnelv1.SyncMigrationLeaseResult{
		RequestId: msg.GetRequestId(),
		Ok:        err == nil,
	}
	if err != nil {
		res.ErrorCode = "MIGRATION_LEASE_SYNC_FAILED"
		res.Message = err.Error()
	}
	a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{SyncMigrationLeaseResult: res},
	})
}

func (a *Agent) handleProbeInstanceStorageSeal(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) {
	if req == nil {
		return
	}
	a.mu.Lock()
	prober := a.sealProber
	a.mu.Unlock()
	var resp *tunnelv1.ProbeInstanceStorageSealResponse
	if prober == nil {
		resp = &tunnelv1.ProbeInstanceStorageSealResponse{
			RequestId:       req.GetRequestId(),
			Ok:              true,
			StorageSealMode: "k8s_readonly_probe",
		}
	} else {
		var err error
		resp, err = prober.InspectInstanceResourcesReadOnly(ctx, req)
		if err != nil || resp == nil {
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			resp = &tunnelv1.ProbeInstanceStorageSealResponse{
				RequestId: req.GetRequestId(),
				Ok:        false,
				ErrorCode: "PROBE_FAILED: " + msg,
			}
		} else {
			resp.RequestId = req.GetRequestId()
		}
	}
	a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_ProbeInstanceStorageSealResult{ProbeInstanceStorageSealResult: resp},
	})
}

func (a *Agent) handleVerifySourceVolumeSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) {
	if req == nil {
		return
	}
	a.mu.Lock()
	sealer := a.volumeSealer
	a.mu.Unlock()
	out := &tunnelv1.OperationResult{
		OperationId:        req.GetOperationId(),
		MigrationId:        req.GetMigrationId(),
		MigrationLeaseRole: req.GetMigrationLeaseRole(),
		MigrationFenceSeq:  req.GetMigrationFenceSeq(),
	}
	if sealer == nil {
		out.Ok = false
		out.ErrorCode = "SOURCE_SEAL_UNSUPPORTED"
		out.Message = "source volume sealer not configured on operator"
	} else {
		switch req.GetAction() {
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE:
			rep, err := sealer.AcquireSeal(ctx, req)
			applyOperatorSealReport(out, rep, err)
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST:
			rep, err := sealer.VerifyDigest(ctx, req)
			applyOperatorSealReport(out, rep, err)
			if out.Ok && req.GetExpectedVolumeDigest() != "" && rep.VolumeTreeDigest != req.GetExpectedVolumeDigest() {
				out.Ok = false
				out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
				out.Message = "source PVC digest diverged from sealed baseline"
			}
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE:
			if err := sealer.ReleaseSeal(ctx, req); err != nil {
				out.Ok = false
				out.ErrorCode = "SOURCE_SEAL_RELEASE_FAILED"
				out.Message = err.Error()
			} else {
				out.Ok = true
			}
		default:
			out.Ok = false
			out.ErrorCode = "INVALID_SOURCE_SEAL_ACTION"
			out.Message = "unsupported source seal action"
		}
	}
	a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Result{Result: out},
	})
}

func applyOperatorSealReport(out *tunnelv1.OperationResult, rep SourceVolumeSealReport, err error) {
	out.VolumeTreeDigest = rep.VolumeTreeDigest
	out.SourceVolumeReadOnlySealed = rep.ReadOnlySealed
	out.SealAllVolumesUnmodified = rep.AllVolumesUnmod
	out.SealedCrUid = rep.SealedCRUID
	out.SealedPvcUid = rep.SealedPVCUID
	out.SealedPodUid = rep.SealedPodUID
	if rep.IdentityMismatch {
		out.Ok = false
		out.ErrorCode = "SOURCE_IDENTITY_MISMATCH"
		out.Message = rep.ErrorMessage
		return
	}
	if rep.PostCutoverMod {
		out.Ok = false
		out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
		out.Message = rep.ErrorMessage
		return
	}
	if err != nil {
		out.Ok = false
		out.ErrorCode = rep.ErrorCode
		if out.ErrorCode == "" {
			out.ErrorCode = "SOURCE_SEAL_ERROR"
		}
		out.Message = err.Error()
		return
	}
	out.Ok = true
}
