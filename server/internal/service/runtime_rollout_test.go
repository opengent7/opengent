package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestEvaluateUpgradingTransition384StateMatrix(t *testing.T) {
	const (
		rolloutID = "rlo_1"
		targetRT  = "rtv_new"
		oldRT     = "rtv_old"
		otherRT   = "rtv_other"
	)

	type opOutcome struct {
		status    string
		errorCode string
	}
	outcomes := []opOutcome{
		{lifecycle.OpStatusSucceeded, ""},
		{lifecycle.OpStatusFailed, "IDLE_RESTART_DEFERRED"},
		{lifecycle.OpStatusFailed, "ENSURE_FAILED"},
	}
	pendingValues := []string{"", targetRT, oldRT, otherRT}

	count := 0
	for _, outcome := range outcomes {
		for _, lastMatch := range []bool{true, false} {
			for _, seqMatch := range []bool{true, false} {
				for _, hasPendingImg := range []bool{false, true} {
					for _, verIsTarget := range []bool{true, false} {
						for _, pendingVer := range pendingValues {
							for _, imgReady := range []bool{true, false} {
								count++
								instLast := rolloutID
								if !lastMatch {
									instLast = ""
								}
								instSeq := int64(5)
								if !seqMatch {
									instSeq = 6
								}
								instRT := oldRT
								if verIsTarget {
									instRT = targetRT
								}
								in := upgradingEvalInput{
									OpStatus:                 outcome.status,
									OpErrorCode:              outcome.errorCode,
									RolloutID:                rolloutID,
									TargetRuntimeID:          targetRT,
									AppliedMutationSeq:       5,
									InstanceLastRolloutID:    instLast,
									InstanceMutationSeq:      instSeq,
									InstanceHasPendingImage:  hasPendingImg,
									InstanceRuntimeID:        instRT,
									InstancePendingRuntimeID: pendingVer,
									ImageReady:               imgReady,
								}
								dec := evaluateUpgradingTransition(in)
								require.False(t, dec.Keep, "terminal state #%d must exit upgrading: %+v", count, in)
								require.NotEqual(t, "upgrading", dec.NextStatus, "terminal state #%d remained upgrading", count)

								attrOK := lastMatch && seqMatch && !hasPendingImg && ((verIsTarget && pendingVer == "") || (!verIsTarget && pendingVer == targetRT))
								switch {
								case !attrOK:
									if outcome.status == lifecycle.OpStatusSucceeded && verIsTarget && !hasPendingImg && pendingVer == "" {
										assert.Equal(t, "applied", dec.NextStatus, "state #%d: %+v", count, in)
										assert.False(t, dec.ClearOperationID)
									} else {
										assert.Equal(t, "superseded", dec.NextStatus, "state #%d: %+v", count, in)
										assert.True(t, dec.ClearOperationID)
									}
									assert.False(t, dec.ClearInstancePendingForWaitingImage)
								case outcome.status == lifecycle.OpStatusFailed && outcome.errorCode == "IDLE_RESTART_DEFERRED":
									assert.Equal(t, "pending", dec.NextStatus, "state #%d: %+v", count, in)
									assert.True(t, dec.ClearOperationID)
									assert.False(t, dec.ClearInstancePendingForWaitingImage)
								case outcome.status == lifecycle.OpStatusFailed:
									assert.Equal(t, "failed", dec.NextStatus, "state #%d: %+v", count, in)
									assert.False(t, dec.ClearOperationID)
									assert.False(t, dec.ClearInstancePendingForWaitingImage)
								case outcome.status == lifecycle.OpStatusSucceeded && verIsTarget:
									assert.Equal(t, "applied", dec.NextStatus, "state #%d: %+v", count, in)
									assert.False(t, dec.ClearOperationID)
									assert.False(t, dec.ClearInstancePendingForWaitingImage)
								case outcome.status == lifecycle.OpStatusSucceeded && !verIsTarget && imgReady:
									assert.Equal(t, "pending", dec.NextStatus, "state #%d: %+v", count, in)
									assert.True(t, dec.ClearOperationID)
									assert.False(t, dec.ClearInstancePendingForWaitingImage)
								case outcome.status == lifecycle.OpStatusSucceeded && !verIsTarget && !imgReady:
									assert.Equal(t, "waiting_image", dec.NextStatus, "state #%d: %+v", count, in)
									assert.True(t, dec.ClearOperationID)
									assert.True(t, dec.ClearInstancePendingForWaitingImage)

									nextInst := sqlc.AgentInstance{
										ID:                        "ins_1",
										DataClass:                 domain.DataClassDurable,
										State:                     string(domain.StateRunning),
										RuntimeVersionID:          oldRT,
										LastRuntimeRolloutID:      rolloutID,
										RuntimeVersionMutationSeq: instSeq + 1,
									}
									nextTracked := sqlc.RuntimeRolloutInstance{
										RolloutID:          rolloutID,
										InstanceID:         "ins_1",
										Status:             "waiting_image",
										AppliedMutationSeq: instSeq + 1,
									}
									assert.True(t, waitingImageAttrOK(rolloutID, nextTracked, nextInst), "state #%d post-waiting_image invariant broken", count)
									assert.Equal(t, nonUpgradingKeep, evaluateTrackedNonUpgrading(rolloutID, targetRT, nextTracked, nextInst))
								default:
									t.Fatalf("uncovered matrix state #%d: %+v", count, in)
								}

								row5Action := evaluateTrackedNonUpgrading(rolloutID, targetRT, sqlc.RuntimeRolloutInstance{
									RolloutID:          rolloutID,
									Status:             "upgrading",
									AppliedMutationSeq: 5,
								}, sqlc.AgentInstance{
									RuntimeVersionID:          instRT,
									LastRuntimeRolloutID:      instLast,
									RuntimeVersionMutationSeq: instSeq,
								})
								assert.Equal(t, nonUpgradingKeep, row5Action, "row 5 must never rule on upgrading rows")
							}
						}
					}
				}
			}
		}
	}
	require.Equal(t, 384, count)

	for _, inflight := range []string{lifecycle.OpStatusPending, lifecycle.OpStatusRunning} {
		dec := evaluateUpgradingTransition(upgradingEvalInput{
			OpStatus:              inflight,
			RolloutID:             rolloutID,
			TargetRuntimeID:       targetRT,
			AppliedMutationSeq:    5,
			InstanceLastRolloutID: "",
			InstanceMutationSeq:   99,
		})
		assert.True(t, dec.Keep)
		assert.Equal(t, "upgrading", dec.NextStatus)
	}
}

