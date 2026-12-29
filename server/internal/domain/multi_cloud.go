package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

type RuntimeTrack string

const (
	RuntimeTrack1             RuntimeTrack = "track_1"
	RuntimeTrack2A            RuntimeTrack = "track_2a"
	RuntimeTrack2B            RuntimeTrack = "track_2b"
	RuntimeTrackLegacyUnknown RuntimeTrack = "legacy_unknown"
)

func ValidRuntimeTrack(t RuntimeTrack) bool {
	switch t {
	case RuntimeTrack1, RuntimeTrack2A, RuntimeTrack2B, RuntimeTrackLegacyUnknown:
		return true
	}
	return false
}

func TrackAllowsUserIsolation(t RuntimeTrack) bool {
	return t != RuntimeTrack2B
}

type MultiCloudRollout string

const (
	MultiCloudRolloutDisabled  MultiCloudRollout = "disabled"
	MultiCloudRolloutUpgrading MultiCloudRollout = "upgrading"
	MultiCloudRolloutEnabled   MultiCloudRollout = "enabled"
	MultiCloudRolloutDraining  MultiCloudRollout = "draining"
)

func ValidMultiCloudRollout(r MultiCloudRollout) bool {
	switch r {
	case MultiCloudRolloutDisabled, MultiCloudRolloutUpgrading, MultiCloudRolloutEnabled, MultiCloudRolloutDraining:
		return true
	}
	return false
}

func CanTransitionMultiCloudRollout(from, to MultiCloudRollout) bool {
	switch from {
	case MultiCloudRolloutDisabled:
		return to == MultiCloudRolloutUpgrading
	case MultiCloudRolloutUpgrading:
		return to == MultiCloudRolloutEnabled || to == MultiCloudRolloutDraining
	case MultiCloudRolloutEnabled:
		return to == MultiCloudRolloutDraining
	case MultiCloudRolloutDraining:
		return to == MultiCloudRolloutDisabled || to == MultiCloudRolloutEnabled
	}
	return false
}

type MigrationActivationMode string

const (
	MigrationActivationOnline      MigrationActivationMode = "online"
	MigrationActivationOfflinePark MigrationActivationMode = "offline_park"
)

type MigrationRPOMode string

const (
	MigrationRPOFreshCapture          MigrationRPOMode = "fresh_capture"
	MigrationRPOVerifiedExistingClean MigrationRPOMode = "verified_existing_clean"
	MigrationRPOExplicitSnapshot      MigrationRPOMode = "explicit_snapshot"
)

type MigrationPhase string

const (
	MigrationPhasePending               MigrationPhase = "pending"
	MigrationPhaseFreezeAndCapture      MigrationPhase = "freeze_and_capture"
	MigrationPhaseProvisionCandidate    MigrationPhase = "provision_candidate"
	MigrationPhaseRestoreCandidate      MigrationPhase = "restore_candidate"
	MigrationPhaseVerifyCandidate       MigrationPhase = "verify_candidate"
	MigrationPhaseAtomicCutover         MigrationPhase = "atomic_cutover"
	MigrationPhaseActivatingDestination MigrationPhase = "activating_destination"
	MigrationPhaseActivationFailed      MigrationPhase = "activation_failed"
	MigrationPhaseParkingDestination    MigrationPhase = "parking_destination"
	MigrationPhaseRollbackSource        MigrationPhase = "rollback_source"
	MigrationPhaseSucceeded             MigrationPhase = "succeeded"
	MigrationPhaseFailed                MigrationPhase = "failed"
	MigrationPhaseCancelled             MigrationPhase = "cancelled"
	MigrationPhaseAbandonedToRebuild    MigrationPhase = "abandoned_to_rebuild"
)

func (p MigrationPhase) IsPreCutover() bool {
	switch p {
	case MigrationPhasePending, MigrationPhaseFreezeAndCapture, MigrationPhaseProvisionCandidate,
		MigrationPhaseRestoreCandidate, MigrationPhaseVerifyCandidate, MigrationPhaseRollbackSource:
		return true
	}
	return false
}

func (p MigrationPhase) IsTerminal() bool {
	switch p {
	case MigrationPhaseSucceeded, MigrationPhaseFailed, MigrationPhaseCancelled, MigrationPhaseAbandonedToRebuild:
		return true
	}
	return false
}

