package lifecycle

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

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
	packsDir := "instances/" + instID + "/packs"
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
