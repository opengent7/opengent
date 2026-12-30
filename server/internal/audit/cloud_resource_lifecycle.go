package audit

import (
	"context"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/auth"
)

const (
	ActionCloudResourceLifecycle = "recordCloudResourceLifecycleAction"
	ResourceTypeTarget           = "target"
	ErrorCodeUnclassified        = "UNCLASSIFIED_ERROR"
)

type CloudResourceActionKind string

const (
	CloudActionProvision        CloudResourceActionKind = "provision"
	CloudActionStart            CloudResourceActionKind = "start"
	CloudActionStop             CloudResourceActionKind = "stop"
	CloudActionRetire           CloudResourceActionKind = "retire"
	CloudActionDeleteCompute    CloudResourceActionKind = "delete_compute"
	CloudActionDeleteDisk       CloudResourceActionKind = "delete_disk"
	CloudActionPurgeVolumes     CloudResourceActionKind = "purge_volumes"
	CloudActionReconcileUnknown CloudResourceActionKind = "reconcile_unknown"
	CloudActionOOBReconcile     CloudResourceActionKind = "oob_reconcile"
)

func (k CloudResourceActionKind) Valid() bool {
	switch k {
	case CloudActionProvision,
		CloudActionStart,
		CloudActionStop,
		CloudActionRetire,
		CloudActionDeleteCompute,
		CloudActionDeleteDisk,
		CloudActionPurgeVolumes,
		CloudActionReconcileUnknown,
		CloudActionOOBReconcile:
		return true
	}
	return false
}

type CloudResourceTriggerSource string

const (
	TriggerUserAPI           CloudResourceTriggerSource = "user_api"
	TriggerLifecycleWorker   CloudResourceTriggerSource = "lifecycle_worker"
	TriggerReclaimSweep      CloudResourceTriggerSource = "reclaim_sweep"
	TriggerMigrationWorker   CloudResourceTriggerSource = "migration_worker"
	TriggerSpotEvictionEvent CloudResourceTriggerSource = "spot_eviction_event"
	TriggerAdminReconcile    CloudResourceTriggerSource = "admin_reconcile"
)

func (s CloudResourceTriggerSource) Valid() bool {
	switch s {
	case TriggerUserAPI,
		TriggerLifecycleWorker,
		TriggerReclaimSweep,
		TriggerMigrationWorker,
		TriggerSpotEvictionEvent,
		TriggerAdminReconcile:
		return true
	}
	return false
}

type CloudResourceBillingState string

const (
	BillingStateRunningBilled      CloudResourceBillingState = "running_billed"
	BillingStateStoppedStorageOnly CloudResourceBillingState = "stopped_storage_only"
	BillingStateStoppedFullRate    CloudResourceBillingState = "stopped_full_rate"
	BillingStateRetiredPendingStop CloudResourceBillingState = "retired_pending_stop"
	BillingStateDeletedVerified    CloudResourceBillingState = "deleted_verified"
)

func (b CloudResourceBillingState) Valid() bool {
	switch b {
	case BillingStateRunningBilled,
		BillingStateStoppedStorageOnly,
		BillingStateStoppedFullRate,
		BillingStateRetiredPendingStop,
		BillingStateDeletedVerified:
		return true
	}
	return false
}

type CloudResourceActionOutcome string

const (
	OutcomeDispatched                    CloudResourceActionOutcome = "dispatched"
	OutcomeSucceeded                     CloudResourceActionOutcome = "succeeded"
	OutcomeFailed                        CloudResourceActionOutcome = "failed"
	OutcomeUnknownPendingReconcile       CloudResourceActionOutcome = "unknown_pending_reconcile"
	OutcomeAbortedPostRetirementModified CloudResourceActionOutcome = "aborted_post_retirement_modified"
	OutcomeReconciledAbsent              CloudResourceActionOutcome = "reconciled_absent"
	OutcomeReconciledLateArrival         CloudResourceActionOutcome = "reconciled_late_arrival"
	OutcomeRetryIdempotentNoop           CloudResourceActionOutcome = "retry_idempotent_noop"
	OutcomeOOBReconciled                 CloudResourceActionOutcome = "oob_reconciled"
)

