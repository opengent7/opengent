package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var hex32RE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func NormalizeLinuxMachineID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	if !hex32RE.MatchString(s) {
		return ""
	}
	return s
}

func ReadLocalLinuxMachineID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		b, err := os.ReadFile(p) //nolint:gosec // fixed system machine-id path
		if err == nil {
			if id := NormalizeLinuxMachineID(string(b)); id != "" {
				return id
			}
		}
	}
	return ""
}

type (
	MigrationLeaseRecord      = migrationlease.Record
	MigrationLeaseWALSnapshot = migrationlease.WALSnapshot
	MigrationLeaseWALStore    = migrationlease.WALStore
	StorageSealProber         = migrationlease.StorageSealProber
)

type walFileFingerprint struct {
	info    os.FileInfo
	size    int64
	modTime time.Time
}

type FileMigrationLeaseWALStore struct {
	dir        string
	dirCreated atomic.Bool
	lastStat   atomic.Pointer[walFileFingerprint]
}

var (
	_ migrationlease.WALStore            = (*FileMigrationLeaseWALStore)(nil)
	_ migrationlease.BorrowedSnapshotWAL = (*FileMigrationLeaseWALStore)(nil)
	_ migrationlease.NoOpPersistVerifier = (*FileMigrationLeaseWALStore)(nil)
)

func (*FileMigrationLeaseWALStore) BorrowedSnapshotWAL() {}

func (f *FileMigrationLeaseWALStore) VerifyNoOpPersisted(ctx context.Context) (bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if f == nil || f.dir == "" {
		return true, nil
	}
	cur, err := os.Stat(filepath.Join(f.dir, migrationlease.WALFileName))
	if err != nil {
		f.lastStat.Store(nil)
		if errors.Is(err, os.ErrNotExist) {
			f.dirCreated.Store(false)
			return false, nil
		}
		return false, err
	}
	if !cur.Mode().IsRegular() {
		f.lastStat.Store(nil)
		return false, errors.New("migration lease wal path is not a regular file")
	}
	cached := f.lastStat.Load()
	if cached == nil ||
		cur.Size() <= 0 ||
		!os.SameFile(cached.info, cur) ||
		cur.Size() != cached.size ||
		!cur.ModTime().Equal(cached.modTime) {
		f.lastStat.Store(nil)
		return false, nil
	}
	return true, nil
}

func NewFileMigrationLeaseWALStore(dir string) *FileMigrationLeaseWALStore {
	return &FileMigrationLeaseWALStore{dir: dir}
}

func (f *FileMigrationLeaseWALStore) Load(_ context.Context) (MigrationLeaseWALSnapshot, error) {
	if f == nil || f.dir == "" {
		return MigrationLeaseWALSnapshot{}, nil
	}
	f.dirCreated.Store(false)
	f.lastStat.Store(nil)
	file, err := os.Open(filepath.Join(f.dir, migrationlease.WALFileName)) //nolint:gosec // state dir configured by operator
	if errors.Is(err, os.ErrNotExist) {
		return MigrationLeaseWALSnapshot{}, nil
	}
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	defer func() { _ = file.Close() }()
	st, err := file.Stat()
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	var snap MigrationLeaseWALSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	if err := migrationlease.ValidateWALSnapshot(snap); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	if st.Mode().IsRegular() && st.Size() > 0 && int64(len(raw)) == st.Size() {
		f.lastStat.Store(&walFileFingerprint{
			info:    st,
			size:    st.Size(),
			modTime: st.ModTime(),
		})
	}
	return snap, nil
}

