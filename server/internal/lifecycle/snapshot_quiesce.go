package lifecycle

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const FailedSnapshotCleanupSweepInterval = 2 * time.Minute

type FailedSnapshotCleanupSweepArgs struct{}

func (FailedSnapshotCleanupSweepArgs) Kind() string { return "failed_snapshot_cleanup_sweep" }

func (FailedSnapshotCleanupSweepArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       QueuePeriodicFast,
		MaxAttempts: 1,
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByQueue: true,
			ByState: liveOperationJobStates,
		},
	}
}

type failedSnapshotCleanupSweepWorker struct {
	river.WorkerDefaults[FailedSnapshotCleanupSweepArgs]
	c *Controller
}

func (w *failedSnapshotCleanupSweepWorker) Work(ctx context.Context, _ *river.Job[FailedSnapshotCleanupSweepArgs]) error {
	return w.c.SweepFailedSnapshotCleanups(ctx)
}

const (
	failedSnapshotSweepPageLimit         = 100
	failedSnapshotObjectSweepConcurrency = 16
)

type snapshotKeyPrefixLister interface {
	ListKeyPrefix(ctx context.Context, tenantID, keyPrefix string) ([]string, error)
}

func (c *Controller) SweepFailedSnapshotCleanups(ctx context.Context) error {
	if c == nil || c.o.Store == nil {
		return nil
	}
	now := timeNow()
	var (
		sweepErrs         []error
		phase1Page        []sqlc.Snapshot
		initialPhase2Page []sqlc.Snapshot
		haveInitialPhase2 bool
		quiescedAny       bool
	)

	if err := withScopeReadBatch(ctx, c.o.Store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var qerr error
			phase1Page, qerr = q.ListPendingFailedSnapshotCleanups(ctx, sqlc.ListPendingFailedSnapshotCleanupsParams{
				AfterID:   "",
				PageLimit: failedSnapshotSweepPageLimit,
			})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			initialPhase2Page, qerr = q.ListUnpinnedDeferredDeleteSnapshots(ctx, sqlc.ListUnpinnedDeferredDeleteSnapshotsParams{
				AfterID:   "",
				PageLimit: failedSnapshotSweepPageLimit,
			})
			return qerr
		},
	); err != nil {
		return err
	}
	haveInitialPhase2 = true

	afterID := ""
	for pageIdx := 0; ; pageIdx++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(sweepErrs, err)...)
		}
		var batch []sqlc.Snapshot
		if pageIdx == 0 {
			batch = phase1Page
		} else {
			if err := withScopeReadBatch(ctx, c.o.Store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				var qerr error
				batch, qerr = q.ListPendingFailedSnapshotCleanups(ctx, sqlc.ListPendingFailedSnapshotCleanupsParams{
					AfterID:   afterID,
					PageLimit: failedSnapshotSweepPageLimit,
				})
				return qerr
			}); err != nil {
				return errors.Join(append(sweepErrs, err)...)
			}
		}
		if len(batch) == 0 {
			break
		}
		afterID = batch[len(batch)-1].ID

		quiesced := make([]sqlc.Snapshot, 0, len(batch))
		v2InstancesByTenant := map[string]map[string]struct{}{}
		var v2TenantOrder []string
		for _, snap := range batch {
			var maxExp *time.Time
			if snap.MaxUploadUrlExpiresAt.Valid {
				t := snap.MaxUploadUrlExpiresAt.Time
				maxExp = &t
			}
			verdict := EvaluateSnapshotQuiescence(SnapshotQuiescenceEvidence{
				Now:                   now,
				PresignState:          snap.PresignState,
				MaxUploadURLExpiresAt: maxExp,
				FallbackAnchorAt:      snap.UpdatedAt.Time,
				CaptureRuntimeTrack:   domain.RuntimeTrack(snap.CaptureRuntimeTrack),
				SourceBootEpoch:       snap.SourceBootEpoch,
				Drain: StorageDrainConfig{
					EnforcedMaxPutDuration: DefaultStorageCommitDrainWindow,
					CommitDrainMargin:      DefaultCommitDrainMargin,
				},
			})
			if !verdict.Quiesced {
				continue
			}
			if snap.ObjectKey != "" && c.o.Snapshots == nil {
				continue
			}
			quiesced = append(quiesced, snap)
			if snap.ObjectKey != "" && c.o.Snapshots != nil && snap.FormatVersion >= 2 {
				insts, ok := v2InstancesByTenant[snap.TenantID]
				if !ok {
					insts = map[string]struct{}{}
					v2InstancesByTenant[snap.TenantID] = insts
					v2TenantOrder = append(v2TenantOrder, snap.TenantID)
				}
				insts[snap.InstanceID] = struct{}{}
			}
		}

		type tenantInstanceKey struct {
			tenantID   string
			instanceID string
		}
		regPacksByInstance := make(map[tenantInstanceKey]map[string]bool)
		failedPackLookupTenant := map[string]bool{}
		for _, tenantID := range v2TenantOrder {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(sweepErrs, err)...)
			}
			instSet := v2InstancesByTenant[tenantID]
			instIDs := make([]string, 0, len(instSet))
			for id := range instSet {
				instIDs = append(instIDs, id)
			}
			slices.Sort(instIDs)
			var packRows []sqlc.ListInstancesSnapshotPackIDsRow
			if perr := withScopeReadBatch(ctx, c.o.Store, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
				var err error
				packRows, err = q.ListInstancesSnapshotPackIDs(ctx, sqlc.ListInstancesSnapshotPackIDsParams{
					TenantID:    tenantID,
					InstanceIds: instIDs,
				})
				return err
			}); perr != nil {
				sweepErrs = append(sweepErrs, perr)
				failedPackLookupTenant[tenantID] = true
				continue
			}
			for _, id := range instIDs {
				regPacksByInstance[tenantInstanceKey{tenantID: tenantID, instanceID: id}] = map[string]bool{}
			}
			for _, row := range packRows {
				key := tenantInstanceKey{tenantID: tenantID, instanceID: row.InstanceID}
				m := regPacksByInstance[key]
				if m == nil {
					m = map[string]bool{}
					regPacksByInstance[key] = m
				}
				m[row.ID] = true
			}
		}

		type snapSweepOutcome struct {
			ready bool
			err   error
		}
		outcomes := make([]snapSweepOutcome, len(quiesced))
		var eg errgroup.Group
		eg.SetLimit(failedSnapshotObjectSweepConcurrency)
		for i, snap := range quiesced {
			if snap.ObjectKey == "" || c.o.Snapshots == nil {
				outcomes[i].ready = true
				continue
			}
			isV2 := snap.FormatVersion >= 2
			var regPacks map[string]bool
			if isV2 {
				if failedPackLookupTenant[snap.TenantID] {
					continue
				}
				regPacks = regPacksByInstance[tenantInstanceKey{tenantID: snap.TenantID, instanceID: snap.InstanceID}]
			}
			idx := i
			s := snap
			eg.Go(func() error {
				if err := ctx.Err(); err != nil {
					outcomes[idx].err = err
					return nil
				}
				absent, _, serr := SweepFailedSnapshotObjects(ctx, c.o.Snapshots, s.TenantID, isV2, s.InstanceID, s.ID, s.ObjectKey, regPacks)
				if serr != nil {
					outcomes[idx].err = serr
					return nil
				}
				outcomes[idx].ready = absent
				return nil
			})
		}
		_ = eg.Wait()

		if err := ctx.Err(); err != nil {
			for _, out := range outcomes {
				if out.err != nil && !errors.Is(out.err, context.Canceled) && !errors.Is(out.err, context.DeadlineExceeded) {
					sweepErrs = append(sweepErrs, out.err)
				}
			}
			return errors.Join(append(sweepErrs, err)...)
		}

		readyByTenant := map[string][]string{}
		var readyTenantOrder []string
		for i, snap := range quiesced {
			if outcomes[i].err != nil {
				sweepErrs = append(sweepErrs, outcomes[i].err)
				continue
			}
			if !outcomes[i].ready {
				continue
			}
			if _, ok := readyByTenant[snap.TenantID]; !ok {
				readyTenantOrder = append(readyTenantOrder, snap.TenantID)
			}
			readyByTenant[snap.TenantID] = append(readyByTenant[snap.TenantID], snap.ID)
		}

		for _, tenantID := range readyTenantOrder {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(sweepErrs, err)...)
			}
			ids := readyByTenant[tenantID]
			var affected int64
			if qerr := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
				var err error
				affected, err = q.MarkSnapshotObjectCleanupQuiescedBatch(ctx, sqlc.MarkSnapshotObjectCleanupQuiescedBatchParams{
					TenantID: tenantID,
					Ids:      ids,
				})
				return err
			}); qerr != nil {
				sweepErrs = append(sweepErrs, qerr)
			} else if affected > 0 {
				quiescedAny = true
			}
		}

		if len(batch) < failedSnapshotSweepPageLimit {
			break
		}
	}

	delAfterID := ""
	for pageIdx := 0; ; pageIdx++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(sweepErrs, err)...)
		}
		var batch []sqlc.Snapshot
		if pageIdx == 0 && haveInitialPhase2 && !quiescedAny {
			batch = initialPhase2Page
		} else {
			if err := withScopeReadBatch(ctx, c.o.Store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				var qerr error
				batch, qerr = q.ListUnpinnedDeferredDeleteSnapshots(ctx, sqlc.ListUnpinnedDeferredDeleteSnapshotsParams{
					AfterID:   delAfterID,
					PageLimit: failedSnapshotSweepPageLimit,
				})
				return qerr
			}); err != nil {
				return errors.Join(append(sweepErrs, err)...)
			}
		}
		if len(batch) == 0 {
			return errors.Join(sweepErrs...)
		}
		delAfterID = batch[len(batch)-1].ID

		type instGroupKey struct {
			tenantID   string
			instanceID string
		}
		groups := map[instGroupKey][]string{}
		var groupOrder []instGroupKey
		for _, snap := range batch {
			key := instGroupKey{tenantID: snap.TenantID, instanceID: snap.InstanceID}
			if _, ok := groups[key]; !ok {
				groupOrder = append(groupOrder, key)
			}
			groups[key] = append(groups[key], snap.ID)
		}

		for _, key := range groupOrder {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(sweepErrs, err)...)
			}
			snapIDs := groups[key]
			if len(snapIDs) == 1 {
				if derr := c.deleteDeferredSnapshotSingle(ctx, key.tenantID, key.instanceID, snapIDs[0]); derr != nil {
					sweepErrs = append(sweepErrs, derr)
				}
				continue
			}
			if derr := c.deleteDeferredSnapshotsInstanceBatch(ctx, key.tenantID, key.instanceID, snapIDs); derr != nil {
				for _, snapID := range snapIDs {
					if err := ctx.Err(); err != nil {
						return errors.Join(append(sweepErrs, err)...)
					}
					if serr := c.deleteDeferredSnapshotSingle(ctx, key.tenantID, key.instanceID, snapID); serr != nil {
						sweepErrs = append(sweepErrs, serr)
					}
				}
			}
		}
		if len(batch) < failedSnapshotSweepPageLimit {
			return errors.Join(sweepErrs...)
		}
	}
}