func (o CloudResourceActionOutcome) Valid() bool {
	switch o {
	case OutcomeDispatched,
		OutcomeSucceeded,
		OutcomeFailed,
		OutcomeUnknownPendingReconcile,
		OutcomeAbortedPostRetirementModified,
		OutcomeReconciledAbsent,
		OutcomeReconciledLateArrival,
		OutcomeRetryIdempotentNoop,
		OutcomeOOBReconciled:
		return true
	}
	return false
}

func BoolPtr(v bool) *bool { return &v }

func Int64Ptr(v int64) *int64 { return &v }

type CloudResourceLifecycleAction struct {
	ID                string
	TenantID          string
	ActionKind        CloudResourceActionKind
	TriggerSource     CloudResourceTriggerSource
	ActorType         string
	ActorID           string
	ActorRole         string
	TargetID          string
	InstanceID        string
	PlacementID       string
	IntentID          string
	OrphanCleanupID   string
	OperationID       string
	MigrationID       string
	AttemptID         string
	FenceSeq          int64
	ProviderHandle    string
	BillingState      CloudResourceBillingState
	ReservedCompute   *bool
	ReservedDiskBytes *int64
	Outcome           CloudResourceActionOutcome
	ErrorCode         string
}

func defaultCloudLifecycleActorID(trigger CloudResourceTriggerSource) string {
	switch trigger {
	case TriggerLifecycleWorker:
		return "lifecycle"
	case TriggerMigrationWorker:
		return "migration_worker"
	case TriggerReclaimSweep:
		return "reclaim_sweep"
	case TriggerAdminReconcile:
		return "admin_reconcile"
	default:
		return "system"
	}
}

var (
	canonicalCloudLifecycleErrorCodes = map[string]struct{}{
		"REGISTRY_SECRET_FORBIDDEN":   {},
		"daytona_api_key_permissions": {},
		"HOST_KEY_BINDING_MISSING":    {},
		"HOST_KEY_BINDING_MISMATCH":   {},
		"SSH_HOST_KEY_MISSING":        {},
		"SSH_HOST_KEY_INVALID":        {},
		"HOST_KEY_MISMATCH":           {},
	}
	secretAuditCodePrefixes = map[string]struct{}{
		"secret":      {},
		"sk":          {},
		"pk":          {},
		"rk":          {},
		"ak":          {},
		"ogi":         {},
		"ogk":         {},
		"ogp":         {},
		"ogt":         {},
		"ogr":         {},
		"nap":         {},
		"pat":         {},
		"ghp":         {},
		"gho":         {},
		"ghu":         {},
		"ghs":         {},
		"ghr":         {},
		"glpat":       {},
		"xoxb":        {},
		"xoxp":        {},
		"akia":        {},
		"asia":        {},
		"bearer":      {},
		"basic":       {},
		"jwt":         {},
		"apikey":      {},
		"passwd":      {},
		"password":    {},
		"credential":  {},
		"credentials": {},
		"token":       {},
		"authkey":     {},
		"privatekey":  {},
		"accesskey":   {},
	}
	secretAuditSubstrings = []string{
		"secret",
		"bearer",
		"password",
		"passwd",
		"apikey",
		"privatekey",
		"accesskey",
		"authkey",
		"token",
		"credential",
	}
	secretHandleSubstrings = []string{
		"secret",
		"bearer",
		"password",
		"passwd",
		"apikey",
		"api_key",
		"private_key",
		"credential",
	}
	secretHandlePrefixes = []string{
		"sk-",
		"sk_",
		"pk-",
		"pk_",
		"rk-",
		"rk_",
		"ogi_",
		"ogk_",
		"ogp_",
		"ogt_",
		"ogr_",
		"nap_",
		"pat_",
		"ghp_",
		"gho_",
		"ghu_",
		"ghs_",
		"ghr_",
		"glpat-",
		"xoxb-",
		"xoxp-",
		"eyj",
		"akia",
		"asia",
	}
)