func TestRolloutMultiRoundUpgradingToWaitingImageToPendingToApplied(t *testing.T) {
	r := sqlc.RuntimeRollout{ID: "rlo_multi", RuntimeVersionID: "rtv_v2", Strategy: "when_idle", CanaryPercent: 100, Status: "active"}
	inst := sqlc.AgentInstance{
		ID:                        "ins_custom",
		DataClass:                 domain.DataClassDurable,
		State:                     string(domain.StateRunning),
		RuntimeVersionID:          "rtv_v1",
		CustomImageID:             text("img_1"),
		CustomImageBuildID:        text("bld_v1"),
		LastRuntimeRolloutID:      r.ID,
		PendingRuntimeVersionID:   text("rtv_v2"),
		RuntimeVersionMutationSeq: 1,
	}
	tracked := sqlc.RuntimeRolloutInstance{
		RolloutID:                  r.ID,
		InstanceID:                 inst.ID,
		Status:                     "upgrading",
		OperationID:                text("op_1"),
		PreviousRuntimeVersionID:   text("rtv_v1"),
		PreviousCustomImageID:      text("img_1"),
		PreviousCustomImageBuildID: text("bld_v1"),
		AppliedMutationSeq:         1,
	}

	dec1 := evaluateUpgradingTransition(upgradingEvalInput{
		OpStatus:                 lifecycle.OpStatusSucceeded,
		RolloutID:                r.ID,
		TargetRuntimeID:          r.RuntimeVersionID,
		AppliedMutationSeq:       tracked.AppliedMutationSeq,
		InstanceLastRolloutID:    inst.LastRuntimeRolloutID,
		InstanceMutationSeq:      inst.RuntimeVersionMutationSeq,
		InstanceHasPendingImage:  hasPendingImage(inst.PendingImage),
		InstanceRuntimeID:        inst.RuntimeVersionID,
		InstancePendingRuntimeID: inst.PendingRuntimeVersionID.String,
		ImageReady:               false,
	})
	require.Equal(t, "waiting_image", dec1.NextStatus)
	require.True(t, dec1.ClearOperationID)
	require.True(t, dec1.ClearInstancePendingForWaitingImage)

	inst.PendingRuntimeVersionID = pgtype.Text{}
	inst.RuntimeVersionMutationSeq++
	tracked.Status = "waiting_image"
	tracked.OperationID = pgtype.Text{}
	tracked.AppliedMutationSeq = inst.RuntimeVersionMutationSeq

	assert.Equal(t, candidateWaitImage, evaluateRolloutCandidate(r, inst, &tracked))
	assert.True(t, countsTowardRemainingEligible(candidateWaitImage))

	inst.PendingRuntimeVersionID = text(r.RuntimeVersionID)
	inst.RuntimeVersionMutationSeq++
	tracked.Status = "pending"
	tracked.AppliedMutationSeq = inst.RuntimeVersionMutationSeq

	assert.Equal(t, candidateContinue, evaluateRolloutCandidate(r, inst, &tracked))
	assert.True(t, countsTowardRemainingEligible(candidateContinue))

	tracked.Status = "upgrading"
	tracked.OperationID = text("op_2")
	inst.RuntimeVersionID = r.RuntimeVersionID
	inst.PendingRuntimeVersionID = pgtype.Text{}

	dec2 := evaluateUpgradingTransition(upgradingEvalInput{
		OpStatus:                 lifecycle.OpStatusSucceeded,
		RolloutID:                r.ID,
		TargetRuntimeID:          r.RuntimeVersionID,
		AppliedMutationSeq:       tracked.AppliedMutationSeq,
		InstanceLastRolloutID:    inst.LastRuntimeRolloutID,
		InstanceMutationSeq:      inst.RuntimeVersionMutationSeq,
		InstanceHasPendingImage:  hasPendingImage(inst.PendingImage),
		InstanceRuntimeID:        inst.RuntimeVersionID,
		InstancePendingRuntimeID: inst.PendingRuntimeVersionID.String,
		ImageReady:               true,
	})
	require.Equal(t, "applied", dec2.NextStatus)
	assert.False(t, dec2.ClearOperationID)
}