func (c *Controller) deleteDeferredSnapshotSingle(ctx context.Context, tenantID, instanceID, snapID string) error {
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{
			TenantID: tenantID, ID: instanceID,
		}); err != nil {
			return err
		}
		if _, err := q.LockOperationsReferencingSnapshot(ctx, sqlc.LockOperationsReferencingSnapshotParams{
			TenantID: tenantID, SnapshotID: pgtype.Text{String: snapID, Valid: true},
		}); err != nil {
			return err
		}
		pinned, err := q.HasActiveCopyProofPin(ctx, sqlc.HasActiveCopyProofPinParams{
			TenantID: tenantID, SnapshotID: pgtype.Text{String: snapID, Valid: true},
		})
		if err != nil || pinned {
			return err
		}
		_, err = q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{
			TenantID: tenantID, ID: snapID,
		})
		return err
	})
}

func (c *Controller) deleteDeferredSnapshotsInstanceBatch(ctx context.Context, tenantID, instanceID string, snapIDs []string) error {
	return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{
			TenantID: tenantID, ID: instanceID,
		}); err != nil {
			return err
		}
		if _, err := q.LockOperationsReferencingSnapshots(ctx, sqlc.LockOperationsReferencingSnapshotsParams{
			TenantID: tenantID, SnapshotIds: snapIDs,
		}); err != nil {
			return err
		}
		pinnedIDs, err := q.ListTenantActiveCopyProofPinnedSnapshotIDs(ctx, sqlc.ListTenantActiveCopyProofPinnedSnapshotIDsParams{
			TenantID: tenantID, SnapshotIds: snapIDs,
		})
		if err != nil {
			return err
		}
		toDelete := snapIDs
		if len(pinnedIDs) > 0 {
			pinnedSet := make(map[string]struct{}, len(pinnedIDs))
			for _, id := range pinnedIDs {
				pinnedSet[id] = struct{}{}
			}
			toDelete = make([]string, 0, len(snapIDs))
			for _, id := range snapIDs {
				if _, pinned := pinnedSet[id]; !pinned {
					toDelete = append(toDelete, id)
				}
			}
		}
		if len(toDelete) == 0 {
			return nil
		}
		_, err = q.DeleteSnapshotsBatch(ctx, sqlc.DeleteSnapshotsBatchParams{
			TenantID: tenantID, Ids: toDelete,
		})
		return err
	})
}

