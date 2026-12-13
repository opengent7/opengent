package eval

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

var (
	ErrRVRejectsEvalApproval   = errors.New("runtime_verification runs must never bind a #31 plugin eval approval")
	ErrShadowTrafficForbidden  = errors.New("model gateway shadow/mirror traffic is forbidden by D-144 (use trial-level A/B)")
	ErrConcurrencyLimitReached = errors.New("eval per-route concurrency limit reached")
	ErrTargetUnavailable       = errors.New("existing tenant execution target is unavailable; AgentEval will not auto-scale Fleet")
)

// ValidateSuiteSeed enforces D-144 seed boundaries: git_ref (default) or read-only fork_snapshot_ro.
// Ephemeral trials using fork_snapshot_ro MUST never write child snapshots back to the parent chain.
func ValidateSuiteSeed(seedKind, seedRef string) (string, error) {
	kind := strings.TrimSpace(seedKind)
	if kind == "" {
		kind = SeedKindGitRef
	}
	switch kind {
	case SeedKindGitRef, SeedKindForkSnapshotRO:
	default:
		return "", errs.New(errs.CodeInvalidArgument, fmt.Sprintf("unsupported eval seed_kind %q (want %q or %q)", kind, SeedKindGitRef, SeedKindForkSnapshotRO))
	}
	ref := strings.TrimSpace(seedRef)
	if ref == "" {
		return "", errs.New(errs.CodeInvalidArgument, "eval suite seed_ref is required")
	}
	if strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\x00\r\n\t ") || strings.Contains(strings.ToLower(ref), "ext::") {
		return "", errs.New(errs.CodeInvalidArgument, "eval suite seed_ref contains forbidden characters or protocol")
	}
	return kind, nil
}

// ValidateArms enforces Trial-level A/B separation and rejects any shadow/mirror traffic (D-144 (e)).
func ValidateArms(runKind string, arms []ArmSpec) ([]ArmSpec, error) {
	if len(arms) == 0 {
		return nil, errs.New(errs.CodeInvalidArgument, "at least one eval arm is required")
	}
	seen := make(map[string]bool, len(arms))
	out := make([]ArmSpec, 0, len(arms))
	for _, arm := range arms {
		if arm.ShadowDuplicate {
			return nil, errs.Wrap(errs.CodeInvalidArgument, ErrShadowTrafficForbidden.Error(), ErrShadowTrafficForbidden)
		}
		key := strings.TrimSpace(arm.ArmKey)
		if key == "" {
			return nil, errs.New(errs.CodeInvalidArgument, "arm_key is required")
		}
		if seen[key] {
			return nil, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("duplicate arm_key %q", key))
		}
		seen[key] = true
		arm.ArmKey = key
		arm.RouteGroupID = strings.TrimSpace(arm.RouteGroupID)
		arm.EvalApprovalID = strings.TrimSpace(arm.EvalApprovalID)
		if runKind == RunKindRuntimeVerification && arm.EvalApprovalID != "" {
			return nil, errs.Wrap(errs.CodeInvalidArgument, ErrRVRejectsEvalApproval.Error(), ErrRVRejectsEvalApproval)
		}
		arm.MaxConcurrency = EffectiveTrialConcurrency(arm.EvalApprovalID, arm.MaxConcurrency)
		out = append(out, arm)
	}
	return out, nil
}

// EffectiveTrialConcurrency returns the per-route trial concurrency limit.
// For #31 community subscription plugins (evalApprovalID != ""), D-144 caps default concurrency to 1
// to avoid upstream ToS/rate-limit fan-out.
func EffectiveTrialConcurrency(evalApprovalID string, requested int32) int32 {
	if strings.TrimSpace(evalApprovalID) != "" {
		if requested <= 0 || requested > domain.DefaultSubscriptionEvalConcurrency {
			return domain.DefaultSubscriptionEvalConcurrency
		}
		return requested
	}
	if requested <= 0 {
		return 1
	}
	return requested
}

// ValidateTrialAdmission validates concurrency and structural invariants before claiming a trial.
func ValidateTrialAdmission(runKind, evalApprovalID string, requestedConcurrency int32, activeOnRoute int64) (int32, error) {
	if runKind == RunKindRuntimeVerification && strings.TrimSpace(evalApprovalID) != "" {
		return 0, errs.Wrap(errs.CodeInvalidArgument, ErrRVRejectsEvalApproval.Error(), ErrRVRejectsEvalApproval)
	}
	limit := EffectiveTrialConcurrency(evalApprovalID, requestedConcurrency)
	if activeOnRoute >= int64(limit) {
		return limit, errs.Wrap(errs.CodeQuotaExceeded,
			fmt.Sprintf("route already has %d active eval trial(s); max concurrency is %d", activeOnRoute, limit),
			ErrConcurrencyLimitReached)
	}
	return limit, nil
}

// PlanTrialCapacity checks ONLY existing tenant execution targets and existing tenant quota.
// Per D-144 & PRD §18.2 #28-#30, AgentEval never provisions Fleet hosts or deletes disks.
func PlanTrialCapacity(
	ctx context.Context,
	targets TargetLookup,
	quotas QuotaChecker,
	tenantID, projectID, targetID string,
	requestedTrials int,
) (TenantTarget, error) {
	if targets == nil {
		return TenantTarget{}, errs.New(errs.CodeUnavailable, "tenant target lookup is not configured")
	}
	if strings.TrimSpace(targetID) == "" {
		return TenantTarget{}, errs.New(errs.CodeInvalidArgument, "target_id is required; AgentEval must run on an existing tenant target")
	}
	tgt, err := targets.LookupTenantTarget(ctx, tenantID, projectID, targetID)
	if err != nil {
		return TenantTarget{}, errs.Wrap(errs.CodeInvalidState, ErrTargetUnavailable.Error(), err)
	}
	if !tgt.Ready {
		return TenantTarget{}, errs.Wrap(errs.CodeInvalidState, ErrTargetUnavailable.Error(), ErrTargetUnavailable)
	}
	if quotas != nil {
		if err := quotas.CheckTenantQuota(ctx, tenantID, projectID, requestedTrials); err != nil {
			return TenantTarget{}, err
		}
	}
	return tgt, nil
}