func TestEvaluateRolloutCandidateAdmissionVsContinuation(t *testing.T) {
	r := sqlc.RuntimeRollout{ID: "rlo_1", RuntimeVersionID: "rtv_2", Strategy: "when_idle", CanaryPercent: 100, Status: "active"}
	base := sqlc.AgentInstance{
		ID:               "ins_1",
		DataClass:        domain.DataClassDurable,
		State:            string(domain.StateRunning),
		RuntimeVersionID: "rtv_1",
		Image:            "reg/rt@sha256:aaa",
	}

	t.Run("first_time_admission_guards", func(t *testing.T) {
		assert.Equal(t, candidateAdmit, evaluateRolloutCandidate(r, base, nil))

		ephem := base
		ephem.DataClass = domain.DataClassEphemeral
		assert.Equal(t, candidateSkip, evaluateRolloutCandidate(r, ephem, nil))

		for _, state := range []domain.InstanceState{domain.StateRunning, domain.StateHibernated, domain.StateStopped} {
			cur := base
			cur.State = string(state)
			assert.Equal(t, candidateAdmit, evaluateRolloutCandidate(r, cur, nil))
		}
		for _, state := range []domain.InstanceState{domain.StateProvisioning, domain.StateRestarting, domain.StateFailed, domain.StateArchived, domain.StatePurged} {
			cur := base
			cur.State = string(state)
			assert.Equal(t, candidateSkip, evaluateRolloutCandidate(r, cur, nil))
		}

		sameRT := base
		sameRT.RuntimeVersionID = "rtv_2"
		assert.Equal(t, candidateSkip, evaluateRolloutCandidate(r, sameRT, nil))

		pendingRT := base
		pendingRT.PendingRuntimeVersionID = text("rtv_3")
		assert.Equal(t, candidateSkip, evaluateRolloutCandidate(r, pendingRT, nil))

		pendingImg := base
		pendingImg.PendingImage = domain.MarshalPendingImage("img_1")
		assert.Equal(t, candidateSkip, evaluateRolloutCandidate(r, pendingImg, nil))

		staleSandbox := base
		staleSandbox.SandboxImage = text("reg/rt@sha256:old")
		staleSandbox.SandboxRuntimeVersionID = text("rtv_0")
		assert.Equal(t, candidateSkip, evaluateRolloutCandidate(r, staleSandbox, nil))
	})

	t.Run("tracked_waiting_image_and_pending_continuation_and_row5_superseded", func(t *testing.T) {
		waitingTracked := &sqlc.RuntimeRolloutInstance{RolloutID: r.ID, InstanceID: base.ID, Status: "waiting_image", AppliedMutationSeq: 3}
		waitingInst := base
		waitingInst.LastRuntimeRolloutID = r.ID
		waitingInst.RuntimeVersionMutationSeq = 3
		assert.Equal(t, candidateWaitImage, evaluateRolloutCandidate(r, waitingInst, waitingTracked))

		waitingExternalPending := waitingInst
		waitingExternalPending.PendingRuntimeVersionID = text("rtv_3")
		assert.Equal(t, candidateMarkSuper, evaluateRolloutCandidate(r, waitingExternalPending, waitingTracked))

		waitingExternalSeq := waitingInst
		waitingExternalSeq.RuntimeVersionMutationSeq = 4
		assert.Equal(t, candidateMarkSuper, evaluateRolloutCandidate(r, waitingExternalSeq, waitingTracked))

		waitingAlreadyApplied := waitingInst
		waitingAlreadyApplied.RuntimeVersionID = "rtv_2"
		waitingAlreadyApplied.LastRuntimeRolloutID = ""
		waitingAlreadyApplied.RuntimeVersionMutationSeq = 4
		assert.Equal(t, candidateMarkApplied, evaluateRolloutCandidate(r, waitingAlreadyApplied, waitingTracked))

		pendingTracked := &sqlc.RuntimeRolloutInstance{RolloutID: r.ID, InstanceID: base.ID, Status: "pending", AppliedMutationSeq: 7}
		pendingInst := base
		pendingInst.LastRuntimeRolloutID = r.ID
		pendingInst.RuntimeVersionMutationSeq = 7
		pendingInst.PendingRuntimeVersionID = text("rtv_2")
		assert.Equal(t, candidateContinue, evaluateRolloutCandidate(r, pendingInst, pendingTracked))

		pendingChangedImg := pendingInst
		pendingChangedImg.PendingImage = domain.MarshalPendingImage("img_2")
		assert.Equal(t, candidateMarkSuper, evaluateRolloutCandidate(r, pendingChangedImg, pendingTracked))

		pendingChangedRollout := pendingInst
		pendingChangedRollout.LastRuntimeRolloutID = ""
		assert.Equal(t, candidateMarkSuper, evaluateRolloutCandidate(r, pendingChangedRollout, pendingTracked))

		pendingConverged := pendingInst
		pendingConverged.RuntimeVersionID = "rtv_2"
		pendingConverged.PendingRuntimeVersionID = pgtype.Text{}
		pendingConverged.LastRuntimeRolloutID = ""
		assert.Equal(t, candidateMarkApplied, evaluateRolloutCandidate(r, pendingConverged, pendingTracked))

		for _, terminal := range []string{"upgrading", "applied", "failed", "superseded"} {
			tr := &sqlc.RuntimeRolloutInstance{RolloutID: r.ID, InstanceID: base.ID, Status: terminal, AppliedMutationSeq: 7}
			assert.Equal(t, candidateSkip, evaluateRolloutCandidate(r, pendingInst, tr))
		}
	})
}