const (
	DefaultCommitDrainMargin          = 60 * time.Second
	DefaultStorageCommitDrainWindow   = 60 * time.Second
	DefaultLegacyPresignWindow        = 150 * time.Minute
	TrustedClientUploadTimeoutCeiling = 35 * time.Minute
)

type StorageDrainConfig struct {
	EnforcedMaxPutDuration           time.Duration
	CommitDrainMargin                time.Duration
	ProxyInFlightZeroConfirmed       bool
	ProxyInFlightZeroAt              time.Time
	VerifiedStorageCommitDrainWindow time.Duration
}

type SnapshotQuiescenceEvidence struct {
	Now                    time.Time
	PresignState           string
	MaxUploadURLExpiresAt  *time.Time
	FallbackAnchorAt       time.Time
	CaptureRuntimeTrack    domain.RuntimeTrack
	SourceBootEpoch        string
	SourceLeaseQuarantined bool

	RuntimeCancelQuiescedAt   *time.Time
	ExternalTerminatedAt      *time.Time
	RuntimeBootEpochChangedAt *time.Time
	PrefixWriteDeniedAt       *time.Time
	ProxyWriteRevokedAt       *time.Time

	Drain StorageDrainConfig
}

type QuiescenceVerdict struct {
	Quiesced bool
	Proof    string
	Reason   string
}

