package service

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/domain"
)

func TestCreateAndRebuildIdempotencyFingerprintN1Compatibility(t *testing.T) {
	legacyCreateFP := idempotencyFingerprint(struct {
		Name, ProjectID, InstanceClass, TargetID, OwnerID string
		SecretIDs                                         []string
		CustomImageID                                     string            `json:",omitempty"`
		UseStandardImage                                  bool              `json:",omitempty"`
		AgentVersions                                     map[string]string `json:",omitempty"`
	}{"demo", "prj_1", "standard-2c4g", "tgt_1", "usr_1", nil, "", false, nil})

	newCreateFalseFP := idempotencyFingerprint(struct {
		Name, ProjectID, InstanceClass, TargetID, OwnerID string
		SecretIDs                                         []string
		CustomImageID                                     string            `json:",omitempty"`
		UseStandardImage                                  bool              `json:",omitempty"`
		AgentVersions                                     map[string]string `json:",omitempty"`
		AllowTargetFallback                               bool              `json:",omitempty"`
	}{"demo", "prj_1", "standard-2c4g", "tgt_1", "usr_1", nil, "", false, nil, false})

	newCreateTrueFP := idempotencyFingerprint(struct {
		Name, ProjectID, InstanceClass, TargetID, OwnerID string
		SecretIDs                                         []string
		CustomImageID                                     string            `json:",omitempty"`
		UseStandardImage                                  bool              `json:",omitempty"`
		AgentVersions                                     map[string]string `json:",omitempty"`
		AllowTargetFallback                               bool              `json:",omitempty"`
	}{"demo", "prj_1", "standard-2c4g", "tgt_1", "usr_1", nil, "", false, nil, true})

	if legacyCreateFP != newCreateFalseFP {
		t.Fatalf("Create fingerprint broke N-1 compatibility when AllowTargetFallback=false: %s != %s", legacyCreateFP, newCreateFalseFP)
	}
	if newCreateFalseFP == newCreateTrueFP {
		t.Fatal("Create fingerprint must change when AllowTargetFallback=true")
	}

	type legacyRebuildInput struct {
		SnapshotID              string
		TargetID                string
		RuntimeVersionID        string
		SkipSnapshot            bool
		IdempotencyKey          string
		ConfirmSnapshotFallback bool `json:",omitempty"`
	}
	legacyRebuildFP := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		Input      legacyRebuildInput
	}{"ins_1", domain.ActionRebuild, legacyRebuildInput{TargetID: "tgt_2"}})

	newRebuildFalseFP := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		Input      RebuildInput
	}{"ins_1", domain.ActionRebuild, RebuildInput{TargetID: "tgt_2", AbandonFailedMigrationActivation: false}})

	newRebuildTrueFP := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		Input      RebuildInput
	}{"ins_1", domain.ActionRebuild, RebuildInput{TargetID: "tgt_2", AbandonFailedMigrationActivation: true}})

	if legacyRebuildFP != newRebuildFalseFP {
		t.Fatalf("Rebuild fingerprint broke N-1 compatibility when AbandonFailedMigrationActivation=false: %s != %s", legacyRebuildFP, newRebuildFalseFP)
	}
	if newRebuildFalseFP == newRebuildTrueFP {
		t.Fatal("Rebuild fingerprint must change when AbandonFailedMigrationActivation=true")
	}
}

func TestWithDeadlockRetryOnlyRetries40P01(t *testing.T) {
	calls := 0
	err := withDeadlockRetry(context.Background(), func() error {
		calls++
		if calls < 3 {
			return &pgconn.PgError{Code: "40P01"}
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("expected 40P01 retry to succeed on 3rd attempt: calls=%d err=%v", calls, err)
	}

	otherErr := errors.New("not a deadlock")
	calls = 0
	err = withDeadlockRetry(context.Background(), func() error {
		calls++
		return otherErr
	})
	if !errors.Is(err, otherErr) || calls != 1 {
		t.Fatalf("non-40P01 error must not retry: calls=%d err=%v", calls, err)
	}
}
