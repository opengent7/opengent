package oginit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

const DefaultControlDir = "/var/lib/opengent-control"

var (
	ErrStaleConfigDuringCleanFreeze = errors.New("STALE_CONFIG_DURING_CLEAN_FREEZE")
	ErrRestoreFenceActivated        = errors.New("RESTORE_FENCE_ALREADY_ACTIVATED")
	ErrRestoreIdentityMismatch      = errors.New("RESTORE_IDENTITY_MISMATCH")
	ErrRestoreStale                 = errors.New("RESTORE_STALE")
)

type CancelledSnapshotRecord struct {
	SnapshotID string    `json:"snapshot_id"`
	BootEpoch  string    `json:"boot_epoch"`
	RecordedAt time.Time `json:"recorded_at"`
}

type RestoreFenceState struct {
	HasCurrent   bool                   `json:"has_current"`
	Current      domain.RestoreIdentity `json:"current"`
	Committed    bool                   `json:"committed"`
	Activated    bool                   `json:"activated"`
	ActivatedGen int32                  `json:"activated_gen"`
	UpdatedAt    time.Time              `json:"updated_at"`
}

type MigrationFreezeState struct {
	CleanSnapshotQuiesced bool   `json:"clean_snapshot_quiesced"`
	QuiescedOpID          string `json:"quiesced_op_id,omitempty"`
	QuiescedSnapID        string `json:"quiesced_snap_id,omitempty"`
	CleanFreezeFenceSeq   int64  `json:"clean_freeze_fence_seq,omitempty"`
	MaxRunOrFreezeFence   int64  `json:"max_run_or_freeze_fence,omitempty"`
	MigrationFrozen       bool   `json:"migration_frozen"`
	MigrationID           string `json:"migration_id,omitempty"`
	MigrationFreezeFence  int64  `json:"migration_freeze_fence,omitempty"`
	FreezeBootEpoch       string `json:"freeze_boot_epoch,omitempty"`
}

type ControlStateStore struct {
	mu  sync.Mutex
	dir string

	cancelled map[string]CancelledSnapshotRecord
	restore   RestoreFenceState
	freeze    MigrationFreezeState
}