func CanTransitionOnMigrationPark(from, to InstanceState) bool {
	return from == StateRebuilding && (to == StateStopped || to == StateHibernated)
}

func CanTransitionOnMigrationRollback(from, to InstanceState, verifiedRunning bool) bool {
	if from != StateRebuilding {
		return false
	}
	switch to {
	case StateRunning:
		return verifiedRunning
	case StateStarting, StateStopped, StateHibernated, StateFailed:
		return true
	}
	return false
}

type CleanBootWatermark struct {
	ComputeObjectID  string
	MonotonicBootSeq int64
	LastStartedAt    time.Time
}

func (w CleanBootWatermark) Valid() bool {
	return w.ComputeObjectID != "" && !strings.Contains(w.ComputeObjectID, ":") && w.MonotonicBootSeq >= 0 && !w.LastStartedAt.IsZero()
}

func (w CleanBootWatermark) Canonical() string {
	if !w.Valid() {
		return ""
	}
	return fmt.Sprintf("v1:%s:%d:%d", w.ComputeObjectID, w.MonotonicBootSeq, w.LastStartedAt.UTC().UnixNano())
}

func ParseCleanBootWatermark(raw string) (CleanBootWatermark, bool) {
	parts := strings.Split(raw, ":")
	if len(parts) != 4 || parts[0] != "v1" || parts[1] == "" {
		return CleanBootWatermark{}, false
	}
	seq, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || seq < 0 {
		return CleanBootWatermark{}, false
	}
	ns, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || ns <= 0 {
		return CleanBootWatermark{}, false
	}
	return CleanBootWatermark{
		ComputeObjectID:  parts[1],
		MonotonicBootSeq: seq,
		LastStartedAt:    time.Unix(0, ns).UTC(),
	}, true
}

func CleanBootWatermarkMatches(saved, live CleanBootWatermark, verifiedCleanAt time.Time) bool {
	if !saved.Valid() || !live.Valid() || verifiedCleanAt.IsZero() {
		return false
	}
	return live.ComputeObjectID == saved.ComputeObjectID &&
		live.MonotonicBootSeq == saved.MonotonicBootSeq &&
		live.LastStartedAt.Equal(saved.LastStartedAt) &&
		!live.LastStartedAt.After(verifiedCleanAt)
}

type CertBindingKind string

const (
	CertBindingSandbox CertBindingKind = "plm"
	CertBindingNode    CertBindingKind = "node"
)

type CertBindingClaim struct {
	Kind           CertBindingKind
	PlacementID    string
	TargetID       string
	NodeID         string
	DataGeneration int32
}

func FormatSandboxCertBindingClaim(placementID string) (string, error) {
	if !strings.HasPrefix(placementID, "plm_") || len(placementID) <= 4 || strings.ContainsAny(placementID, ": \t\r\n") {
		return "", fmt.Errorf("invalid placement id %q for cert binding", placementID)
	}
	return "plm:" + placementID, nil
}

func FormatNodeCertBindingClaim(targetID, nodeID string, dataGeneration int32) (string, error) {
	if !strings.HasPrefix(targetID, "tgt_") || len(targetID) <= 4 || strings.ContainsAny(targetID, ": \t\r\n") {
		return "", fmt.Errorf("invalid target id %q for node cert binding", targetID)
	}
	if !strings.HasPrefix(nodeID, "nod_") || len(nodeID) <= 4 || strings.ContainsAny(nodeID, ": \t\r\n") {
		return "", fmt.Errorf("invalid node id %q for node cert binding", nodeID)
	}
	if dataGeneration < 0 {
		return "", fmt.Errorf("invalid negative data generation %d for node cert binding", dataGeneration)
	}
	return fmt.Sprintf("node:%s:%s:%d", targetID, nodeID, dataGeneration), nil
}

