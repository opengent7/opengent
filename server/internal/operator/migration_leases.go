package operator

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const DefaultMigrationLeaseConfigMap = "opengent-operator-migration-leases"

type (
	MigrationLeaseRecord      = migrationlease.Record
	MigrationLeaseWALSnapshot = migrationlease.WALSnapshot
	MigrationLeaseWALStore    = migrationlease.WALStore
	MigrationLeaseStore       = migrationlease.Store
	StorageSealProber         = migrationlease.StorageSealProber
)

func NewMigrationLeaseStore() *MigrationLeaseStore {
	return migrationlease.NewStore("operator", migrationlease.WithTrackK8sUIDs())
}

type ConfigMapMigrationLeaseWALStore struct {
	client    client.Client
	reader    client.Reader
	namespace string
	name      string

	mu        sync.Mutex
	leaderCtx context.Context //nolint:containedctx // leader-lease lifecycle context bound to active leadership term
	lastCM    *corev1.ConfigMap
}

func (*ConfigMapMigrationLeaseWALStore) BorrowedSnapshotWAL() {}

func (s *ConfigMapMigrationLeaseWALStore) VerifyNoOpPersisted(context.Context) (bool, error) {
	if s == nil {
		return true, nil
	}
	s.mu.Lock()
	lctx := s.leaderCtx
	s.mu.Unlock()
	if lctx != nil && lctx.Err() != nil {
		return false, lctx.Err()
	}
	return true, nil
}

func NewConfigMapMigrationLeaseWALStore(c client.Client, reader client.Reader, namespace, name string) *ConfigMapMigrationLeaseWALStore {
	if reader == nil {
		reader = c
	}
	if name == "" {
		name = DefaultMigrationLeaseConfigMap
	}
	return &ConfigMapMigrationLeaseWALStore{client: c, reader: reader, namespace: namespace, name: name}
}

func (s *ConfigMapMigrationLeaseWALStore) WithLeaderContext(ctx context.Context) *ConfigMapMigrationLeaseWALStore {
	s.mu.Lock()
	s.leaderCtx = ctx
	s.mu.Unlock()
	return s
}

func (s *ConfigMapMigrationLeaseWALStore) Load(ctx context.Context) (MigrationLeaseWALSnapshot, error) {
	if s == nil || s.reader == nil {
		return MigrationLeaseWALSnapshot{}, nil
	}
	var cm corev1.ConfigMap
	err := s.reader.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
	if apierrors.IsNotFound(err) {
		s.mu.Lock()
		s.lastCM = nil
		s.mu.Unlock()
		return MigrationLeaseWALSnapshot{}, nil
	}
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	s.mu.Lock()
	s.lastCM = cm.DeepCopy()
	s.mu.Unlock()
	raw := cm.Data[migrationlease.WALFileName]
	if raw == "" {
		return MigrationLeaseWALSnapshot{}, nil
	}
	var snap MigrationLeaseWALSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	return snap, nil
}

func (s *ConfigMapMigrationLeaseWALStore) Save(ctx context.Context, snap MigrationLeaseWALSnapshot) error {
	if s == nil || s.client == nil {
		return nil
	}
	s.mu.Lock()
	lctx := s.leaderCtx
	cached := s.lastCM
	if cached != nil {
		cached = cached.DeepCopy()
	}
	s.mu.Unlock()
	if lctx != nil && lctx.Err() != nil {
		return lctx.Err()
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	rawStr := string(raw)
	if cached != nil {
		if cached.Data == nil {
			cached.Data = map[string]string{}
		}
		cached.Data[migrationlease.WALFileName] = rawStr
		uerr := s.client.Update(ctx, cached)
		if uerr == nil {
			s.mu.Lock()
			s.lastCM = cached.DeepCopy()
			s.mu.Unlock()
			return nil
		}
		if !apierrors.IsConflict(uerr) && !apierrors.IsNotFound(uerr) {
			return uerr
		}
		s.mu.Lock()
		s.lastCM = nil
		s.mu.Unlock()
	}
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var cm corev1.ConfigMap
		err = s.reader.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
		if apierrors.IsNotFound(err) {
			cm = corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: s.namespace, Name: s.name},
				Data:       map[string]string{migrationlease.WALFileName: rawStr},
			}
			cerr := s.client.Create(ctx, &cm)
			if apierrors.IsAlreadyExists(cerr) {
				continue
			}
			if cerr != nil {
				return cerr
			}
			s.mu.Lock()
			s.lastCM = cm.DeepCopy()
			s.mu.Unlock()
			return nil
		}
		if err != nil {
			return err
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[migrationlease.WALFileName] = rawStr
		uerr := s.client.Update(ctx, &cm)
		if apierrors.IsConflict(uerr) {
			continue
		}
		if uerr != nil {
			return uerr
		}
		s.mu.Lock()
		s.lastCM = cm.DeepCopy()
		s.mu.Unlock()
		return nil
	}
	return errors.New("update migration lease configmap: too many conflicts")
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
	ReleaseSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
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
	if ctx.Err() != nil {
		return
	}
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return
	}
	sctx := ctx
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second {
		var cancel context.CancelFunc
		sctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	_ = s.Send(sctx, msg)
}

