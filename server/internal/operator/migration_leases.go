package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	DefaultMigrationLeaseConfigMap  = "opengent-operator-migration-leases"
	currentMigrationLeaseWALVersion = 1
)

var ErrMigrationLeaseWALFenced = errors.New("operator migration lease WAL fenced by newer leader")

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

type fencedConfigMapWALPayload struct {
	Version               int                                         `json:"version"`
	Epoch                 int64                                       `json:"epoch,omitempty"`
	FenceID               string                                      `json:"fence_id,omitempty"`
	ActiveMigrationLeases map[string]map[string]*MigrationLeaseRecord `json:"active_migration_leases"`
	RevokedFences         map[string]map[string]uint64                `json:"revoked_fences,omitempty"`
}

func (p fencedConfigMapWALPayload) toWALSnapshot() MigrationLeaseWALSnapshot {
	return MigrationLeaseWALSnapshot{
		Version:               p.Version,
		ActiveMigrationLeases: p.ActiveMigrationLeases,
		RevokedFences:         p.RevokedFences,
	}
}

func decodeMigrationLeaseWALSnapshot(raw []byte) (fencedConfigMapWALPayload, error) {
	if len(raw) == 0 {
		return fencedConfigMapWALPayload{}, errors.New("migration lease WAL payload is empty")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fencedConfigMapWALPayload{}, errors.New("migration lease WAL payload is whitespace-only")
	}
	if trimmed[0] != '{' {
		return fencedConfigMapWALPayload{}, errors.New("top-level JSON value must be an object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var payload fencedConfigMapWALPayload
	if err := dec.Decode(&payload); err != nil {
		return fencedConfigMapWALPayload{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return fencedConfigMapWALPayload{}, errors.New("unexpected trailing data in migration lease WAL JSON")
	}
	if payload.Version != currentMigrationLeaseWALVersion {
		return fencedConfigMapWALPayload{}, fmt.Errorf("unsupported migration lease WAL version %d", payload.Version)
	}
	if payload.Epoch < 0 || (payload.Epoch == 0) != (payload.FenceID == "") {
		return fencedConfigMapWALPayload{}, fmt.Errorf("inconsistent migration lease WAL fence metadata (epoch=%d fence_id=%q)", payload.Epoch, payload.FenceID)
	}
	if err := migrationlease.ValidateWALSnapshot(payload.toWALSnapshot()); err != nil {
		return fencedConfigMapWALPayload{}, err
	}
	return payload, nil
}

type ConfigMapMigrationLeaseWALStore struct {
	client    client.Client
	reader    client.Reader
	namespace string
	name      string

	mu           sync.Mutex
	leaderCtx    context.Context //nolint:containedctx // leader-lease lifecycle context bound to active leadership term
	epoch        int64
	fenceID      string
	cmUID        types.UID
	lastSavedRaw string
	cachedCM     *corev1.ConfigMap
}

var (
	_ migrationlease.WALStore            = (*ConfigMapMigrationLeaseWALStore)(nil)
	_ migrationlease.BorrowedSnapshotWAL = (*ConfigMapMigrationLeaseWALStore)(nil)
	_ migrationlease.NoOpPersistVerifier = (*ConfigMapMigrationLeaseWALStore)(nil)
)

func (*ConfigMapMigrationLeaseWALStore) BorrowedSnapshotWAL() {}

func (s *ConfigMapMigrationLeaseWALStore) currentLeaderContext() context.Context {
	s.mu.Lock()
	lctx := s.leaderCtx
	s.mu.Unlock()
	if lctx == nil {
		return context.Background()
	}
	return lctx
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

func (s *ConfigMapMigrationLeaseWALStore) effectiveContext(ctx context.Context) (context.Context, func()) {
	lctx := s.currentLeaderContext()
	if ctx == nil {
		return lctx, func() {}
	}
	if lctx.Err() != nil {
		return lctx, func() {}
	}
	if ctx.Err() != nil || lctx == context.Background() || lctx == ctx {
		return ctx, func() {}
	}
	derived, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(lctx, cancel)
	return derived, func() {
		stop()
		cancel()
	}
}

func (s *ConfigMapMigrationLeaseWALStore) Load(ctx context.Context) (MigrationLeaseWALSnapshot, error) {
	if s == nil || s.reader == nil {
		return MigrationLeaseWALSnapshot{}, nil
	}
	loadCtx, cleanup := s.effectiveContext(ctx)
	defer cleanup()
	if err := loadCtx.Err(); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	fenceID, err := newResultStoreFenceID()
	if err != nil {
		return MigrationLeaseWALSnapshot{}, fmt.Errorf("generate migration lease WAL fence id: %w", err)
	}
	const maxAttempts = 6
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var cm corev1.ConfigMap
		err := s.reader.Get(loadCtx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
		if apierrors.IsNotFound(err) {
			initial := fencedConfigMapWALPayload{Version: 1, Epoch: 1, FenceID: fenceID}
			raw, merr := json.Marshal(initial)
			if merr != nil {
				return MigrationLeaseWALSnapshot{}, fmt.Errorf("encode initial migration lease WAL configmap: %w", merr)
			}
			rawStr := string(raw)
			created := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: s.namespace, Name: s.name},
				Data:       map[string]string{migrationlease.WALFileName: rawStr},
			}
			if cerr := s.client.Create(loadCtx, created); cerr != nil {
				if apierrors.IsAlreadyExists(cerr) {
					continue
				}
				return MigrationLeaseWALSnapshot{}, fmt.Errorf("create migration lease WAL configmap %s/%s: %w", s.namespace, s.name, cerr)
			}
			s.mu.Lock()
			s.epoch = 1
			s.fenceID = fenceID
			s.cmUID = created.UID
			s.lastSavedRaw = rawStr
			s.cachedCM = created.DeepCopy()
			s.mu.Unlock()
			return MigrationLeaseWALSnapshot{}, nil
		}
		if err != nil {
			return MigrationLeaseWALSnapshot{}, err
		}
		cmRaw, hasKey := cm.Data[migrationlease.WALFileName]
		var payload fencedConfigMapWALPayload
		if !hasKey || cmRaw == "" {
			payload = fencedConfigMapWALPayload{Version: currentMigrationLeaseWALVersion}
		} else {
			var derr error
			payload, derr = decodeMigrationLeaseWALSnapshot([]byte(cmRaw))
			if derr != nil {
				return MigrationLeaseWALSnapshot{}, fmt.Errorf("decode migration lease WAL configmap %s/%s: %w", s.namespace, s.name, derr)
			}
		}
		newEpoch := payload.Epoch + 1
		if newEpoch <= 0 {
			newEpoch = 1
		}
		payload.Version = currentMigrationLeaseWALVersion
		payload.Epoch = newEpoch
		payload.FenceID = fenceID
		raw, merr := json.Marshal(payload)
		if merr != nil {
			return MigrationLeaseWALSnapshot{}, fmt.Errorf("encode fenced migration lease WAL configmap: %w", merr)
		}
		rawStr := string(raw)
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[migrationlease.WALFileName] = rawStr
		if uerr := s.client.Update(loadCtx, &cm); uerr != nil {
			if apierrors.IsConflict(uerr) {
				continue
			}
			return MigrationLeaseWALSnapshot{}, fmt.Errorf("fence migration lease WAL configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
		s.mu.Lock()
		s.epoch = newEpoch
		s.fenceID = fenceID
		s.cmUID = cm.UID
		s.lastSavedRaw = rawStr
		s.cachedCM = cm.DeepCopy()
		s.mu.Unlock()
		return payload.toWALSnapshot(), nil
	}
	return MigrationLeaseWALSnapshot{}, fmt.Errorf("fence migration lease WAL configmap %s/%s: too many conflicts", s.namespace, s.name)
}

func (s *ConfigMapMigrationLeaseWALStore) VerifyNoOpPersisted(ctx context.Context) (bool, error) {
	if s == nil || s.reader == nil {
		return true, nil
	}
	readCtx, cleanup := s.effectiveContext(ctx)
	defer cleanup()
	if err := readCtx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	myEpoch := s.epoch
	myFenceID := s.fenceID
	myUID := s.cmUID
	lastSavedRaw := s.lastSavedRaw
	s.mu.Unlock()
	if myEpoch <= 0 || myFenceID == "" {
		return false, errors.New("operator migration lease WAL used before Load")
	}
	var cm corev1.ConfigMap
	err := s.reader.Get(readCtx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
	if apierrors.IsNotFound(err) {
		return false, fmt.Errorf("%w: configmap %s/%s not found", ErrMigrationLeaseWALFenced, s.namespace, s.name)
	}
	if err != nil {
		return false, fmt.Errorf("get migration lease WAL configmap %s/%s: %w", s.namespace, s.name, err)
	}
	if myUID != "" && cm.UID != myUID {
		return false, fmt.Errorf("%w: configmap UID changed (%s != %s)", ErrMigrationLeaseWALFenced, cm.UID, myUID)
	}
	cmRaw, hasKey := cm.Data[migrationlease.WALFileName]
	if !hasKey || cmRaw == "" {
		return false, fmt.Errorf("%w: configmap %s/%s missing WAL payload", ErrMigrationLeaseWALFenced, s.namespace, s.name)
	}
	if lastSavedRaw != "" && cmRaw == lastSavedRaw {
		return true, nil
	}
	existing, derr := decodeMigrationLeaseWALSnapshot([]byte(cmRaw))
	if derr != nil {
		return false, fmt.Errorf("decode migration lease WAL configmap %s/%s: %w", s.namespace, s.name, derr)
	}
	if existing.Epoch != myEpoch || existing.FenceID != myFenceID {
		return false, fmt.Errorf("%w: local (%d/%s) != remote (%d/%s)", ErrMigrationLeaseWALFenced, myEpoch, myFenceID, existing.Epoch, existing.FenceID)
	}
	return false, nil
}

func (s *ConfigMapMigrationLeaseWALStore) clearCacheIfMatching(epoch int64, fenceID string) {
	s.mu.Lock()
	if s.epoch == epoch && s.fenceID == fenceID {
		s.cachedCM = nil
		s.lastSavedRaw = ""
	}
	s.mu.Unlock()
}

func (s *ConfigMapMigrationLeaseWALStore) updateCacheIfMatching(epoch int64, fenceID, rawStr string, cm *corev1.ConfigMap) {
	s.mu.Lock()
	if s.epoch == epoch && s.fenceID == fenceID {
		s.lastSavedRaw = rawStr
		if cm != nil {
			s.cachedCM = cm.DeepCopy()
		}
	}
	s.mu.Unlock()
}

func (s *ConfigMapMigrationLeaseWALStore) Save(ctx context.Context, snap MigrationLeaseWALSnapshot) error {
	if s == nil || s.client == nil {
		return nil
	}
	saveCtx, cleanup := s.effectiveContext(ctx)
	defer cleanup()
	if err := saveCtx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	myEpoch := s.epoch
	myFenceID := s.fenceID
	myUID := s.cmUID
	lastSavedRaw := s.lastSavedRaw
	var cached *corev1.ConfigMap
	if s.cachedCM != nil {
		cached = s.cachedCM.DeepCopy()
	}
	s.mu.Unlock()
	if myEpoch <= 0 || myFenceID == "" {
		return errors.New("operator migration lease WAL used before Load")
	}
	version := snap.Version
	if version == 0 {
		version = 1
	}
	payload := fencedConfigMapWALPayload{
		Version:               version,
		Epoch:                 myEpoch,
		FenceID:               myFenceID,
		ActiveMigrationLeases: snap.ActiveMigrationLeases,
		RevokedFences:         snap.RevokedFences,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	rawStr := string(raw)
	if cached != nil && cached.ResourceVersion != "" && rawStr != lastSavedRaw {
		if err := saveCtx.Err(); err != nil {
			return err
		}
		if cached.Data == nil {
			cached.Data = map[string]string{}
		}
		cached.Data[migrationlease.WALFileName] = rawStr
		uerr := s.client.Update(saveCtx, cached)
		if uerr == nil {
			s.updateCacheIfMatching(myEpoch, myFenceID, rawStr, cached)
			return nil
		}
		s.clearCacheIfMatching(myEpoch, myFenceID)
		lastSavedRaw = ""
		if apierrors.IsNotFound(uerr) {
			return fmt.Errorf("%w: configmap %s/%s deleted during update", ErrMigrationLeaseWALFenced, s.namespace, s.name)
		}
		if !apierrors.IsConflict(uerr) && !apierrors.IsInvalid(uerr) {
			return fmt.Errorf("update migration lease WAL configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
	}
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := saveCtx.Err(); err != nil {
			return err
		}
		var cm corev1.ConfigMap
		err = s.reader.Get(saveCtx, client.ObjectKey{Namespace: s.namespace, Name: s.name}, &cm)
		if apierrors.IsNotFound(err) {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			return fmt.Errorf("%w: configmap %s/%s not found", ErrMigrationLeaseWALFenced, s.namespace, s.name)
		}
		if err != nil {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			return fmt.Errorf("get migration lease WAL configmap %s/%s: %w", s.namespace, s.name, err)
		}
		if myUID != "" && cm.UID != myUID {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			return fmt.Errorf("%w: configmap UID changed (%s != %s)", ErrMigrationLeaseWALFenced, cm.UID, myUID)
		}
		cmRaw, hasKey := cm.Data[migrationlease.WALFileName]
		if !hasKey || cmRaw == "" {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			return fmt.Errorf("%w: configmap %s/%s missing WAL payload", ErrMigrationLeaseWALFenced, s.namespace, s.name)
		}
		if cmRaw == rawStr {
			s.updateCacheIfMatching(myEpoch, myFenceID, rawStr, &cm)
			return nil
		}
		if lastSavedRaw == "" || cmRaw != lastSavedRaw {
			existing, derr := decodeMigrationLeaseWALSnapshot([]byte(cmRaw))
			if derr != nil {
				s.clearCacheIfMatching(myEpoch, myFenceID)
				return fmt.Errorf("decode migration lease WAL configmap %s/%s before save: %w", s.namespace, s.name, derr)
			}
			if existing.Epoch != myEpoch || existing.FenceID != myFenceID {
				s.clearCacheIfMatching(myEpoch, myFenceID)
				return fmt.Errorf("%w: local (%d/%s) != remote (%d/%s)", ErrMigrationLeaseWALFenced, myEpoch, myFenceID, existing.Epoch, existing.FenceID)
			}
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[migrationlease.WALFileName] = rawStr
		uerr := s.client.Update(saveCtx, &cm)
		if uerr != nil {
			s.clearCacheIfMatching(myEpoch, myFenceID)
			if apierrors.IsConflict(uerr) {
				lastSavedRaw = ""
				continue
			}
			if apierrors.IsNotFound(uerr) {
				return fmt.Errorf("%w: configmap %s/%s deleted during update", ErrMigrationLeaseWALFenced, s.namespace, s.name)
			}
			return fmt.Errorf("update migration lease WAL configmap %s/%s: %w", s.namespace, s.name, uerr)
		}
		s.updateCacheIfMatching(myEpoch, myFenceID, rawStr, &cm)
		return nil
	}
	return fmt.Errorf("update migration lease WAL configmap %s/%s: too many conflicts", s.namespace, s.name)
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

func (a *Agent) sendMigrationMsgErr(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	s := a.sender
	a.mu.Unlock()
	if s == nil {
		return errors.New("operator tunnel sender not connected")
	}
	sctx := ctx
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second {
		var cancel context.CancelFunc
		sctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	return s.Send(sctx, msg)
}

func (a *Agent) sendMigrationMsg(ctx context.Context, msg *tunnelv1.AgentMessage) {
	_ = a.sendMigrationMsgErr(ctx, msg)
}

type walLoadObserver struct {
	MigrationLeaseWALStore
	onLoad func(MigrationLeaseWALSnapshot)
}

func (w *walLoadObserver) Load(ctx context.Context) (MigrationLeaseWALSnapshot, error) {
	snap, err := w.MigrationLeaseWALStore.Load(ctx)
	if err == nil && w.onLoad != nil {
		w.onLoad(snap)
	}
	return snap, err
}

func wrapMigrationWALObserver(wal MigrationLeaseWALStore, onLoad func(MigrationLeaseWALSnapshot)) MigrationLeaseWALStore {
	obs := &walLoadObserver{MigrationLeaseWALStore: wal, onLoad: onLoad}
	borrowed, isBorrowed := wal.(migrationlease.BorrowedSnapshotWAL)
	verifier, isVerifier := wal.(migrationlease.NoOpPersistVerifier)
	switch {
	case isBorrowed && isVerifier:
		return struct {
			*walLoadObserver
			migrationlease.BorrowedSnapshotWAL
			migrationlease.NoOpPersistVerifier
		}{obs, borrowed, verifier}
	case isBorrowed:
		return struct {
			*walLoadObserver
			migrationlease.BorrowedSnapshotWAL
		}{obs, borrowed}
	case isVerifier:
		return struct {
			*walLoadObserver
			migrationlease.NoOpPersistVerifier
		}{obs, verifier}
	default:
		return obs
	}
}

func summarizeLoadedWALSnapshot(snap MigrationLeaseWALSnapshot) walLoadedSummary {
	summary := walLoadedSummary{
		revokedFences:      map[migrationLeaseKey]uint64{},
		activeMaxFence:     map[migrationLeaseKey]uint64{},
		instActiveMinFence: map[string]uint64{},
	}
	for instID, byRev := range snap.RevokedFences {
		for leaseID, fence := range byRev {
			if fence > 0 {
				summary.revokedFences[migrationLeaseKey{instanceID: instID, leaseID: leaseID}] = fence
			}
		}
	}
	for instID, byLease := range snap.ActiveMigrationLeases {
		for leaseID, rec := range byLease {
			if rec == nil {
				continue
			}
			f := rec.FenceSeq
			if f == 0 {
				f = 1
			}
			key := migrationLeaseKey{instanceID: instID, leaseID: leaseID}
			if rec.FenceSeq > summary.activeMaxFence[key] {
				summary.activeMaxFence[key] = rec.FenceSeq
			}
			if cur := summary.instActiveMinFence[instID]; cur == 0 || f < cur {
				summary.instActiveMinFence[instID] = f
			}
			if summary.globalActiveMin == 0 || f < summary.globalActiveMin {
				summary.globalActiveMin = f
			}
		}
	}
	return summary
}

func (a *Agent) SetMigrationLeaseStore(ctx context.Context, wal MigrationLeaseWALStore) error {
	store := a.ensureMigrationLeases()
	if wal == nil {
		return store.LoadFromStore(ctx, nil)
	}
	var summary walLoadedSummary
	wrapped := wrapMigrationWALObserver(wal, func(snap MigrationLeaseWALSnapshot) {
		summary = summarizeLoadedWALSnapshot(snap)
	})
	if err := store.LoadFromStore(ctx, wrapped); err != nil {
		return err
	}
	a.reconcilePendingRevokesFromWAL(summary)
	return nil
}

func (a *Agent) handleSyncMigrationLease(syncCtx, replyCtx context.Context, msg *tunnelv1.SyncMigrationLease) error {
	if msg == nil {
		return nil
	}
	instID := msg.GetInstanceId()
	leaseID := msg.GetMigrationLeaseId()
	fenceSeq := msg.GetMigrationFenceSeq()
	var err error
	if !msg.GetRevoke() && instID != "" && leaseID != "" && fenceSeq > 0 {
		if pendingFence := a.pendingRevokeFence(instID, leaseID); pendingFence > 0 && fenceSeq <= pendingFence {
			err = fmt.Errorf("unpersisted migration lease revocation (fence %d) blocks lease sync at fence %d", pendingFence, fenceSeq)
		}
	}
	if err == nil {
		err = a.ensureMigrationLeases().SyncContext(syncCtx, msg)
	}
	if err == nil {
		a.clearPendingRevokeIfCovered(instID, leaseID, fenceSeq, msg.GetRevoke())
	} else if msg.GetRevoke() && !errors.Is(err, migrationlease.ErrStaleFence) {
		a.recordPendingRevoke(instID, leaseID, fenceSeq)
	}
	res := &tunnelv1.SyncMigrationLeaseResult{
		RequestId: msg.GetRequestId(),
		Ok:        err == nil,
	}
	if err != nil {
		res.ErrorCode = "MIGRATION_LEASE_SYNC_FAILED"
		res.Message = err.Error()
	}
	a.sendMigrationMsg(replyCtx, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{SyncMigrationLeaseResult: res},
	})
	return err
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
	if reason := a.pendingRevokeBlockReason(req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq()); reason != "" {
		a.sendMigrationMsg(ctx, &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_Result{
				Result: &tunnelv1.OperationResult{
					OperationId:        req.GetOperationId(),
					MigrationId:        req.GetMigrationId(),
					MigrationLeaseRole: req.GetMigrationLeaseRole(),
					MigrationFenceSeq:  req.GetMigrationFenceSeq(),
					Ok:                 false,
					ErrorCode:          "MIGRATION_LEASE_SYNC_FAILED",
					Message:            reason,
				},
			},
		})
		return
	}
	a.mu.Lock()
	sealer := a.volumeSealer
	a.mu.Unlock()
	msg := migrationlease.HandleVerifySeal(a.ensureMigrationLeases(), req, sealer != nil, func(leaseRec MigrationLeaseRecord, out *tunnelv1.OperationResult) {
		if reason := a.pendingRevokeBlockReason(req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq()); reason != "" {
			out.Ok = false
			out.ErrorCode = "MIGRATION_LEASE_SYNC_FAILED"
			out.Message = reason
			return
		}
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