func isStrictAuditErrorCode(s string) bool {
	if len(s) < 2 || len(s) > 64 {
		return false
	}
	var upper bool
	switch {
	case s[0] >= 'A' && s[0] <= 'Z':
		upper = true
	case s[0] >= 'a' && s[0] <= 'z':
		upper = false
	default:
		return false
	}
	if s[len(s)-1] == '_' {
		return false
	}
	prevUnderscore := false
	for i := 1; i < len(s); i++ {
		b := s[i]
		if b == '_' {
			if prevUnderscore {
				return false
			}
			prevUnderscore = true
			continue
		}
		prevUnderscore = false
		if b >= '0' && b <= '9' {
			continue
		}
		if upper {
			if b < 'A' || b > 'Z' {
				return false
			}
		} else {
			if b < 'a' || b > 'z' {
				return false
			}
		}
	}
	return true
}

func looksLikeSecretAuditCode(s string) bool {
	low := strings.ToLower(s)
	for _, sub := range secretAuditSubstrings {
		if strings.Contains(low, sub) {
			return true
		}
	}
	segs := strings.Split(low, "_")
	if _, bad := secretAuditCodePrefixes[segs[0]]; bad {
		return true
	}
	for i := 0; i+1 < len(segs); i++ {
		if segs[i+1] == "key" {
			switch segs[i] {
			case "api", "private", "access", "auth", "secret":
				return true
			}
		}
	}
	return false
}

func sanitizeAuditErrorCode(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if _, ok := canonicalCloudLifecycleErrorCodes[s]; ok {
		return s
	}
	if !isStrictAuditErrorCode(s) || looksLikeSecretAuditCode(s) {
		return ErrorCodeUnclassified
	}
	return s
}

func sanitizeAuditProviderHandle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 256 {
		return ""
	}
	if strings.Contains(s, "://") {
		return ""
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b <= 0x20 || b >= 0x7f {
			return ""
		}
		switch b {
		case '?', '#', '=', '"', '\'', ';', '\\':
			return ""
		}
	}
	low := strings.ToLower(s)
	for _, sub := range secretHandleSubstrings {
		if strings.Contains(low, sub) {
			return ""
		}
	}
	for _, pre := range secretHandlePrefixes {
		if strings.HasPrefix(low, pre) {
			return ""
		}
	}
	return s
}