func (a *Agent) SetMigrationLeaseStore(ctx context.Context, wal MigrationLeaseWALStore) error {
	store := a.ensureMigrationLeases()
	return store.LoadFromStore(ctx, wal)
}

func (a *Agent) handleSyncMigrationLease(ctx context.Context, msg *tunnelv1.SyncMigrationLease) {
	if msg == nil {
		return
	}
	a.sendMigrationMsg(ctx, migrationlease.HandleSync(ctx, a.ensureMigrationLeases(), msg))
}

func (a *Agent) handleProbeInstanceStorageSeal(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) {
	if req == nil {
		return
	}
	a.mu.Lock()
	prober := a.sealProber
	a.mu.Unlock()
	a.sendMigrationMsg(ctx, migrationlease.HandleProbe(ctx, prober, "k8s_readonly_probe", req))
}

func (a *Agent) handleVerifySourceVolumeSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) {
	if req == nil {
		return
	}
	a.mu.Lock()
	sealer := a.volumeSealer
	a.mu.Unlock()
	msg := migrationlease.HandleVerifySeal(a.ensureMigrationLeases(), req, sealer != nil, func(leaseRec MigrationLeaseRecord, out *tunnelv1.OperationResult) {
		switch req.GetAction() {
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE:
			rep, err := sealer.AcquireSeal(ctx, req)
			applyOperatorSealReport(out, rep, err)
			enforceOperatorSealIdentity(out, leaseRec, rep)
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST:
			rep, err := sealer.VerifyDigest(ctx, req)
			applyOperatorSealReport(out, rep, err)
			enforceOperatorSealIdentity(out, leaseRec, rep)
			if out.Ok && req.GetExpectedVolumeDigest() != "" && rep.VolumeTreeDigest != req.GetExpectedVolumeDigest() {
				out.Ok = false
				out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
				out.Message = "source PVC digest diverged from sealed baseline"
			}
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE:
			rep, err := sealer.ReleaseSeal(ctx, req)
			applyOperatorSealReport(out, rep, err)
			if !out.Ok && out.ErrorCode == "SOURCE_SEAL_ERROR" {
				out.ErrorCode = "SOURCE_SEAL_RELEASE_FAILED"
			}
			enforceOperatorSealIdentity(out, leaseRec, rep)
		default:
			out.Ok = false
			out.ErrorCode = "INVALID_SOURCE_SEAL_ACTION"
			out.Message = "unsupported source seal action"
		}
	})
	a.sendMigrationMsg(ctx, msg)
}

func enforceOperatorSealIdentity(out *tunnelv1.OperationResult, leaseRec MigrationLeaseRecord, rep SourceVolumeSealReport) {
	if !out.Ok {
		return
	}
	if (leaseRec.ExpectedCRUID != "" && rep.SealedCRUID != leaseRec.ExpectedCRUID) ||
		(leaseRec.ExpectedPVCUID != "" && rep.SealedPVCUID != leaseRec.ExpectedPVCUID) ||
		(leaseRec.ExpectedPodUID != "" && rep.SealedPodUID != leaseRec.ExpectedPodUID) {
		out.Ok = false
		out.ErrorCode = "SOURCE_IDENTITY_MISMATCH"
		out.Message = "sealed K8s resource UID diverged from active migration lease"
	}
}

func applyOperatorSealReport(out *tunnelv1.OperationResult, rep SourceVolumeSealReport, err error) {
	out.VolumeTreeDigest = rep.VolumeTreeDigest
	out.SourceVolumeReadOnlySealed = rep.ReadOnlySealed
	out.SealAllVolumesUnmodified = rep.AllVolumesUnmod
	out.SealedCrUid = rep.SealedCRUID
	out.SealedPvcUid = rep.SealedPVCUID
	out.SealedPodUid = rep.SealedPodUID
	migrationlease.ApplySealStatus(out, rep.IdentityMismatch, rep.PostCutoverMod, rep.ErrorCode, rep.ErrorMessage, err)
}
