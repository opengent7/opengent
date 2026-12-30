package audit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/auth"
)

func TestBuildCloudResourceLifecycleEntryValidationMatrix(t *testing.T) {
	base := CloudResourceLifecycleAction{
		TenantID:      "tnt_1",
		ActionKind:    CloudActionProvision,
		TriggerSource: TriggerLifecycleWorker,
		TargetID:      "tgt_1",
		Outcome:       OutcomeDispatched,
	}

	cases := []struct {
		name    string
		ctx     context.Context
		mutate  func(*CloudResourceLifecycleAction)
		wantErr string
	}{
		{
			name:    "missing tenant_id rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.TenantID = "  " },
			wantErr: "tenant_id",
		},
		{
			name:    "missing target_id rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.TargetID = "" },
			wantErr: "target_id",
		},
		{
			name:    "invalid action_kind rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.ActionKind = "bogus" },
			wantErr: "action_kind",
		},
		{
			name:    "invalid trigger_source rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.TriggerSource = "bogus" },
			wantErr: "trigger_source",
		},
		{
			name:    "invalid outcome rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.Outcome = "bogus" },
			wantErr: "outcome",
		},
		{
			name:    "invalid billing_state rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.BillingState = "bogus" },
			wantErr: "billing_state",
		},
		{
			name:    "negative fence_seq rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.FenceSeq = -1 },
			wantErr: "fence_seq",
		},
		{
			name:    "negative reserved_disk_bytes rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.ReservedDiskBytes = Int64Ptr(-10) },
			wantErr: "reserved_disk_bytes",
		},
		{
			name:    "invalid actor_type rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.ActorType = "bot" },
			wantErr: "actor_type",
		},
		{
			name:    "user actor_type without actor_id or auth ctx rejected",
			ctx:     context.Background(),
			mutate:  func(a *CloudResourceLifecycleAction) { a.ActorType = ActorUser; a.ActorID = "" },
			wantErr: "actor_id",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := base
			tc.mutate(&a)
			_, err := BuildCloudResourceLifecycleEntry(tc.ctx, a)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestRecordCloudResourceLifecycleActionAllEnumsAndFields(t *testing.T) {
	baseTime := time.Unix(1_800_000_000, 0).UTC()
	rec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})
	w := &singleOnlyAuditWriter{}

	t.Run("nil recorder is safe no-op", func(t *testing.T) {
		if err := RecordCloudResourceLifecycleAction(context.Background(), nil, w, CloudResourceLifecycleAction{}); err != nil {
			t.Fatalf("nil recorder returned error: %v", err)
		}
		if len(w.calls) != 0 {
			t.Fatalf("nil recorder wrote %d audit rows", len(w.calls))
		}
	})

	t.Run("full spec fields and zero-value pointer preservation", func(t *testing.T) {
		w.calls = nil
		err := RecordCloudResourceLifecycleAction(context.Background(), rec, w, CloudResourceLifecycleAction{
			TenantID:          "tnt_alpha",
			ActionKind:        CloudActionOOBReconcile,
			TriggerSource:     TriggerAdminReconcile,
			ActorType:         ActorUser,
			ActorID:           "usr_admin",
			ActorRole:         "super_admin",
			TargetID:          "tgt_byoc",
			InstanceID:        "ins_1",
			PlacementID:       "plm_1",
			IntentID:          "plm_intent",
			OrphanCleanupID:   "ocl_1",
			OperationID:       "op_1",
			MigrationID:       "mig_1",
			AttemptID:         "op_1.2",
			FenceSeq:          7,
			ProviderHandle:    "i-0abc123",
			BillingState:      BillingStateDeletedVerified,
			ReservedCompute:   BoolPtr(false),
			ReservedDiskBytes: Int64Ptr(0),
			Outcome:           OutcomeOOBReconciled,
			ErrorCode:         "ERR_LINE1\nsecret-token-should-be-stripped",
		})
		if err != nil {
			t.Fatalf("RecordCloudResourceLifecycleAction: %v", err)
		}
		if len(w.calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(w.calls))
		}
		row := w.calls[0]
		if !row.TenantID.Valid || row.TenantID.String != "tnt_alpha" {
			t.Fatalf("TenantID = %+v, want tnt_alpha", row.TenantID)
		}
		if row.Action != ActionCloudResourceLifecycle || row.ResourceType != ResourceTypeTarget || row.ResourceID != "tgt_byoc" {
			t.Fatalf("row header = (%q,%q,%q)", row.Action, row.ResourceType, row.ResourceID)
		}
		if row.ActorType != ActorUser || row.ActorID != "usr_admin" || row.ActorRole != "super_admin" {
			t.Fatalf("actor = (%q,%q,%q)", row.ActorType, row.ActorID, row.ActorRole)
		}
		if row.Result != ResultSuccess {
			t.Fatalf("Result = %q, want %q", row.Result, ResultSuccess)
		}
		var params map[string]any
		if err := json.Unmarshal(row.ParamsDigest, &params); err != nil {
			t.Fatalf("unmarshal params: %v", err)
		}
		wantStrings := map[string]string{
			"action_kind":       "oob_reconcile",
			"trigger_source":    "admin_reconcile",
			"actor_type":        "user",
			"actor_id":          "usr_admin",
			"target_id":         "tgt_byoc",
			"instance_id":       "ins_1",
			"placement_id":      "plm_1",
			"intent_id":         "plm_intent",
			"orphan_cleanup_id": "ocl_1",
			"operation_id":      "op_1",
			"migration_id":      "mig_1",
			"attempt_id":        "op_1.2",
			"provider_handle":   "i-0abc123",
			"billing_state":     "deleted_verified",
			"outcome":           "oob_reconciled",
			"error_code":        "ERR_LINE1",
		}
		for k, want := range wantStrings {
			if got, ok := params[k].(string); !ok || got != want {
				t.Fatalf("params[%q] = %#v, want %q", k, params[k], want)
			}
		}
		if got, ok := params["fence_seq"].(float64); !ok || int64(got) != 7 {
			t.Fatalf("fence_seq = %#v, want 7", params["fence_seq"])
		}
		if got, ok := params["reserved_compute"].(bool); !ok || got != false {
			t.Fatalf("reserved_compute = %#v, want false", params["reserved_compute"])
		}
		if got, ok := params["reserved_disk_bytes"].(float64); !ok || int64(got) != 0 {
			t.Fatalf("reserved_disk_bytes = %#v, want 0", params["reserved_disk_bytes"])
		}
	})

	t.Run("omits empty optional fields and maps failure outcomes", func(t *testing.T) {
		failureOutcomes := []CloudResourceActionOutcome{
			OutcomeFailed,
			OutcomeAbortedPostRetirementModified,
			OutcomeUnknownPendingReconcile,
		}
		for _, out := range failureOutcomes {
			w.calls = nil
			err := RecordCloudResourceLifecycleAction(context.Background(), rec, w, CloudResourceLifecycleAction{
				TenantID:      "tnt_beta",
				ActionKind:    CloudActionStop,
				TriggerSource: TriggerMigrationWorker,
				TargetID:      "tgt_2",
				Outcome:       out,
				ErrorCode:     "NODE_TIMEOUT",
			})
			if err != nil {
				t.Fatalf("outcome %s: %v", out, err)
			}
			row := w.calls[0]
			if row.Result != ResultFailure {
				t.Fatalf("outcome %s Result = %q, want %q", out, row.Result, ResultFailure)
			}
			if row.ActorType != ActorSystem || row.ActorID != "migration_worker" {
				t.Fatalf("outcome %s actor = (%q,%q), want (system,migration_worker)", out, row.ActorType, row.ActorID)
			}
			var params map[string]any
			if err := json.Unmarshal(row.ParamsDigest, &params); err != nil {
				t.Fatal(err)
			}
			for _, omitted := range []string{
				"instance_id", "placement_id", "intent_id", "orphan_cleanup_id",
				"operation_id", "migration_id", "attempt_id", "fence_seq",
				"provider_handle", "billing_state", "reserved_compute", "reserved_disk_bytes",
			} {
				if _, exists := params[omitted]; exists {
					t.Fatalf("outcome %s unexpectedly emitted optional key %q", out, omitted)
				}
			}
		}
	})

	t.Run("derives service account actor from context when omitted", func(t *testing.T) {
		w.calls = nil
		saCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "sa_42", TokenID: "sat_1"})
		err := RecordCloudResourceLifecycleAction(saCtx, rec, w, CloudResourceLifecycleAction{
			TenantID:      "tnt_sa",
			ActionKind:    CloudActionDeleteCompute,
			TriggerSource: TriggerUserAPI,
			TargetID:      "tgt_3",
			Outcome:       OutcomeDispatched,
		})
		if err != nil {
			t.Fatalf("service account record: %v", err)
		}
		row := w.calls[0]
		if row.ActorType != ActorServiceAccount || row.ActorID != "sa_42" {
			t.Fatalf("actor = (%q,%q), want (service_account,sa_42)", row.ActorType, row.ActorID)
		}
	})
}