func TestRolloutProgressUsesEffectiveSandboxRuntime(t *testing.T) {
	r := sqlc.RuntimeRollout{ID: "rro_1", RuntimeVersionID: "rtv_b", Strategy: "on_next_start"}
	tracked := sqlc.RuntimeRolloutInstance{RolloutID: r.ID, InstanceID: "ins_1", Status: "pending", AppliedMutationSeq: 9}
	inst := sqlc.AgentInstance{
		ID: "ins_1", DataClass: domain.DataClassDurable, State: string(domain.StateRunning),
		RuntimeVersionID: "rtv_b", Image: "registry.example/runtime-b", SandboxImage: text("registry.example/runtime-a@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
		SandboxRuntimeVersionID: text("rtv_a"), LastRuntimeRolloutID: r.ID, RuntimeVersionMutationSeq: 9,
	}
	if got := evaluateTrackedNonUpgrading(r.ID, r.RuntimeVersionID, tracked, inst); got != nonUpgradingFailed {
		t.Fatalf("control-plane version B with sandbox version A must require recovery: %q", got)
	}
	inst.SandboxImage = text(inst.Image)
	inst.SandboxRuntimeVersionID = text("rtv_b")
	if got := evaluateTrackedNonUpgrading(r.ID, r.RuntimeVersionID, tracked, inst); got != nonUpgradingApplied {
		t.Fatalf("verified sandbox version B should be applied, got %q", got)
	}
	stale := sqlc.RuntimeRollout{MetadataRevision: 6}
	current := sqlc.RuntimeVersion{MetadataRevision: 7}
	if runtimeRolloutMetadataCurrent(stale, current) {
		t.Fatal("changed runtime metadata must invalidate the rollout evidence generation")
	}
	decision := evaluateUpgradingTransition(upgradingEvalInput{
		OpStatus: lifecycle.OpStatusSucceeded, RolloutID: r.ID, TargetRuntimeID: r.RuntimeVersionID,
		AppliedMutationSeq: 9, InstanceLastRolloutID: r.ID, InstanceMutationSeq: 9,
		InstanceRuntimeID: r.RuntimeVersionID, InstanceSandboxStale: true,
	})
	if decision.NextStatus != "failed" || !decision.ClearOperationID {
		t.Fatalf("a completed operation with stale retained sandbox must require explicit recovery, got %+v", decision)
	}
}

func TestRolloutRecoveryDeadlineIsBoundedFromRollbackStart(t *testing.T) {
	started := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	r := sqlc.RuntimeRollout{RolledBackAt: pgtype.Timestamptz{Time: started, Valid: true}}
	for _, tc := range []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before deadline", now: started.Add(runtimeRolloutRecoveryTimeout - time.Nanosecond)},
		{name: "at deadline", now: started.Add(runtimeRolloutRecoveryTimeout), want: true},
		{name: "well after deadline", now: started.Add(4 * runtimeRolloutRecoveryTimeout), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rolloutRecoveryExpired(r, tc.now); got != tc.want {
				t.Fatalf("rolloutRecoveryExpired=%v want %v", got, tc.want)
			}
		})
	}
}