func ParseCertBindingClaim(raw string) (CertBindingClaim, error) {
	if strings.HasPrefix(raw, "plm:") {
		plmID := strings.TrimPrefix(raw, "plm:")
		if _, err := FormatSandboxCertBindingClaim(plmID); err != nil {
			return CertBindingClaim{}, err
		}
		return CertBindingClaim{Kind: CertBindingSandbox, PlacementID: plmID}, nil
	}
	if strings.HasPrefix(raw, "node:") {
		parts := strings.Split(raw, ":")
		if len(parts) != 4 {
			return CertBindingClaim{}, fmt.Errorf("invalid node cert binding claim %q", raw)
		}
		gen, err := strconv.ParseInt(parts[3], 10, 32)
		if err != nil || gen < 0 {
			return CertBindingClaim{}, fmt.Errorf("invalid generation in node cert binding claim %q", raw)
		}
		if _, err := FormatNodeCertBindingClaim(parts[1], parts[2], int32(gen)); err != nil {
			return CertBindingClaim{}, err
		}
		return CertBindingClaim{
			Kind:           CertBindingNode,
			TargetID:       parts[1],
			NodeID:         parts[2],
			DataGeneration: int32(gen),
		}, nil
	}
	return CertBindingClaim{}, fmt.Errorf("unknown cert binding claim format %q", raw)
}

type RestoreIdentity struct {
	DataGeneration      int32
	MigrationID         string
	CandidateAttemptSeq int32
	CandidateFenceSeq   int64
	CandidateRestoreSeq int32
	SnapshotID          string
	RestoreJobID        string
}

type RestoreComparison int

const (
	RestoreRejectStale RestoreComparison = iota
	RestoreRejectIdentityMismatch
	RestoreIdempotentReplay
	RestorePreemptUpgrade
)

func CompareRestoreIdentity(current, incoming RestoreIdentity) RestoreComparison {
	if incoming.DataGeneration > current.DataGeneration {
		return RestorePreemptUpgrade
	}
	if incoming.DataGeneration < current.DataGeneration {
		return RestoreRejectStale
	}
	if incoming.MigrationID != current.MigrationID {
		return RestoreRejectIdentityMismatch
	}
	cmp := compareSeqTuple(current, incoming)
	if cmp > 0 {
		return RestorePreemptUpgrade
	}
	if cmp < 0 {
		return RestoreRejectStale
	}
	if incoming.SnapshotID == current.SnapshotID && incoming.RestoreJobID == current.RestoreJobID {
		return RestoreIdempotentReplay
	}
	return RestoreRejectIdentityMismatch
}

func compareSeqTuple(cur, inc RestoreIdentity) int {
	if inc.CandidateAttemptSeq != cur.CandidateAttemptSeq {
		if inc.CandidateAttemptSeq > cur.CandidateAttemptSeq {
			return 1
		}
		return -1
	}
	if inc.CandidateFenceSeq != cur.CandidateFenceSeq {
		if inc.CandidateFenceSeq > cur.CandidateFenceSeq {
			return 1
		}
		return -1
	}
	if inc.CandidateRestoreSeq != cur.CandidateRestoreSeq {
		if inc.CandidateRestoreSeq > cur.CandidateRestoreSeq {
			return 1
		}
		return -1
	}
	return 0
}