func BuildCloudResourceLifecycleEntry(ctx context.Context, a CloudResourceLifecycleAction) (Entry, error) {
	tenantID := strings.TrimSpace(a.TenantID)
	if tenantID == "" {
		return Entry{}, fmt.Errorf("cloud resource lifecycle audit requires tenant_id")
	}
	targetID := strings.TrimSpace(a.TargetID)
	if targetID == "" {
		return Entry{}, fmt.Errorf("cloud resource lifecycle audit requires target_id")
	}
	if !a.ActionKind.Valid() {
		return Entry{}, fmt.Errorf("invalid cloud resource lifecycle action_kind %q", a.ActionKind)
	}
	if !a.TriggerSource.Valid() {
		return Entry{}, fmt.Errorf("invalid cloud resource lifecycle trigger_source %q", a.TriggerSource)
	}
	if !a.Outcome.Valid() {
		return Entry{}, fmt.Errorf("invalid cloud resource lifecycle outcome %q", a.Outcome)
	}
	if a.BillingState != "" && !a.BillingState.Valid() {
		return Entry{}, fmt.Errorf("invalid cloud resource lifecycle billing_state %q", a.BillingState)
	}
	if a.FenceSeq < 0 {
		return Entry{}, fmt.Errorf("invalid negative cloud resource lifecycle fence_seq %d", a.FenceSeq)
	}
	if a.ReservedDiskBytes != nil && *a.ReservedDiskBytes < 0 {
		return Entry{}, fmt.Errorf("invalid negative cloud resource lifecycle reserved_disk_bytes %d", *a.ReservedDiskBytes)
	}

	ident, hasAuth := auth.FromContext(ctx)
	actorType := strings.TrimSpace(a.ActorType)
	actorID := strings.TrimSpace(a.ActorID)
	if actorType == "" {
		if hasAuth {
			actorType = ActorUser
			if ident.IsServiceAccount() {
				actorType = ActorServiceAccount
			}
			if actorID == "" {
				actorID = strings.TrimSpace(ident.UserID)
			}
		} else {
			actorType = ActorSystem
		}
	}
	switch actorType {
	case ActorSystem:
		if actorID == "" {
			actorID = defaultCloudLifecycleActorID(a.TriggerSource)
		}
	case ActorUser, ActorServiceAccount:
		if actorID == "" && hasAuth {
			actorID = strings.TrimSpace(ident.UserID)
		}
		if actorID == "" {
			return Entry{}, fmt.Errorf("cloud resource lifecycle audit requires actor_id for actor_type %q", actorType)
		}
	default:
		return Entry{}, fmt.Errorf("invalid cloud resource lifecycle actor_type %q", actorType)
	}

	params := map[string]any{
		"action_kind":    string(a.ActionKind),
		"trigger_source": string(a.TriggerSource),
		"actor_type":     actorType,
		"actor_id":       actorID,
		"target_id":      targetID,
		"outcome":        string(a.Outcome),
	}
	if v := strings.TrimSpace(a.InstanceID); v != "" {
		params["instance_id"] = v
	}
	if v := strings.TrimSpace(a.PlacementID); v != "" {
		params["placement_id"] = v
	}
	if v := strings.TrimSpace(a.IntentID); v != "" {
		params["intent_id"] = v
	}
	if v := strings.TrimSpace(a.OrphanCleanupID); v != "" {
		params["orphan_cleanup_id"] = v
	}
	if v := strings.TrimSpace(a.OperationID); v != "" {
		params["operation_id"] = v
	}
	if v := strings.TrimSpace(a.MigrationID); v != "" {
		params["migration_id"] = v
	}
	if v := strings.TrimSpace(a.AttemptID); v != "" {
		params["attempt_id"] = v
	}
	if a.FenceSeq > 0 {
		params["fence_seq"] = a.FenceSeq
	}
	if v := sanitizeAuditProviderHandle(a.ProviderHandle); v != "" {
		params["provider_handle"] = v
	}
	if a.BillingState != "" {
		params["billing_state"] = string(a.BillingState)
	}
	if a.ReservedCompute != nil {
		params["reserved_compute"] = *a.ReservedCompute
	}
	if a.ReservedDiskBytes != nil {
		params["reserved_disk_bytes"] = *a.ReservedDiskBytes
	}
	if v := sanitizeAuditErrorCode(a.ErrorCode); v != "" {
		params["error_code"] = v
	}

	result := ResultSuccess
	switch a.Outcome {
	case OutcomeFailed, OutcomeAbortedPostRetirementModified, OutcomeUnknownPendingReconcile:
		result = ResultFailure
	}

	return Entry{
		ID:           strings.TrimSpace(a.ID),
		TenantID:     tenantID,
		ActorType:    actorType,
		ActorID:      actorID,
		ActorRole:    strings.TrimSpace(a.ActorRole),
		Action:       "recordCloudResourceLifecycleAction",
		ResourceType: "target",
		ResourceID:   targetID,
		Params:       params,
		Result:       result,
	}, nil
}

func RecordCloudResourceLifecycleAction(ctx context.Context, rec *Recorder, w Writer, a CloudResourceLifecycleAction) error {
	if rec == nil {
		return nil
	}
	entry, err := BuildCloudResourceLifecycleEntry(ctx, a)
	if err != nil {
		return err
	}
	return rec.Record(ctx, w, entry)
}