func TestEvaluateRollbackInstanceCategorizationAndBuildPinning(t *testing.T) {
	const (
		rolloutID = "rlo_1"
		oldRT     = "rtv_1"
		targetRT  = "rtv_2"
	)

	appliedInst := sqlc.AgentInstance{
		ID:                        "ins_1",
		State:                     string(domain.StateRunning),
		RuntimeVersionID:          targetRT,
		LastRuntimeRolloutID:      rolloutID,
		RuntimeVersionMutationSeq: 4,
	}
	appliedTracked := sqlc.RuntimeRolloutInstance{
		RolloutID:                rolloutID,
		InstanceID:               "ins_1",
		Status:                   "applied",
		PreviousRuntimeVersionID: text(oldRT),
		AppliedMutationSeq:       4,
	}

	t.Run("compatible_standard_instance_executes_rollback", func(t *testing.T) {
		dec := evaluateRollbackInstance(rollbackEvalInput{
			RolloutID:         rolloutID,
			TargetRuntimeID:   targetRT,
			Tracked:           appliedTracked,
			InstanceFound:     true,
			Instance:          appliedInst,
			PrevRuntimeFound:  true,
			PrevRuntimeStatus: domain.RuntimePublished,
			MigrationCompat:   runtimeMigrationCompatResult{Compatible: true},
		})
		assert.True(t, dec.ExecuteRollback)
		assert.Empty(t, dec.PinCustomImageID)
		assert.Empty(t, dec.PinCustomImageBuild)
	})

	t.Run("compatible_custom_image_instance_pins_previous_build_id", func(t *testing.T) {
		tr := appliedTracked
		tr.PreviousCustomImageID = text("img_1")
		tr.PreviousCustomImageBuildID = text("bld_prev_123")
		dec := evaluateRollbackInstance(rollbackEvalInput{
			RolloutID:             rolloutID,
			TargetRuntimeID:       targetRT,
			Tracked:               tr,
			InstanceFound:         true,
			Instance:              appliedInst,
			PrevRuntimeFound:      true,
			PrevRuntimeStatus:     domain.RuntimePublished,
			MigrationCompat:       runtimeMigrationCompatResult{Compatible: true},
			PrevCustomBuildUsable: true,
		})
		assert.True(t, dec.ExecuteRollback)
		assert.Equal(t, "img_1", dec.PinCustomImageID)
		assert.Equal(t, "bld_prev_123", dec.PinCustomImageBuild)
	})

	t.Run("missing_previous_custom_build_becomes_skipped_incompatible", func(t *testing.T) {
		tr := appliedTracked
		tr.PreviousCustomImageID = text("img_1")
		tr.PreviousCustomImageBuildID = text("bld_gone")
		dec := evaluateRollbackInstance(rollbackEvalInput{
			RolloutID:             rolloutID,
			TargetRuntimeID:       targetRT,
			Tracked:               tr,
			InstanceFound:         true,
			Instance:              appliedInst,
			PrevRuntimeFound:      true,
			PrevRuntimeStatus:     domain.RuntimePublished,
			MigrationCompat:       runtimeMigrationCompatResult{Compatible: true},
			PrevCustomBuildUsable: false,
		})
		assert.False(t, dec.ExecuteRollback)
		assert.Equal(t, domain.RuntimeRolloutRollbackStateSkippedIncompatible, dec.NextState)
	})

	t.Run("incompatible_t3_migrations_becomes_skipped_incompatible", func(t *testing.T) {
		dec := evaluateRollbackInstance(rollbackEvalInput{
			RolloutID:         rolloutID,
			TargetRuntimeID:   targetRT,
			Tracked:           appliedTracked,
			InstanceFound:     true,
			Instance:          appliedInst,
			PrevRuntimeFound:  true,
			PrevRuntimeStatus: domain.RuntimePublished,
			MigrationCompat:   runtimeMigrationCompatResult{Compatible: false, Unknown: []int{55, 56}, Reason: "incompatible_t3_migrations"},
		})
		assert.False(t, dec.ExecuteRollback)
		assert.Equal(t, domain.RuntimeRolloutRollbackStateSkippedIncompatible, dec.NextState)
		assert.Contains(t, dec.Reason, "55")
	})

	t.Run("externally_overridden_becomes_skipped_overridden", func(t *testing.T) {
		overridden := appliedInst
		overridden.LastRuntimeRolloutID = ""
		overridden.RuntimeVersionMutationSeq = 5
		dec := evaluateRollbackInstance(rollbackEvalInput{
			RolloutID:         rolloutID,
			TargetRuntimeID:   targetRT,
			Tracked:           appliedTracked,
			InstanceFound:     true,
			Instance:          overridden,
			PrevRuntimeFound:  true,
			PrevRuntimeStatus: domain.RuntimePublished,
			MigrationCompat:   runtimeMigrationCompatResult{Compatible: true},
		})
		assert.False(t, dec.ExecuteRollback)
		assert.Equal(t, domain.RuntimeRolloutRollbackStateSkippedOverridden, dec.NextState)
	})

	t.Run("unapplied_clears_rollout_pending_and_becomes_skipped_not_applied", func(t *testing.T) {
		unapplied := appliedInst
		unapplied.RuntimeVersionID = oldRT
		unapplied.PendingRuntimeVersionID = text(targetRT)
		tr := appliedTracked
		tr.Status = "pending"
		dec := evaluateRollbackInstance(rollbackEvalInput{
			RolloutID:         rolloutID,
			TargetRuntimeID:   targetRT,
			Tracked:           tr,
			InstanceFound:     true,
			Instance:          unapplied,
			PrevRuntimeFound:  true,
			PrevRuntimeStatus: domain.RuntimePublished,
			MigrationCompat:   runtimeMigrationCompatResult{Compatible: true},
		})
		assert.False(t, dec.ExecuteRollback)
		assert.True(t, dec.ClearRolloutPending)
		assert.Equal(t, domain.RuntimeRolloutRollbackStateSkippedNotApplied, dec.NextState)
	})

	t.Run("active_op_becomes_waiting_active_op", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			activeInst bool
			activeRoll bool
			state      domain.InstanceState
		}{
			{"active instance op", true, false, domain.StateRunning},
			{"active rollout op", false, true, domain.StateRunning},
			{"transient restarting state", false, false, domain.StateRestarting},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inst := appliedInst
				inst.State = string(tc.state)
				dec := evaluateRollbackInstance(rollbackEvalInput{
					RolloutID:               rolloutID,
					TargetRuntimeID:         targetRT,
					Tracked:                 appliedTracked,
					InstanceFound:           true,
					Instance:                inst,
					HasActiveInstanceOp:     tc.activeInst,
					ActiveRolloutOpInFlight: tc.activeRoll,
				})
				assert.False(t, dec.ExecuteRollback)
				assert.Equal(t, domain.RuntimeRolloutRollbackStateWaitingActiveOp, dec.NextState)
			})
		}
	})
}