func SandboxDestinationFingerprint(driver, hosting, endpoint, sandboxURL string, options, addressingExtraOptions map[string]string) string {
	type fpPayload struct {
		Driver       string            `json:"driver"`
		Hosting      string            `json:"hosting"`
		Endpoint     string            `json:"endpoint"`
		SandboxURL   string            `json:"sandbox_url"`
		AddressOpts  map[string]string `json:"address_opts"`
		ExtraAddress map[string]string `json:"extra_address"`
	}
	addrOpts := map[string]string{}
	for _, k := range []string{"team_id", "project_id", "region"} {
		if v := strings.TrimSpace(options[k]); v != "" {
			addrOpts[k] = v
		}
	}
	extra := map[string]string{}
	for k, v := range addressingExtraOptions {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			extra[k] = trimmed
		}
	}
	raw, _ := json.Marshal(fpPayload{
		Driver:       strings.TrimSpace(driver),
		Hosting:      strings.TrimSpace(hosting),
		Endpoint:     strings.TrimSpace(endpoint),
		SandboxURL:   strings.TrimSpace(sandboxURL),
		AddressOpts:  addrOpts,
		ExtraAddress: extra,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

var (
	ErrTrack2BSnapshotV2Unsupported  = errors.New("TRACK2B_SNAPSHOT_V2_UNSUPPORTED")
	ErrTrack2BInstanceHasSnapshotKey = errors.New("TRACK2B_INSTANCE_HAS_SNAPSHOT_KEY")
)

func CheckTrack2BSnapshotRestore(formatVersion int, hasSnapshotKey bool) error {
	if formatVersion == 2 {
		return ErrTrack2BSnapshotV2Unsupported
	}
	if hasSnapshotKey {
		return ErrTrack2BInstanceHasSnapshotKey
	}
	return nil
}

func IsFailedSnapshotObjectsAbsent(isV2 bool, snapID string, v1RemainingKeys []string, v2IndexExists bool, allInstancePackKeys []string, registeredPackIDs map[string]bool) bool {
	if !isV2 {
		return len(v1RemainingKeys) == 0
	}
	if v2IndexExists {
		return false
	}
	prefix := snapID + "-"
	for _, key := range allInstancePackKeys {
		base := path.Base(key)
		if !strings.HasPrefix(base, prefix) {
			continue
		}
		packID := strings.TrimSuffix(base, ".pack")
		if registeredPackIDs[packID] || registeredPackIDs[base] {
			continue
		}
		return false
	}
	return true
}

type ReclaimResourceKind string

const (
	ReclaimResourcePlacement          ReclaimResourceKind = "placement"
	ReclaimResourceTransition         ReclaimResourceKind = "transition"
	ReclaimResourceOrphanCleanup      ReclaimResourceKind = "orphan_cleanup"
	ReclaimResourceNodeMigrationLease ReclaimResourceKind = "node_migration_lease"
)

type ReclaimKind string

const (
	ReclaimKindBYOCVM                 ReclaimKind = "byoc_vm"
	ReclaimKindRetainedSandboxVolumes ReclaimKind = "retained_sandbox_volumes"
	ReclaimKindD079ManualRecovery     ReclaimKind = "d079_manual_recovery_volumes"
	ReclaimKindHistoricalMismatched   ReclaimKind = "historical_mismatched_residual"
	ReclaimKindActivePlacementLost    ReclaimKind = "active_placement_storage_lost"
	ReclaimKindOrphanTransition       ReclaimKind = "orphan_transition"
	ReclaimKindOrphanCleanup          ReclaimKind = "orphan_cleanup"
	ReclaimKindDestinationDrifted     ReclaimKind = "destination_drifted_resource"
	ReclaimKindCredentialScopeDrifted ReclaimKind = "credential_scope_drifted_resource" //nolint:gosec // G101: enum identifier, not a credential
	ReclaimKindPurgedResidual         ReclaimKind = "purged_residual_resource"
	ReclaimKindQuarantinedNodeLease   ReclaimKind = "quarantined_node_lease"
)

type ReclaimClassificationInput struct {
	ResourceKind              ReclaimResourceKind
	InstanceState             InstanceState
	HasInstance               bool
	TargetIsBYOCVM            bool
	RetainedForManualRecovery bool
	RetirementReason          string
	DestinationDrifted        bool
	CredentialScopeDrifted    bool
	HasRetainedBackendVolumes bool
	IsActivePlacementLost     bool
}

var d079ManualReasons = []string{
	"d079_earlier_snapshot_kept_data",
	"d079_abandoned_activation_possible_writes",
	"d079_explicit_snapshot_migration_source",
	"d079_reclaim_unproven_write_isolation",
	"d079_byoc_post_retirement_modified",
}

func DeriveAuthoritativeReclaimKind(in ReclaimClassificationInput) ReclaimKind {
	if in.RetainedForManualRecovery {
		if slices.Contains(d079ManualReasons, in.RetirementReason) {
			return ReclaimKindD079ManualRecovery
		}
		return ReclaimKindHistoricalMismatched
	}
	if in.ResourceKind == ReclaimResourceNodeMigrationLease {
		return ReclaimKindQuarantinedNodeLease
	}
	if in.TargetIsBYOCVM {
		return ReclaimKindBYOCVM
	}
	if in.DestinationDrifted {
		return ReclaimKindDestinationDrifted
	}
	if in.CredentialScopeDrifted {
		return ReclaimKindCredentialScopeDrifted
	}
	if in.HasInstance && in.InstanceState == StatePurged {
		return ReclaimKindPurgedResidual
	}
	if in.HasRetainedBackendVolumes && in.ResourceKind == ReclaimResourcePlacement {
		return ReclaimKindRetainedSandboxVolumes
	}
	if in.IsActivePlacementLost {
		return ReclaimKindActivePlacementLost
	}
	if in.ResourceKind == ReclaimResourceTransition {
		return ReclaimKindOrphanTransition
	}
	return ReclaimKindOrphanCleanup
}

var (
	ErrReclaimInvalidArgument          = errors.New("INVALID_ARGUMENT")
	ErrTenantCloudAccountAdminRequired = errors.New("TENANT_CLOUD_ACCOUNT_ADMIN_REQUIRED")
)

type ReclaimResolutionRequest struct {
	ActorIsPlatformAdmin     bool
	TargetIsPlatformOwned    bool
	ActualReclaimKind        ReclaimKind
	RequestedReclaimKind     ReclaimKind
	VerificationConclusion   string
	VerificationNote         string
	Reason                   string
	HasTransition            bool
	ExpectedDispatchRevision int64
}

func ValidateReclaimResolution(req ReclaimResolutionRequest) (normalizedNote string, isPhysicalDestroy bool, err error) {
	note := strings.TrimSpace(req.VerificationNote)
	reason := strings.TrimSpace(req.Reason)
	if note != "" && reason != "" && note != reason {
		return "", false, fmt.Errorf("%w: verification_note and reason conflict", ErrReclaimInvalidArgument)
	}
	if note == "" {
		note = reason
	}
	if note == "" {
		return "", false, fmt.Errorf("%w: verification_note or reason is required", ErrReclaimInvalidArgument)
	}
	if req.RequestedReclaimKind != "" && req.RequestedReclaimKind != req.ActualReclaimKind {
		return "", false, fmt.Errorf("%w: reclaim_kind mismatch", ErrReclaimInvalidArgument)
	}
	if req.HasTransition && req.ExpectedDispatchRevision <= 0 {
		return "", false, fmt.Errorf("%w: expected_dispatch_revision must be > 0", ErrReclaimInvalidArgument)
	}

	c := strings.TrimSpace(req.VerificationConclusion)
	switch req.ActualReclaimKind {
	case ReclaimKindD079ManualRecovery, ReclaimKindHistoricalMismatched:
		switch c {
		case "d079_data_exported_or_disposal_authorized":
			isPhysicalDestroy = true
		case "d079_oob_exported_and_destroyed":
			isPhysicalDestroy = false
		default:
			return "", false, fmt.Errorf("%w: unsupported conclusion %q for manual recovery resource", ErrReclaimInvalidArgument, c)
		}
	case ReclaimKindBYOCVM:
		switch c {
		case "":
			isPhysicalDestroy = true
		case "byoc_oob_drifted_resources_absent", "byoc_oob_purged_destroyed_manually":
			isPhysicalDestroy = false
		default:
			return "", false, fmt.Errorf("%w: unsupported conclusion %q for BYOC resource", ErrReclaimInvalidArgument, c)
		}
	case ReclaimKindQuarantinedNodeLease:
		switch c {
		case "quarantined_retired_storage_resolved", "quarantined_candidate_storage_resolved",
			"quarantined_source_abort_to_failed", "quarantined_source_restored_offline":
			isPhysicalDestroy = false
		default:
			return "", false, fmt.Errorf("%w: unsupported conclusion %q for quarantined node lease", ErrReclaimInvalidArgument, c)
		}
	case ReclaimKindPurgedResidual:
		if c != "purged_residual_destroyed_manually" {
			return "", false, fmt.Errorf("%w: non-BYOC purged residual requires purged_residual_destroyed_manually", ErrReclaimInvalidArgument)
		}
	case ReclaimKindRetainedSandboxVolumes:
		if c == "" {
			isPhysicalDestroy = true
		} else if c != "all_resources_absent" {
			return "", false, fmt.Errorf("%w: unsupported conclusion %q for retained sandbox volumes", ErrReclaimInvalidArgument, c)
		}
	default:
		switch c {
		case "all_resources_absent", "retained_volumes_present", "other_accounts_verified_clean":
			isPhysicalDestroy = false
		default:
			return "", false, fmt.Errorf("%w: unsupported conclusion %q for %s", ErrReclaimInvalidArgument, c, req.ActualReclaimKind)
		}
	}

	if isPhysicalDestroy && req.ActorIsPlatformAdmin && !req.TargetIsPlatformOwned {
		return "", false, ErrTenantCloudAccountAdminRequired
	}
	return note, isPhysicalDestroy, nil
}