func EvaluateSnapshotQuiescence(ev SnapshotQuiescenceEvidence) QuiescenceVerdict {
	now := ev.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	if ev.PresignState == "never_presigned" && ev.MaxUploadURLExpiresAt == nil {
		return QuiescenceVerdict{Quiesced: true, Proof: "proof_0_never_presigned"}
	}

	trustedTCB := ev.CaptureRuntimeTrack == domain.RuntimeTrack1 || ev.CaptureRuntimeTrack == domain.RuntimeTrack2A
	var (
		tStop    time.Time
		hasStop  bool
		proofTag string
	)

	if trustedTCB {
		if !ev.SourceLeaseQuarantined && ev.SourceBootEpoch != "" {
			if ev.RuntimeCancelQuiescedAt != nil {
				tStop, hasStop, proofTag = *ev.RuntimeCancelQuiescedAt, true, "proof_1_runtime_cancel"
			} else if ev.RuntimeBootEpochChangedAt != nil {
				tStop, hasStop, proofTag = *ev.RuntimeBootEpochChangedAt, true, "proof_2c_boot_epoch_changed"
			}
		}
		if !hasStop && ev.ExternalTerminatedAt != nil {
			tStop, hasStop, proofTag = *ev.ExternalTerminatedAt, true, "proof_2ab_external_terminated"
		}
		if !hasStop {
			if exp, ok := effectiveURLExpiresAt(ev); ok {
				if !now.Before(exp.Add(TrustedClientUploadTimeoutCeiling)) {
					tStop, hasStop, proofTag = exp, true, "proof_3a_trusted_url_expired"
				}
			}
		}
	} else {
		if ev.ProxyWriteRevokedAt != nil {
			tStop, hasStop, proofTag = *ev.ProxyWriteRevokedAt, true, "proof_3b_proxy_revoked"
		} else if ev.PrefixWriteDeniedAt != nil {
			tStop, hasStop, proofTag = *ev.PrefixWriteDeniedAt, true, "proof_3b_prefix_denied"
		} else if exp, ok := effectiveURLExpiresAt(ev); ok && !now.Before(exp) {
			tStop, hasStop, proofTag = exp, true, "proof_3b_url_expired"
		}
	}

	if !hasStop {
		return QuiescenceVerdict{Quiesced: false, Reason: "condition_a_write_stop_not_proven"}
	}

	margin := ev.Drain.CommitDrainMargin
	if margin <= 0 {
		margin = DefaultCommitDrainMargin
	}
	drainB1 := ev.Drain.EnforcedMaxPutDuration > 0 && !now.Before(tStop.Add(ev.Drain.EnforcedMaxPutDuration+margin))
	drainWindow := ev.Drain.VerifiedStorageCommitDrainWindow
	if drainWindow < DefaultStorageCommitDrainWindow {
		drainWindow = DefaultStorageCommitDrainWindow
	}
	drainB2 := ev.Drain.ProxyInFlightZeroConfirmed &&
		!ev.Drain.ProxyInFlightZeroAt.IsZero() &&
		!ev.Drain.ProxyInFlightZeroAt.Before(tStop) &&
		!now.Before(ev.Drain.ProxyInFlightZeroAt.Add(drainWindow))

	if !drainB1 && !drainB2 {
		return QuiescenceVerdict{Quiesced: false, Reason: "condition_b_storage_drain_not_proven"}
	}
	return QuiescenceVerdict{Quiesced: true, Proof: proofTag}
}

