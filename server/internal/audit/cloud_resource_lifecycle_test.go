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
			ErrorCode:         "NODE_TIMEOUT",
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
			"error_code":        "NODE_TIMEOUT",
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

func TestSanitizeAuditErrorCodeBoundaryMatrix(t *testing.T) {
	baseTime := time.Unix(1_800_000_000, 0).UTC()
	rec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})

	cases := []struct {
		name            string
		input           string
		wantCode        string
		wantOmitted     bool
		forbiddenSubstr []string
	}{
		{name: "empty omitted", input: "", wantOmitted: true},
		{name: "whitespace omitted", input: "   \t\n ", wantOmitted: true},
		{name: "upper snake code", input: "NODE_TIMEOUT", wantCode: "NODE_TIMEOUT"},
		{name: "trimmed upper snake", input: "  CAPTURE_FAILED  ", wantCode: "CAPTURE_FAILED"},
		{name: "lower snake code", input: "daytona_network_tier", wantCode: "daytona_network_tier"},
		{name: "canonical registry secret forbidden", input: "REGISTRY_SECRET_FORBIDDEN", wantCode: "REGISTRY_SECRET_FORBIDDEN"},
		{name: "canonical daytona api key permissions", input: "daytona_api_key_permissions", wantCode: "daytona_api_key_permissions"},
		{name: "canonical host key mismatch", input: "HOST_KEY_MISMATCH", wantCode: "HOST_KEY_MISMATCH"},
		{name: "canonical migration activation failed", input: "ACTIVATION_FAILED", wantCode: "ACTIVATION_FAILED"},
		{name: "opaque uppercase hex token rejected", input: "ABCDEF0123456789", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"ABCDEF0123456789"}},
		{name: "unlisted snake case code rejected", input: "UNKNOWN_UPSTREAM_OPAQUE_99", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"UNKNOWN_UPSTREAM_OPAQUE_99"}},
		{name: "secret prefix rejected", input: "SECRET_DISPLAY", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"SECRET_", "DISPLAY"}},
		{name: "secret middle segment rejected", input: "FOO_SECRET_BAR", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"SECRET_", "FOO_"}},
		{name: "secret trailing segment rejected", input: "MY_SECRET", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"MY_SECRET", "SECRET"}},
		{name: "secret word prefix no underscore", input: "SECRETTOKEN123", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"SECRET"}},
		{name: "embedded secret suffix without underscore", input: "ERR_SECRET123", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"SECRET"}},
		{name: "embedded token suffix without underscore", input: "ERR_TOKEN999", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"TOKEN"}},
		{name: "api key segment pair rejected", input: "API_KEY_LEAKED", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"API_KEY"}},
		{name: "opengent tunnel token rejected", input: "ogi_1234567890abcdef", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"ogi_", "1234567890"}},
		{name: "github pat prefix rejected", input: "ghp_1234567890abcdef", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"ghp_"}},
		{name: "bearer sk raw error rejected", input: "Bearer sk-ant-SECRET123", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"Bearer", "sk-ant", "SECRET"}},
		{name: "sk hyphen token rejected", input: "sk-ant-api03-1234567890", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"sk-ant", "1234567890"}},
		{name: "nap pat token rejected", input: "nap_SCOPE-SECRET-SELF42", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"nap_", "SECRET"}},
		{name: "pairing secret hyphen rejected", input: "PAIRING-SECRET", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"PAIRING", "SECRET"}},
		{name: "multiline error rejected completely", input: "ERR_LINE1\nsecret-token-should-be-stripped", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"ERR_LINE1", "secret-token"}},
		{name: "colon prefixed raw error rejected", input: "NODE_TIMEOUT: Bearer sk-12345", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"Bearer", "sk-12345"}},
		{name: "url with embedded creds rejected", input: "https://user:SECRET_PASS@api.example.com/v1", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"SECRET_", "api.example.com"}},
		{name: "jwt rejected", input: "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"eyJhbGci"}},
		{name: "mixed case rejected", input: "SecretValue", wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"SecretValue"}},
		{name: "single char rejected", input: "X", wantCode: ErrorCodeUnclassified},
		{name: "double underscore rejected", input: "NODE__FAILED", wantCode: ErrorCodeUnclassified},
		{name: "trailing underscore rejected", input: "NODE_FAILED_", wantCode: ErrorCodeUnclassified},
		{name: "over 64 chars rejected", input: strings.Repeat("A", 65), wantCode: ErrorCodeUnclassified},
		{name: "64 chars unlisted rejected", input: strings.Repeat("A", 64), wantCode: ErrorCodeUnclassified, forbiddenSubstr: []string{"AAAA"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &singleOnlyAuditWriter{}
			err := RecordCloudResourceLifecycleAction(context.Background(), rec, w, CloudResourceLifecycleAction{
				TenantID:      "tnt_sec",
				ActionKind:    CloudActionProvision,
				TriggerSource: TriggerLifecycleWorker,
				TargetID:      "tgt_sec",
				Outcome:       OutcomeFailed,
				ErrorCode:     tc.input,
			})
			if err != nil {
				t.Fatalf("RecordCloudResourceLifecycleAction: %v", err)
			}
			rawDigest := string(w.calls[0].ParamsDigest)
			for _, bad := range tc.forbiddenSubstr {
				if strings.Contains(rawDigest, bad) {
					t.Fatalf("params_digest leaked %q: %s", bad, rawDigest)
				}
			}
			var params map[string]any
			if err := json.Unmarshal(w.calls[0].ParamsDigest, &params); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got, exists := params["error_code"]
			if tc.wantOmitted {
				if exists {
					t.Fatalf("error_code = %#v, want omitted", got)
				}
				return
			}
			if !exists || got != tc.wantCode {
				t.Fatalf("error_code = %#v, want %q", got, tc.wantCode)
			}
		})
	}
}

