package domain

import (
	"errors"
	"testing"
	"time"
)

func TestMultiCloudRolloutTransitions(t *testing.T) {
	cases := []struct {
		from, to MultiCloudRollout
		want     bool
	}{
		{MultiCloudRolloutDisabled, MultiCloudRolloutUpgrading, true},
		{MultiCloudRolloutDisabled, MultiCloudRolloutEnabled, false},
		{MultiCloudRolloutUpgrading, MultiCloudRolloutEnabled, true},
		{MultiCloudRolloutUpgrading, MultiCloudRolloutDraining, true},
		{MultiCloudRolloutUpgrading, MultiCloudRolloutDisabled, false},
		{MultiCloudRolloutEnabled, MultiCloudRolloutDraining, true},
		{MultiCloudRolloutEnabled, MultiCloudRolloutDisabled, false},
		{MultiCloudRolloutDraining, MultiCloudRolloutDisabled, true},
		{MultiCloudRolloutDraining, MultiCloudRolloutEnabled, true},
	}
	for _, tc := range cases {
		if got := CanTransitionMultiCloudRollout(tc.from, tc.to); got != tc.want {
			t.Errorf("CanTransitionMultiCloudRollout(%q, %q) = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestCertBindingClaimBoundaryMatrix(t *testing.T) {
	goodSandbox, err := FormatSandboxCertBindingClaim("plm_01jabcdef0123456789012345")
	if err != nil || goodSandbox != "plm:plm_01jabcdef0123456789012345" {
		t.Fatalf("FormatSandboxCertBindingClaim unexpected: %q, %v", goodSandbox, err)
	}
	parsed, err := ParseCertBindingClaim(goodSandbox)
	if err != nil || parsed.Kind != CertBindingSandbox || parsed.PlacementID != "plm_01jabcdef0123456789012345" {
		t.Fatalf("ParseCertBindingClaim sandbox failed: %+v, %v", parsed, err)
	}

	goodNode, err := FormatNodeCertBindingClaim("tgt_01abc", "nod_01def", 3)
	if err != nil || goodNode != "node:tgt_01abc:nod_01def:3" {
		t.Fatalf("FormatNodeCertBindingClaim unexpected: %q, %v", goodNode, err)
	}
	parsedNode, err := ParseCertBindingClaim(goodNode)
	if err != nil || parsedNode.Kind != CertBindingNode || parsedNode.TargetID != "tgt_01abc" || parsedNode.NodeID != "nod_01def" || parsedNode.DataGeneration != 3 {
		t.Fatalf("ParseCertBindingClaim node failed: %+v, %v", parsedNode, err)
	}

	for _, bad := range []string{"", "plm:", "plm:ins_1", "plm:plm_bad:extra", "node:tgt_1:nod_1", "node:tgt_1:nod_1:-1", "node:bad:nod_1:0", "unknown:x"} {
		if _, err := ParseCertBindingClaim(bad); err == nil {
			t.Errorf("ParseCertBindingClaim(%q) succeeded, want error", bad)
		}
	}
}

func TestCompareRestoreIdentityFourLevelOrder(t *testing.T) {
	base := RestoreIdentity{
		DataGeneration: 2, MigrationID: "mig_1",
		CandidateAttemptSeq: 3, CandidateFenceSeq: 8, CandidateRestoreSeq: 5,
		SnapshotID: "snp_1", RestoreJobID: "job_1",
	}
	cases := []struct {
		name string
		inc  RestoreIdentity
		want RestoreComparison
	}{
		{"higher generation preempts across migration", RestoreIdentity{DataGeneration: 3, MigrationID: "mig_2", CandidateAttemptSeq: 1, CandidateFenceSeq: 1, CandidateRestoreSeq: 1, SnapshotID: "snp_2", RestoreJobID: "job_2"}, RestorePreemptUpgrade},
		{"lower generation rejected stale", RestoreIdentity{DataGeneration: 1, MigrationID: "mig_1", CandidateAttemptSeq: 9, CandidateFenceSeq: 9, CandidateRestoreSeq: 9}, RestoreRejectStale},
		{"same gen different migration rejected mismatch", RestoreIdentity{DataGeneration: 2, MigrationID: "mig_2", CandidateAttemptSeq: 9, CandidateFenceSeq: 9, CandidateRestoreSeq: 9}, RestoreRejectIdentityMismatch},
		{"higher restore seq preempts same snapshot", RestoreIdentity{DataGeneration: 2, MigrationID: "mig_1", CandidateAttemptSeq: 3, CandidateFenceSeq: 8, CandidateRestoreSeq: 6, SnapshotID: "snp_1", RestoreJobID: "job_2"}, RestorePreemptUpgrade},
		{"lower fence seq rejected stale", RestoreIdentity{DataGeneration: 2, MigrationID: "mig_1", CandidateAttemptSeq: 3, CandidateFenceSeq: 7, CandidateRestoreSeq: 99, SnapshotID: "snp_1", RestoreJobID: "job_1"}, RestoreRejectStale},
		{"exact 7-tuple match idempotent replay", base, RestoreIdempotentReplay},
		{"same seq different job rejected mismatch", RestoreIdentity{DataGeneration: 2, MigrationID: "mig_1", CandidateAttemptSeq: 3, CandidateFenceSeq: 8, CandidateRestoreSeq: 5, SnapshotID: "snp_1", RestoreJobID: "job_other"}, RestoreRejectIdentityMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompareRestoreIdentity(base, tc.inc); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSandboxDestinationFingerprintExcludesTopLevelRegion(t *testing.T) {
	fp1 := SandboxDestinationFingerprint("daytona", "saas", "https://api.daytona.io", "", map[string]string{"region": "us-east"}, nil)
	fp2 := SandboxDestinationFingerprint("daytona", "saas", "https://api.daytona.io", "", map[string]string{"region": "us-east", "unrelated": "x"}, nil)
	fp3 := SandboxDestinationFingerprint("daytona", "saas", "https://api.daytona.io", "", map[string]string{"region": "eu-west"}, nil)
	if fp1 != fp2 {
		t.Fatalf("unrelated option changed fingerprint: %s vs %s", fp1, fp2)
	}
	if fp1 == fp3 {
		t.Fatalf("options[region] change did not change fingerprint")
	}
}

func TestTrack2BSnapshotRestorePriority(t *testing.T) {
	if err := CheckTrack2BSnapshotRestore(2, true); !errors.Is(err, ErrTrack2BSnapshotV2Unsupported) {
		t.Fatalf("v2 + key: got %v, want ErrTrack2BSnapshotV2Unsupported", err)
	}
	if err := CheckTrack2BSnapshotRestore(2, false); !errors.Is(err, ErrTrack2BSnapshotV2Unsupported) {
		t.Fatalf("v2 + no key: got %v, want ErrTrack2BSnapshotV2Unsupported", err)
	}
	if err := CheckTrack2BSnapshotRestore(1, true); !errors.Is(err, ErrTrack2BInstanceHasSnapshotKey) {
		t.Fatalf("v1 + key: got %v, want ErrTrack2BInstanceHasSnapshotKey", err)
	}
	if err := CheckTrack2BSnapshotRestore(1, false); err != nil {
		t.Fatalf("v1 + no key: got %v, want nil", err)
	}
}

func TestIsFailedSnapshotObjectsAbsentV2SharedPacks(t *testing.T) {
	allPacks := []string{
		"instances/ins_1/packs/snp_other-00001.pack",
		"instances/ins_1/packs/snp_fail-00001.pack",
		"instances/ins_1/packs/snp_fail-00002.pack",
	}
	reg := map[string]bool{"snp_fail-00001": true}
	if IsFailedSnapshotObjectsAbsent(true, "snp_fail", nil, false, allPacks, reg) {
		t.Fatal("expected unregistered snp_fail-00002 pack to report not absent")
	}
	if !IsFailedSnapshotObjectsAbsent(true, "snp_fail", nil, false, allPacks[:2], reg) {
		t.Fatal("expected absent when only other snapshot pack and registered pack remain")
	}
	if IsFailedSnapshotObjectsAbsent(true, "snp_fail", nil, true, allPacks[:1], reg) {
		t.Fatal("expected index existence to report not absent")
	}
}

func TestDeriveAuthoritativeReclaimKindAndValidation(t *testing.T) {
	got := DeriveAuthoritativeReclaimKind(ReclaimClassificationInput{
		ResourceKind: ReclaimResourcePlacement, InstanceState: StatePurged, HasInstance: true,
		TargetIsBYOCVM: true, RetainedForManualRecovery: true, RetirementReason: "d079_earlier_snapshot_kept_data",
	})
	if got != ReclaimKindD079ManualRecovery {
		t.Fatalf("priority 1 failed: got %s", got)
	}

	gotBYOC := DeriveAuthoritativeReclaimKind(ReclaimClassificationInput{
		ResourceKind: ReclaimResourcePlacement, InstanceState: StatePurged, HasInstance: true,
		TargetIsBYOCVM: true,
	})
	if gotBYOC != ReclaimKindBYOCVM {
		t.Fatalf("priority 3 failed: got %s", gotBYOC)
	}

	_, _, err := ValidateReclaimResolution(ReclaimResolutionRequest{
		ActorIsPlatformAdmin: true, TargetIsPlatformOwned: false,
		ActualReclaimKind: ReclaimKindBYOCVM, VerificationNote: "admin try",
	})
	if !errors.Is(err, ErrTenantCloudAccountAdminRequired) {
		t.Fatalf("expected ErrTenantCloudAccountAdminRequired, got %v", err)
	}

	note, destroy, err := ValidateReclaimResolution(ReclaimResolutionRequest{
		ActorIsPlatformAdmin: false, TargetIsPlatformOwned: false,
		ActualReclaimKind: ReclaimKindBYOCVM, Reason: "confirmed",
	})
	if err != nil || !destroy || note != "confirmed" {
		t.Fatalf("tenant admin 5A failed: note=%q destroy=%v err=%v", note, destroy, err)
	}

	now := time.Now().UTC().Truncate(time.Nanosecond)
	wm := CleanBootWatermark{ComputeObjectID: "vm-1", MonotonicBootSeq: 4, LastStartedAt: now.Add(-time.Minute)}
	parsed, ok := ParseCleanBootWatermark(wm.Canonical())
	if !ok || !CleanBootWatermarkMatches(wm, parsed, now) {
		t.Fatalf("watermark roundtrip failed: %+v vs %+v", wm, parsed)
	}
}

func TestCanTransitionOnMigrationRollbackMatrix(t *testing.T) {
	cases := []struct {
		from, to        InstanceState
		verifiedRunning bool
		want            bool
	}{
		{StateRebuilding, StateStarting, false, true},
		{StateRebuilding, StateStarting, true, true},
		{StateRebuilding, StateStopped, false, true},
		{StateRebuilding, StateStopped, true, true},
		{StateRebuilding, StateHibernated, false, true},
		{StateRebuilding, StateHibernated, true, true},
		{StateRebuilding, StateFailed, false, true},
		{StateRebuilding, StateFailed, true, true},
		{StateRebuilding, StateRunning, false, false},
		{StateRebuilding, StateRunning, true, true},
		{StateRebuilding, StateRebuilding, false, false},
		{StateRebuilding, StateRebuilding, true, false},
		{StateRebuilding, StatePurged, false, false},
		{StateRebuilding, StatePurged, true, false},
	}
	for _, tc := range cases {
		if got := CanTransitionOnMigrationRollback(tc.from, tc.to, tc.verifiedRunning); got != tc.want {
			t.Errorf("CanTransitionOnMigrationRollback(%q, %q, verifiedRunning=%v) = %v, want %v",
				tc.from, tc.to, tc.verifiedRunning, got, tc.want)
		}
	}

	nonRebuildingFrom := []InstanceState{
		StateRunning, StateStopped, StateHibernated, StateFailed, StatePending, StateStarting,
	}
	toStates := []InstanceState{
		StateStopped, StateHibernated, StateFailed, StateRunning, StateStarting, StateRebuilding, StatePurged,
	}
	for _, from := range nonRebuildingFrom {
		for _, to := range toStates {
			for _, verifiedRunning := range []bool{false, true} {
				if got := CanTransitionOnMigrationRollback(from, to, verifiedRunning); got {
					t.Errorf("CanTransitionOnMigrationRollback(%q, %q, verifiedRunning=%v) = true, want false",
						from, to, verifiedRunning)
				}
			}
		}
	}
}