func TestSummarizeRollbackAndFourBucketCompletion(t *testing.T) {
	rows := []sqlc.RuntimeRolloutInstance{
		{RollbackState: ""},
		{RollbackState: domain.RuntimeRolloutRollbackStatePending},
		{RollbackState: domain.RuntimeRolloutRollbackStateRollingBack},
		{RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
		{RollbackState: domain.RuntimeRolloutRollbackStateRolledBack},
		{RollbackState: domain.RuntimeRolloutRollbackStateFailed},
		{RollbackState: domain.RuntimeRolloutRollbackStateSkippedIncompatible},
		{RollbackState: domain.RuntimeRolloutRollbackStateSkippedOverridden},
		{RollbackState: domain.RuntimeRolloutRollbackStateSkippedNotApplied},
		{RollbackState: domain.RuntimeRolloutRollbackStateWaitingActiveOp},
	}
	got := summarizeRollback(rows)
	assert.Equal(t, RuntimeRolloutRollbackSummary{
		Pending:             2,
		RollingBack:         1,
		RolledBack:          2,
		Failed:              1,
		SkippedIncompatible: 1,
		SkippedOverridden:   1,
		SkippedNotApplied:   1,
		WaitingActiveOp:     1,
	}, got)

	for mask := range 16 {
		s := RuntimeRolloutRollbackSummary{
			RolledBack:          3,
			Failed:              1,
			SkippedIncompatible: 2,
			SkippedOverridden:   1,
			SkippedNotApplied:   4,
		}
		var activeRolloutOps int64
		if mask&1 != 0 {
			s.Pending = 1
		}
		if mask&2 != 0 {
			s.RollingBack = 1
		}
		if mask&4 != 0 {
			s.WaitingActiveOp = 1
		}
		if mask&8 != 0 {
			activeRolloutOps = 1
		}
		assert.Equal(t, mask == 0, rollbackFinished(s, activeRolloutOps), fmt.Sprintf("mask=%04b", mask))
	}
}

func TestRolloutPreviousVersionAdmission(t *testing.T) {
	for _, tc := range []struct {
		status  string
		allowed bool
	}{
		{domain.RuntimePublished, true},
		{domain.RuntimeDeprecated, true},
		{domain.RuntimeTesting, false},
		{domain.RuntimeBlocked, false},
		{"", false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			dec := evaluateRollbackInstance(rollbackEvalInput{
				RolloutID: "rro_1", TargetRuntimeID: "rtv_target", InstanceFound: true,
				Instance:         sqlc.AgentInstance{State: string(domain.StateStopped), LastRuntimeRolloutID: "rro_1", RuntimeVersionID: "rtv_target"},
				Tracked:          sqlc.RuntimeRolloutInstance{PreviousRuntimeVersionID: text("rtv_old"), PreviousImage: "image_old"},
				PrevRuntimeFound: true, PrevRuntimeStatus: tc.status, MigrationCompat: runtimeMigrationCompatResult{Compatible: true},
			})
			require.Equal(t, tc.allowed, dec.ExecuteRollback)
			if !tc.allowed {
				require.Equal(t, domain.RuntimeRolloutRollbackStateSkippedIncompatible, dec.NextState)
			}
		})
	}
}