func TestSanitizeAuditProviderHandleBoundaryMatrix(t *testing.T) {
	baseTime := time.Unix(1_800_000_000, 0).UTC()
	rec := NewRecorder(&steppingClock{cur: baseTime, step: time.Second})

	cases := []struct {
		name            string
		handle          string
		want            string
		forbiddenSubstr []string
	}{
		{name: "aws ec2 handle", handle: "i-0abc123", want: "i-0abc123"},
		{name: "aws arn handle", handle: "arn:aws:ec2:us-east-1:123456789012:instance/i-123", want: "arn:aws:ec2:us-east-1:123456789012:instance/i-123"},
		{name: "azure arm resource id", handle: "/subscriptions/sub-1/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm-1", want: "/subscriptions/sub-1/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm-1"},
		{name: "gcp resource path", handle: "projects/p1/zones/us-central1-a/instances/vm-7", want: "projects/p1/zones/us-central1-a/instances/vm-7"},
		{name: "bearer token stripped", handle: "Bearer sk-ant-SECRET123", want: "", forbiddenSubstr: []string{"Bearer", "sk-ant", "SECRET"}},
		{name: "url with creds stripped", handle: "https://user:SECRET_PASS@cloud.example.com/vm", want: "", forbiddenSubstr: []string{"SECRET_", "cloud.example.com"}},
		{name: "scheme-relative url with opaque creds stripped", handle: "//user:opaqueCred99@host/path", want: "", forbiddenSubstr: []string{"opaqueCred99", "host"}},
		{name: "scheme-relative network path stripped", handle: "//host.internal/vm-1", want: "", forbiddenSubstr: []string{"host.internal"}},
		{name: "bare userinfo authority stripped", handle: "user:opaqueCred99@host/path", want: "", forbiddenSubstr: []string{"opaqueCred99"}},
		{name: "bare colon credential stripped", handle: "user:opaqueCred99", want: "", forbiddenSubstr: []string{"opaqueCred99"}},
		{name: "malformed arn extra colon stripped", handle: "arn:aws:ec2:us-east-1:123456789012:instance/i-1:opaqueCred99", want: "", forbiddenSubstr: []string{"opaqueCred99"}},
		{name: "percent encoded handle stripped", handle: "vm-1%40opaque", want: "", forbiddenSubstr: []string{"opaque"}},
		{name: "path traversal stripped", handle: "../etc/passwd", want: "", forbiddenSubstr: []string{"passwd"}},
		{name: "secret marker stripped", handle: "SECRET_HANDLE_1", want: "", forbiddenSubstr: []string{"SECRET_"}},
		{name: "embedded secret stripped", handle: "vm-mysecret123", want: "", forbiddenSubstr: []string{"secret"}},
		{name: "ogi token stripped", handle: "ogi_1234567890abcdef", want: "", forbiddenSubstr: []string{"ogi_"}},
		{name: "sk token stripped", handle: "sk-ant-1234567890", want: "", forbiddenSubstr: []string{"sk-ant"}},
		{name: "multiline stripped", handle: "i-0abc123\nsecret=abc", want: "", forbiddenSubstr: []string{"secret=abc"}},
		{name: "query string stripped", handle: "vm-1?token=SECRET_1", want: "", forbiddenSubstr: []string{"SECRET_1"}},
		{name: "over 256 chars stripped", handle: strings.Repeat("x", 257), want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &singleOnlyAuditWriter{}
			err := RecordCloudResourceLifecycleAction(context.Background(), rec, w, CloudResourceLifecycleAction{
				TenantID:       "tnt_sec",
				ActionKind:     CloudActionProvision,
				TriggerSource:  TriggerLifecycleWorker,
				TargetID:       "tgt_sec",
				ProviderHandle: tc.handle,
				Outcome:        OutcomeSucceeded,
			})
			if err != nil {
				t.Fatalf("RecordCloudResourceLifecycleAction: %v", err)
			}
			rawDigest := string(w.calls[0].ParamsDigest)
			for _, bad := range tc.forbiddenSubstr {
				if strings.Contains(rawDigest, bad) {
					t.Fatalf("params_digest leaked %q: %s", bad, rawDigest)
				}
			}
			var params map[string]any
			if err := json.Unmarshal(w.calls[0].ParamsDigest, &params); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got, exists := params["provider_handle"]
			if tc.want == "" {
				if exists {
					t.Fatalf("provider_handle = %#v, want omitted", got)
				}
				return
			}
			if !exists || got != tc.want {
				t.Fatalf("provider_handle = %#v, want %q", got, tc.want)
			}
		})
	}
}