func OpenControlStateStore(dir string) (*ControlStateStore, error) {
	if dir == "" {
		dir = DefaultControlDir
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create control dir %s: %w", dir, err)
	}
	s := &ControlStateStore{
		dir:       dir,
		cancelled: map[string]CancelledSnapshotRecord{},
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *ControlStateStore) load() error {
	var cancelled []CancelledSnapshotRecord
	if err := readJSONIfExists(filepath.Join(s.dir, "cancelled-snapshots.json"), &cancelled); err != nil {
		return err
	}
	for _, r := range cancelled {
		if r.SnapshotID != "" {
			s.cancelled[r.SnapshotID] = r
		}
	}
	if err := readJSONIfExists(filepath.Join(s.dir, "restore-fence.json"), &s.restore); err != nil {
		return err
	}
	if err := readJSONIfExists(filepath.Join(s.dir, "migration-freeze.json"), &s.freeze); err != nil {
		return err
	}
	return nil
}

func (s *ControlStateStore) RecordCancelledSnapshot(snapshotID, bootEpoch string) error {
	if snapshotID == "" {
		return errors.New("snapshot_id is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.cancelled[snapshotID]; !exists {
		s.cancelled[snapshotID] = CancelledSnapshotRecord{
			SnapshotID: snapshotID,
			BootEpoch:  bootEpoch,
			RecordedAt: time.Now().UTC(),
		}
	}
	list := make([]CancelledSnapshotRecord, 0, len(s.cancelled))
	for _, r := range s.cancelled {
		list = append(list, r)
	}
	return writeJSONAtomic(filepath.Join(s.dir, "cancelled-snapshots.json"), list)
}

func (s *ControlStateStore) IsSnapshotCancelled(snapshotID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.cancelled[snapshotID]
	return ok
}

func (s *ControlStateStore) PrepareRestoreFence(incoming domain.RestoreIdentity) (domain.RestoreComparison, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.restore.Activated && incoming.DataGeneration <= s.restore.ActivatedGen {
		return domain.RestoreRejectStale, false, fmt.Errorf("%w: generation %d <= activated %d",
			ErrRestoreFenceActivated, incoming.DataGeneration, s.restore.ActivatedGen)
	}
	if !s.restore.HasCurrent {
		s.restore.HasCurrent = true
		s.restore.Current = incoming
		s.restore.Committed = false
		s.restore.UpdatedAt = time.Now().UTC()
		if err := writeJSONAtomic(filepath.Join(s.dir, "restore-fence.json"), s.restore); err != nil {
			return domain.RestoreRejectStale, false, err
		}
		return domain.RestorePreemptUpgrade, false, nil
	}
	cmp := domain.CompareRestoreIdentity(s.restore.Current, incoming)
	switch cmp {
	case domain.RestoreIdempotentReplay:
		return cmp, s.restore.Committed, nil
	case domain.RestorePreemptUpgrade:
		s.restore.Current = incoming
		s.restore.Committed = false
		s.restore.UpdatedAt = time.Now().UTC()
		if err := writeJSONAtomic(filepath.Join(s.dir, "restore-fence.json"), s.restore); err != nil {
			return domain.RestoreRejectStale, false, err
		}
		return cmp, false, nil
	case domain.RestoreRejectIdentityMismatch:
		return cmp, false, ErrRestoreIdentityMismatch
	default:
		return cmp, false, ErrRestoreStale
	}
}

func (s *ControlStateStore) MarkRestoreCommitted(id domain.RestoreIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.restore.HasCurrent || domain.CompareRestoreIdentity(s.restore.Current, id) != domain.RestoreIdempotentReplay {
		return ErrRestoreIdentityMismatch
	}
	s.restore.Committed = true
	s.restore.UpdatedAt = time.Now().UTC()
	return writeJSONAtomic(filepath.Join(s.dir, "restore-fence.json"), s.restore)
}

func (s *ControlStateStore) SealActivated(dataGeneration int32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.restore.Activated && dataGeneration < s.restore.ActivatedGen {
		return ErrRestoreFenceActivated
	}
	s.restore.Activated = true
	if dataGeneration > s.restore.ActivatedGen {
		s.restore.ActivatedGen = dataGeneration
	}
	s.restore.UpdatedAt = time.Now().UTC()
	return writeJSONAtomic(filepath.Join(s.dir, "restore-fence.json"), s.restore)
}

func (s *ControlStateStore) QuiesceCleanSnapshot(opID, snapID string, fenceSeq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fenceSeq <= 0 || fenceSeq < s.freeze.MaxRunOrFreezeFence {
		return fmt.Errorf("%w: fence %d < max %d", ErrStaleConfigDuringCleanFreeze, fenceSeq, s.freeze.MaxRunOrFreezeFence)
	}
	s.freeze.MaxRunOrFreezeFence = fenceSeq
	s.freeze.CleanSnapshotQuiesced = true
	s.freeze.QuiescedOpID = opID
	s.freeze.QuiescedSnapID = snapID
	s.freeze.CleanFreezeFenceSeq = fenceSeq
	return writeJSONAtomic(filepath.Join(s.dir, "migration-freeze.json"), s.freeze)
}

func (s *ControlStateStore) AuthorizeRunOrUnlock(authorizedRunFenceSeq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.freeze.CleanSnapshotQuiesced {
		if authorizedRunFenceSeq <= s.freeze.CleanFreezeFenceSeq {
			return fmt.Errorf("%w: authorized fence %d <= clean freeze fence %d",
				ErrStaleConfigDuringCleanFreeze, authorizedRunFenceSeq, s.freeze.CleanFreezeFenceSeq)
		}
		s.freeze.CleanSnapshotQuiesced = false
		s.freeze.QuiescedOpID = ""
		s.freeze.QuiescedSnapID = ""
	}
	if authorizedRunFenceSeq > s.freeze.MaxRunOrFreezeFence {
		s.freeze.MaxRunOrFreezeFence = authorizedRunFenceSeq
	}
	return writeJSONAtomic(filepath.Join(s.dir, "migration-freeze.json"), s.freeze)
}

func (s *ControlStateStore) FreezeForMigration(migrationID string, fenceSeq int64, bootEpoch string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fenceSeq <= 0 || fenceSeq < s.freeze.MaxRunOrFreezeFence {
		return fmt.Errorf("%w: migration freeze fence %d < max %d", ErrStaleConfigDuringCleanFreeze, fenceSeq, s.freeze.MaxRunOrFreezeFence)
	}
	s.freeze.MaxRunOrFreezeFence = fenceSeq
	s.freeze.MigrationFrozen = true
	s.freeze.MigrationID = migrationID
	s.freeze.MigrationFreezeFence = fenceSeq
	s.freeze.FreezeBootEpoch = bootEpoch
	return writeJSONAtomic(filepath.Join(s.dir, "migration-freeze.json"), s.freeze)
}

func (s *ControlStateStore) UnfreezeForRollback(migrationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.freeze.MigrationFrozen && s.freeze.MigrationID != migrationID {
		return fmt.Errorf("migration freeze belongs to %s, not %s", s.freeze.MigrationID, migrationID)
	}
	s.freeze.MigrationFrozen = false
	s.freeze.MigrationID = ""
	s.freeze.FreezeBootEpoch = ""
	return writeJSONAtomic(filepath.Join(s.dir, "migration-freeze.json"), s.freeze)
}

func (s *ControlStateStore) FreezeState() MigrationFreezeState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.freeze
}

func readJSONIfExists(path string, dst any) error {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: path is fixed filename inside ControlStateStore.dir
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func writeJSONAtomic(dstPath string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dir := filepath.Dir(dstPath)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	cleanup = false
	if d, err := os.Open(dir); err == nil { //nolint:gosec // G304: dir is ControlStateStore.dir
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