func (f *FileMigrationLeaseWALStore) Save(_ context.Context, snap MigrationLeaseWALSnapshot) error {
	if f == nil || f.dir == "" {
		return nil
	}
	f.lastStat.Store(nil)
	if !f.dirCreated.Load() {
		if err := os.MkdirAll(f.dir, 0o700); err != nil {
			return err
		}
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	target := filepath.Join(f.dir, migrationlease.WALFileName)
	tmp := target + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // state dir path
	if err != nil && f.dirCreated.Load() && errors.Is(err, os.ErrNotExist) {
		f.dirCreated.Store(false)
		if mkErr := os.MkdirAll(f.dir, 0o700); mkErr != nil {
			return mkErr
		}
		file, err = os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // state dir path
	}
	if err != nil {
		f.dirCreated.Store(false)
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	st, statErr := file.Stat()
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		f.dirCreated.Store(false)
		_ = os.Remove(tmp)
		return err
	}
	f.dirCreated.Store(true)
	if statErr == nil && st.Mode().IsRegular() && st.Size() == int64(len(data)) && st.Size() > 0 {
		f.lastStat.Store(&walFileFingerprint{
			info:    st,
			size:    st.Size(),
			modTime: st.ModTime(),
		})
	} else {
		f.lastStat.Store(nil)
	}
	return nil
}

type MigrationLeaseStore struct {
	*migrationlease.Store
	logger *slog.Logger
}

func NewMigrationLeaseStore() *MigrationLeaseStore {
	return &MigrationLeaseStore{Store: migrationlease.NewStore("node")}
}

func (s *MigrationLeaseStore) LoadFromStore(ctx context.Context, wal MigrationLeaseWALStore) error {
	if wal == nil {
		return s.Store.LoadFromStore(ctx, nil)
	}
	if _, wrapped := wal.(panicSafeWAL); !wrapped {
		wal = wrapMigrationWALObserver(wal, s.logger, nil)
	}
	return s.Store.LoadFromStore(ctx, wal)
}

func (s *MigrationLeaseStore) LoadFromDir(dir string) error {
	if dir == "" {
		return nil
	}
	return s.LoadFromStore(context.Background(), NewFileMigrationLeaseWALStore(dir))
}

type SourceVolumeSealReport struct {
	VolumeTreeDigest string
	ReadOnlySealed   bool
	AllVolumesUnmod  bool
	SealedBootEpoch  string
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
	if a.migrationLeases.logger == nil {
		a.migrationLeases.logger = a.logger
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
		return errors.New("node tunnel sender not connected")
	}
	sctx := ctx
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second {
		var cancel context.CancelFunc
		sctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	panicked, err := a.sendToSenderSafe(sctx, s, msg)
	if panicked {
		a.reconnectSenderSafe(ctx, s)
	}
	return err
}

func (a *Agent) sendMigrationMsg(ctx context.Context, msg *tunnelv1.AgentMessage) {
	_ = a.sendMigrationMsgErr(ctx, msg)
}

type panicSafeWAL interface {
	panicSafeWAL()
}

type panicSafeNoOpVerifier struct {
	verifier migrationlease.NoOpPersistVerifier
	logger   *slog.Logger
}

func (v panicSafeNoOpVerifier) VerifyNoOpPersisted(ctx context.Context) (persisted bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if v.logger != nil {
				logCtx := ctx
				if logCtx == nil {
					logCtx = context.Background()
				}
				v.logger.ErrorContext(logCtx, "migration lease WAL noop verify panicked", "panic_type", fmt.Sprintf("%T", r))
			}
			persisted = false
			err = errMigrationTaskPanicked
		}
	}()
	return v.verifier.VerifyNoOpPersisted(ctx)
}

type walLoadObserver struct {
	MigrationLeaseWALStore
	onLoad func(MigrationLeaseWALSnapshot)
	logger *slog.Logger
}

func (*walLoadObserver) panicSafeWAL() {}

func (w *walLoadObserver) Load(ctx context.Context) (MigrationLeaseWALSnapshot, error) {
	snap, err := w.MigrationLeaseWALStore.Load(ctx)
	if err == nil && w.onLoad != nil {
		w.onLoad(snap)
	}
	return snap, err
}

