package lifecycle

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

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

func (c *Controller) SweepFailedSnapshotCleanups(ctx context.Context) error {
	if c == nil || c.o.Store == nil {
		return nil
	}
	now := timeNow()
	var sweepErrs []error
	afterID := ""
	for {
		var batch []sqlc.Snapshot
		err := c.o.Store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var qerr error
			batch, qerr = q.ListPendingFailedSnapshotCleanups(ctx, sqlc.ListPendingFailedSnapshotCleanupsParams{
				AfterID:   afterID,
				PageLimit: 100,
			})
			return qerr
		})
		if err != nil {
			return errors.Join(append(sweepErrs, err)...)
		}
		if len(batch) == 0 {
			break
		}
		for _, snap := range batch {
			afterID = snap.ID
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
			if snap.ObjectKey != "" && c.o.Snapshots != nil {
				var regPacks map[string]bool
				isV2 := snap.FormatVersion >= 2
				if isV2 {
					regPacks = map[string]bool{}
					if perr := c.o.Store.WithScope(ctx, store.Scope{TenantID: snap.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
						packs, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{
							TenantID:   snap.TenantID,
							InstanceID: snap.InstanceID,
						})
						if err != nil {
							return err
						}
						for _, pk := range packs {
							regPacks[pk.ID] = true
						}
						return nil
					}); perr != nil {
						sweepErrs = append(sweepErrs, perr)
						continue
					}
				}
				absent, _, serr := SweepFailedSnapshotObjects(ctx, c.o.Snapshots, snap.TenantID, isV2, snap.InstanceID, snap.ID, snap.ObjectKey, regPacks)
				if serr != nil {
					sweepErrs = append(sweepErrs, serr)
					continue
				}
				if !absent {
					continue
				}
			} else if snap.ObjectKey != "" && c.o.Snapshots == nil {
				continue
			}
			if qerr := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: snap.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
				_, err := q.MarkSnapshotObjectCleanupQuiesced(ctx, sqlc.MarkSnapshotObjectCleanupQuiescedParams{
					TenantID: snap.TenantID,
					ID:       snap.ID,
				})
				return err
			}); qerr != nil {
				sweepErrs = append(sweepErrs, qerr)
			}
		}
		if len(batch) < 100 {
			break
		}
	}

	delAfterID := ""
	for {
		var batch []sqlc.Snapshot
		err := c.o.Store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var qerr error
			batch, qerr = q.ListDeferredDeleteSnapshots(ctx, sqlc.ListDeferredDeleteSnapshotsParams{
				AfterID:   delAfterID,
				PageLimit: 100,
			})
			return qerr
		})
		if err != nil {
			return errors.Join(append(sweepErrs, err)...)
		}
		if len(batch) == 0 {
			return errors.Join(sweepErrs...)
		}
		for _, snap := range batch {
			delAfterID = snap.ID
			if derr := c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: snap.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
				if _, err := q.LockInstanceAnyState(ctx, sqlc.LockInstanceAnyStateParams{
					TenantID: snap.TenantID, ID: snap.InstanceID,
				}); err != nil {
					return err
				}
				if _, err := q.LockOperationsReferencingSnapshot(ctx, sqlc.LockOperationsReferencingSnapshotParams{
					TenantID: snap.TenantID, SnapshotID: pgtype.Text{String: snap.ID, Valid: true},
				}); err != nil {
					return err
				}
				pinned, err := q.HasActiveCopyProofPin(ctx, sqlc.HasActiveCopyProofPinParams{
					TenantID: snap.TenantID, SnapshotID: pgtype.Text{String: snap.ID, Valid: true},
				})
				if err != nil || pinned {
					return err
				}
				_, err = q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{
					TenantID: snap.TenantID, ID: snap.ID,
				})
				return err
			}); derr != nil {
				sweepErrs = append(sweepErrs, derr)
			}
		}
		if len(batch) < 100 {
			return errors.Join(sweepErrs...)
		}
	}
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
		if len(keys) > 0 {
			if err := st.DeleteKeys(ctx, tenantID, keys); err != nil {
				return false, 0, err
			}
			deleted += len(keys)
		}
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
	packKeys, err := st.ListKeys(ctx, tenantID, packsDir)
	if err != nil {
		return false, 0, err
	}
	prefix := snapID + "-"
	var toDelete []string
	snapDirKeys, err := st.ListKeys(ctx, tenantID, objectKey)
	if err != nil {
		return false, 0, err
	}
	for _, k := range snapDirKeys {
		if k == indexKey {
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
	if len(toDelete) > 0 {
		if err := st.DeleteKeys(ctx, tenantID, toDelete); err != nil {
			return false, 0, err
		}
		deleted += len(toDelete)
	}

	afterSnapDir, err := st.ListKeys(ctx, tenantID, objectKey)
	if err != nil {
		return false, deleted, err
	}
	indexExists := false
	for _, k := range afterSnapDir {
		if k == indexKey {
			indexExists = true
			break
		}
	}
	afterPackKeys, err := st.ListKeys(ctx, tenantID, packsDir)
	if err != nil {
		return false, deleted, err
	}
	return domain.IsFailedSnapshotObjectsAbsent(true, snapID, nil, indexExists, afterPackKeys, registeredPackIDs), deleted, nil
}