func effectiveURLExpiresAt(ev SnapshotQuiescenceEvidence) (time.Time, bool) {
	if ev.PresignState == "presigned" && ev.MaxUploadURLExpiresAt != nil {
		return *ev.MaxUploadURLExpiresAt, true
	}
	if !ev.FallbackAnchorAt.IsZero() {
		return ev.FallbackAnchorAt.Add(DefaultLegacyPresignWindow), true
	}
	return time.Time{}, false
}

func SweepFailedSnapshotObjects(
	ctx context.Context,
	st SnapshotStorage,
	tenantID string,
	isV2 bool,
	instID, snapID, objectKey string,
	registeredPackIDs map[string]bool,
) (absent bool, deleted int, err error) {
	if !isV2 {
		keys, err := st.ListKeys(ctx, tenantID, objectKey)
		if err != nil {
			return false, 0, err
		}
		if len(keys) == 0 {
			return domain.IsFailedSnapshotObjectsAbsent(false, snapID, keys, false, nil, nil), 0, nil
		}
		if err := st.DeleteKeys(ctx, tenantID, keys); err != nil {
			return false, 0, err
		}
		deleted += len(keys)
		remaining, err := st.ListKeys(ctx, tenantID, objectKey)
		if err != nil {
			return false, deleted, err
		}
		return domain.IsFailedSnapshotObjectsAbsent(false, snapID, remaining, false, nil, nil), deleted, nil
	}

	indexKey := strings.TrimSuffix(objectKey, "/") + "/index"
	packsDir, err := packsPrefix(tenantID, instID)
	if err != nil {
		return false, 0, err
	}
	listPackKeys := func() ([]string, error) {
		if lister, ok := st.(snapshotKeyPrefixLister); ok {
			return lister.ListKeyPrefix(ctx, tenantID, packsDir+"/"+snapID+"-")
		}
		return st.ListKeys(ctx, tenantID, packsDir)
	}
	packKeys, err := listPackKeys()
	if err != nil {
		return false, 0, err
	}
	prefix := snapID + "-"
	var toDelete []string
	snapDirKeys, err := st.ListKeys(ctx, tenantID, objectKey)
	if err != nil {
		return false, 0, err
	}
	indexExists := false
	for _, k := range snapDirKeys {
		if k == indexKey {
			indexExists = true
			toDelete = append(toDelete, indexKey)
		}
	}
	for _, k := range packKeys {
		base := path.Base(k)
		if !strings.HasPrefix(base, prefix) {
			continue
		}
		packID := strings.TrimSuffix(base, ".pack")
		if registeredPackIDs[packID] || registeredPackIDs[base] {
			continue
		}
		toDelete = append(toDelete, k)
	}
	if len(toDelete) == 0 {
		return domain.IsFailedSnapshotObjectsAbsent(true, snapID, nil, indexExists, packKeys, registeredPackIDs), 0, nil
	}
	if err := st.DeleteKeys(ctx, tenantID, toDelete); err != nil {
		return false, 0, err
	}
	deleted += len(toDelete)

	afterSnapDir, err := st.ListKeys(ctx, tenantID, objectKey)
	if err != nil {
		return false, deleted, err
	}
	afterIndexExists := false
	for _, k := range afterSnapDir {
		if k == indexKey {
			afterIndexExists = true
			break
		}
	}
	afterPackKeys, err := listPackKeys()
	if err != nil {
		return false, deleted, err
	}
	return domain.IsFailedSnapshotObjectsAbsent(true, snapID, nil, afterIndexExists, afterPackKeys, registeredPackIDs), deleted, nil
}