func (w *walLoadObserver) Save(ctx context.Context, snap MigrationLeaseWALSnapshot) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if w.logger != nil {
				logCtx := ctx
				if logCtx == nil {
					logCtx = context.Background()
				}
				w.logger.ErrorContext(logCtx, "migration lease WAL save panicked", "panic_type", fmt.Sprintf("%T", r))
			}
			err = errMigrationTaskPanicked
		}
	}()
	return w.MigrationLeaseWALStore.Save(ctx, snap)
}

func wrapMigrationWALObserver(wal MigrationLeaseWALStore, logger *slog.Logger, onLoad func(MigrationLeaseWALSnapshot)) MigrationLeaseWALStore {
	obs := &walLoadObserver{MigrationLeaseWALStore: wal, onLoad: onLoad, logger: logger}
	borrowed, isBorrowed := wal.(migrationlease.BorrowedSnapshotWAL)
	verifier, isVerifier := wal.(migrationlease.NoOpPersistVerifier)
	if isVerifier {
		verifier = panicSafeNoOpVerifier{verifier: verifier, logger: logger}
	}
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
	wrapped := wrapMigrationWALObserver(wal, a.logger, func(snap MigrationLeaseWALSnapshot) {
		summary = summarizeLoadedWALSnapshot(snap)
	})
	if err := store.LoadFromStore(ctx, wrapped); err != nil {
		return err
	}
	a.reconcilePendingRevokesFromWAL(summary)
	return nil
}

func (a *Agent) handleSyncMigrationLease(syncCtx context.Context, msg *tunnelv1.SyncMigrationLease) (*tunnelv1.AgentMessage, error) {
	if msg == nil {
		return nil, nil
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
	return &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_SyncMigrationLeaseResult{SyncMigrationLeaseResult: res},
	}, err
}

func (a *Agent) handleProbeInstanceStorageSeal(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) *tunnelv1.AgentMessage {
	if req == nil {
		return nil
	}
	a.mu.Lock()
	prober := a.sealProber
	a.mu.Unlock()
	return migrationlease.HandleProbe(ctx, prober, "local_digest_readonly", req)
}

func (a *Agent) handleVerifySourceVolumeSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) *tunnelv1.AgentMessage {
	if req == nil {
		return nil
	}
	if reason := a.pendingRevokeBlockReason(req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq()); reason != "" {
		return &tunnelv1.AgentMessage{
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
		}
	}
	a.mu.Lock()
	sealer := a.volumeSealer
	a.mu.Unlock()
	return migrationlease.HandleVerifySeal(a.ensureMigrationLeases().Store, req, sealer != nil, func(_ MigrationLeaseRecord, out *tunnelv1.OperationResult) {
		if reason := a.pendingRevokeBlockReason(req.GetInstanceId(), req.GetMigrationLeaseId(), req.GetMigrationFenceSeq()); reason != "" {
			out.Ok = false
			out.ErrorCode = "MIGRATION_LEASE_SYNC_FAILED"
			out.Message = reason
			return
		}
		switch req.GetAction() {
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE:
			rep, err := sealer.AcquireSeal(ctx, req)
			applySealReport(out, rep, err)
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST:
			rep, err := sealer.VerifyDigest(ctx, req)
			applySealReport(out, rep, err)
			if out.Ok && req.GetExpectedVolumeDigest() != "" && rep.VolumeTreeDigest != req.GetExpectedVolumeDigest() {
				out.Ok = false
				out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
				out.Message = "source volume digest diverged from sealed baseline"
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
	})
}

func applySealReport(out *tunnelv1.OperationResult, rep SourceVolumeSealReport, err error) {
	out.VolumeTreeDigest = rep.VolumeTreeDigest
	out.SourceVolumeReadOnlySealed = rep.ReadOnlySealed
	out.SealAllVolumesUnmodified = rep.AllVolumesUnmod
	out.SealedBootEpoch = rep.SealedBootEpoch
	migrationlease.ApplySealStatus(out, rep.IdentityMismatch, rep.PostCutoverMod, rep.ErrorCode, rep.ErrorMessage, err)
}
