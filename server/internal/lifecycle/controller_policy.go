package lifecycle

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var (
	errManagedPolicyReceiptUnavailable = errors.New("managed policy receipt is unavailable or stale")
	errManagedProjectionUpgrade        = errors.New("upgrade the instance Runtime to support the required managed policy projection")
	errManagedPolicyNotRunnable        = errors.New("the effective T3 policy must allow the local browser listener before the instance can start")
)

func projectionProtocol(inst sqlc.AgentInstance, st runtimeagent.StatusResponse) (bool, error) {
	if st.ManagedProjectionVersion == domain.ManagedProjectionVersion {
		if !st.ManagedPolicy || strings.TrimSpace(st.OgInitBootEpoch) == "" {
			return false, errManagedPolicyReceiptUnavailable
		}
		return true, nil
	}
	if st.ManagedProjectionVersion != 0 || inst.PolicyGeneration != 0 || inst.PolicyRemotePending ||
		inst.PolicyReceiptSeq != 0 || len(inst.PolicyReceipt) != 0 || st.PolicyReceipt != nil {
		return false, errManagedProjectionUpgrade
	}
	return false, nil
}

func matchesDesiredRevision(inst sqlc.AgentInstance, revision int64) bool {
	return inst.CapabilityDesiredRevision == 0 || inst.CapabilityDesiredRevision == revision
}

func parsePlatformRunnablePolicy(raw []byte) (domain.PlatformT3Policy, error) {
	platform, err := domain.ParsePlatformT3Policy(raw)
	if err != nil {
		return domain.PlatformT3Policy{}, fmt.Errorf("parse platform T3 policy: %w", err)
	}
	return platform, nil
}

func checkTenantRunnablePolicy(platform domain.PlatformT3Policy, tenantRaw []byte) error {
	tenant, err := domain.ParseTenantT3Policy(tenantRaw)
	if err != nil {
		return fmt.Errorf("parse tenant T3 policy: %w", err)
	}
	if !domain.ResolveEffectiveT3Policy(platform, tenant).Runnable {
		return errManagedPolicyNotRunnable
	}
	return nil
}

func checkRunnablePolicy(ctx context.Context, q *sqlc.Queries, tenantID string) error {
	platformRaw, err := q.GetPlatformT3Policy(ctx)
	if err != nil {
		return fmt.Errorf("read platform T3 policy: %w", err)
	}
	platform, err := parsePlatformRunnablePolicy(platformRaw)
	if err != nil {
		return err
	}
	tenantRaw, err := q.GetTenantT3Policy(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("read tenant T3 policy: %w", err)
	}
	return checkTenantRunnablePolicy(platform, tenantRaw)
}

func policyReceiptMatchesInstance(inst sqlc.AgentInstance, generation int64) bool {
	if generation != inst.PolicyGeneration || inst.PolicyRemotePending || !matchesDesiredRevision(inst, inst.CapabilitySyncRevision) {
		return false
	}
	if generation == 0 {
		return len(inst.PolicyReceipt) == 0
	}
	var receipt domain.PolicyReceipt
	return json.Unmarshal(inst.PolicyReceipt, &receipt) == nil &&
		inst.PolicyReceiptSeq == inst.T3MigrationConfigSeq && receiptMatchesHandshake(inst, &receipt, inst.PolicyReceiptSeq)
}

func lockConfigurationOperation(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, op sqlc.Operation, phase string) error {
	cur, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: inst.TenantID, ID: op.ID})
	if err != nil {
		return err
	}
	if cur.InstanceID != inst.ID || cur.Phase != phase || cur.Attempts != op.Attempts ||
		cur.CancelRequestedAt.Valid || cur.Status == OpStatusSucceeded || cur.Status == OpStatusFailed {
		return errManagedPolicyReceiptUnavailable
	}
	return nil
}

func receiptMatchesHandshake(inst sqlc.AgentInstance, receipt *domain.PolicyReceipt, seq int64) bool {
	return inst.RuntimeRunOpID.Valid && inst.RuntimeRunOpID.String == inst.T3MigrationObservedRunOpID &&
		validPolicyReceiptEnvelope(receipt, inst.RuntimeRunOpID.String, seq, inst.PolicyGeneration, inst.T3MigrationBootEpoch) &&
		receipt.CapabilityRevision == inst.CapabilitySyncRevision
}

func validPolicyReceiptEnvelope(receipt *domain.PolicyReceipt, runOpID string, configSeq, policyGeneration int64, bootEpoch string) bool {
	return validPolicyReceipt(receipt) && receipt.RunOpID == runOpID && receipt.ConfigSeq == configSeq &&
		receipt.PolicyGeneration == policyGeneration && receipt.BootEpoch == bootEpoch
}

func validPolicyReceipt(receipt *domain.PolicyReceipt) bool {
	if receipt == nil || receipt.ProjectionVersion != domain.ManagedProjectionVersion ||
		receipt.RunOpID == "" || strings.TrimSpace(receipt.RunOpID) != receipt.RunOpID || strings.HasPrefix(receipt.RunOpID, oginit.BootRunPrefix) ||
		receipt.BootEpoch == "" || strings.TrimSpace(receipt.BootEpoch) != receipt.BootEpoch ||
		receipt.ConfigSeq <= 0 || receipt.PolicyGeneration <= 0 || receipt.CapabilityRevision < 0 ||
		!receipt.Loaded || receipt.Retryable || len(receipt.Failures) != 0 || len(receipt.NormalizedDigest) != 64 ||
		slices.ContainsFunc(receipt.MCPLimitations, func(item domain.MCPLimitation) bool { return !item.Valid() }) {
		return false
	}
	_, err := hex.DecodeString(receipt.NormalizedDigest)
	return err == nil && strings.ToLower(receipt.NormalizedDigest) == receipt.NormalizedDigest
}

func (c *Controller) confirmPolicyReceiptTx(ctx context.Context, q *sqlc.Queries, inst *sqlc.AgentInstance, receipt *domain.PolicyReceipt, clearPending bool) error {
	if !receiptMatchesHandshake(*inst, receipt, inst.T3MigrationConfigSeq) || !matchesDesiredRevision(*inst, receipt.CapabilityRevision) ||
		(inst.PolicyRemotePending && !clearPending) ||
		(inst.CapabilityRevocationPending && (!clearPending || receipt.ConfigSeq <= inst.PolicyReceiptSeq)) {
		return errManagedPolicyReceiptUnavailable
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return fmt.Errorf("encode managed policy receipt: %w", err)
	}
	rows, err := q.ConfirmInstancePolicyReceipt(ctx, sqlc.ConfirmInstancePolicyReceiptParams{
		TenantID: inst.TenantID, ID: inst.ID, Receipt: raw, ConfigSeq: inst.T3MigrationConfigSeq,
		PolicyGeneration: inst.PolicyGeneration, BootEpoch: inst.T3MigrationBootEpoch,
		RunOpID: inst.T3MigrationObservedRunOpID, ClearPending: clearPending,
	})
	if err != nil {
		return fmt.Errorf("confirm managed policy receipt: %w", err)
	}
	if rows != 1 {
		return errManagedPolicyReceiptUnavailable
	}
	if c.o.Audit != nil && inst.PolicyReceiptSeq != receipt.ConfigSeq {
		if err := c.o.Audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
			Action: "confirmInstancePolicyReceipt", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"policy_generation": inst.PolicyGeneration, "config_seq": receipt.ConfigSeq, "capability_revision": receipt.CapabilityRevision},
		}); err != nil {
			return err
		}
	}
	inst.PolicyReceipt = raw
	inst.PolicyReceiptSeq = receipt.ConfigSeq
	inst.PolicyRemotePending = false
	inst.CapabilityRevocationPending = false
	return nil
}

func samePolicyFence(cur, snap sqlc.AgentInstance) bool {
	return cur.PolicyGeneration == snap.PolicyGeneration && cur.PolicyRemotePending == snap.PolicyRemotePending &&
		cur.CapabilityRevocationPending == snap.CapabilityRevocationPending
}

func samePolicySnapshot(cur, snap sqlc.AgentInstance) bool {
	return cur.State == string(domain.StateRunning) && cur.DesiredState == "running" && sameCapabilityRunRound(cur, snap) &&
		samePolicyFence(cur, snap) &&
		cur.T3MigrationConfigSeq == snap.T3MigrationConfigSeq && cur.T3MigrationBootEpoch == snap.T3MigrationBootEpoch &&
		cur.T3MigrationObservedRunOpID == snap.T3MigrationObservedRunOpID && cur.CapabilitySyncRevision == snap.CapabilitySyncRevision
}

func lockPolicySync(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.AgentInstance, error) {
	cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
	if err != nil {
		return cur, err
	}
	if !samePolicySnapshot(cur, inst) || !matchesDesiredRevision(cur, inst.CapabilitySyncRevision) ||
		cur.PolicyRemotePending || cur.PolicyRestartRequiredAt.Valid || cur.CapabilityRestartRequiredAt.Valid {
		return cur, errManagedPolicyReceiptUnavailable
	}
	return cur, nil
}

func (c *Controller) allocateModelSequence(ctx context.Context, inst sqlc.AgentInstance) (sqlc.AgentInstance, error) {
	var allocated sqlc.AgentInstance
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := lockPolicySync(ctx, q, inst)
		if err != nil {
			return err
		}
		var previous domain.PolicyReceipt
		if json.Unmarshal(cur.PolicyReceipt, &previous) != nil || !receiptMatchesHandshake(cur, &previous, cur.PolicyReceiptSeq) || cur.PolicyReceiptSeq > cur.T3MigrationConfigSeq {
			return errManagedPolicyReceiptUnavailable
		}
		updated, err := q.AllocateInstanceT3MigrationConfigSeq(ctx, sqlc.AllocateInstanceT3MigrationConfigSeqParams{
			TenantID: cur.TenantID, ID: cur.ID, UnverifiedRuntimeID: cur.T3MigrationUnverifiedRuntimeID,
		})
		if err != nil {
			return err
		}
		rows, err := q.BindInstanceT3MigrationConfigHandshake(ctx, sqlc.BindInstanceT3MigrationConfigHandshakeParams{
			TenantID: cur.TenantID, ID: cur.ID, ExpectedConfigSeq: updated.T3MigrationConfigSeq,
			BootEpoch: cur.T3MigrationBootEpoch, CurrentBootID: cur.T3MigrationMaxSeenBootID, ObservedRunOpID: cur.T3MigrationObservedRunOpID,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return errManagedPolicyReceiptUnavailable
		}
		allocated = cur
		allocated.T3MigrationConfigSeq = updated.T3MigrationConfigSeq
		return nil
	})
	return allocated, err
}

func (c *Controller) confirmPolicyReceipt(ctx context.Context, inst sqlc.AgentInstance, res runtimeagent.SyncResult) error {
	if !receiptMatchesHandshake(inst, res.PolicyReceipt, inst.T3MigrationConfigSeq) ||
		(res.EffectiveRunOpID != "" && res.EffectiveRunOpID != inst.T3MigrationObservedRunOpID) ||
		(res.AppliedPolicyRunOpID != "" && res.AppliedPolicyRunOpID != inst.T3MigrationObservedRunOpID) ||
		(res.OgInitBootEpoch != "" && res.OgInitBootEpoch != inst.T3MigrationBootEpoch) ||
		(res.ObservedConfigSeq != 0 && res.ObservedConfigSeq != inst.T3MigrationConfigSeq) {
		return errManagedPolicyReceiptUnavailable
	}
	return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := lockPolicySync(ctx, q, inst)
		if err != nil {
			return err
		}
		if err := c.confirmPolicyReceiptTx(ctx, q, &cur, res.PolicyReceipt, false); err != nil {
			return err
		}
		_, err = confirmAppliedPolicyStateTx(ctx, q, cur, cur.T3MigrationObservedRunOpID, res.AppliedPolicyRunOpID, res.ManagedPolicyDigest)
		return err
	})
}

func (c *Controller) requestPolicyRestart(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) error {
	if opts.DrainRunID == "" || opts.DrainRunID != effectiveDrainRunID(inst, opts) {
		opts.Undrain = false
	}
	restarted, _, err := c.applyCapabilitySyncResult(ctx, inst, 0, nil, nil, opts, true)
	if err != nil {
		return err
	}
	if !restarted {
		return errManagedPolicyReceiptUnavailable
	}
	return nil
}

func (c *Controller) SetReadyPolicyReconciler(reconcile ReadyPolicyReconciler) {
	c.readyPolicy = reconcile
}

func policyStatusMatches(inst sqlc.AgentInstance, st runtimeagent.StatusResponse) bool {
	return st.ManagedProjectionVersion == domain.ManagedProjectionVersion && st.ManagedPolicy && st.Ready && st.RuntimeRunning && st.ConfigApplied && st.DrainRunID == runtimeRunOpID(inst) &&
		st.AppliedPolicyRunOpID == st.DrainRunID &&
		st.OgInitBootEpoch == inst.T3MigrationBootEpoch && st.ObservedConfigSeq == inst.T3MigrationConfigSeq &&
		receiptMatchesHandshake(inst, st.PolicyReceipt, inst.T3MigrationConfigSeq)
}

func canAdoptPolicy(inst sqlc.AgentInstance, st runtimeagent.StatusResponse) bool {
	if inst.PolicyRestartRequiredAt.Valid || inst.ModelRestartRequiredAt.Valid || inst.CapabilityRestartRequiredAt.Valid {
		return false
	}
	return confirmedPolicyStatus(inst, st)
}

func confirmedPolicyStatus(inst sqlc.AgentInstance, st runtimeagent.StatusResponse) bool {
	if !policyReceiptMatchesInstance(inst, inst.PolicyGeneration) {
		return false
	}
	if inst.PolicyGeneration == 0 {
		return st.ManagedProjectionVersion == 0 && st.PolicyReceipt == nil
	}
	var previous domain.PolicyReceipt
	return policyStatusMatches(inst, st) && json.Unmarshal(inst.PolicyReceipt, &previous) == nil &&
		previous.NormalizedDigest == st.PolicyReceipt.NormalizedDigest && slices.Equal(previous.MCPLimitations, st.PolicyReceipt.MCPLimitations)
}

func validConfigurationResult(inst sqlc.AgentInstance, st runtimeagent.StatusResponse, cfg runtimeagent.ConfigRequest, res runtimeagent.SyncResult, revision int64) bool {
	if cfg.PolicyGeneration != inst.PolicyGeneration {
		return false
	}
	if cfg.PolicyGeneration == 0 {
		return res.PolicyReceipt == nil && st.ManagedProjectionVersion == 0 && !inst.PolicyRemotePending
	}
	if res.RestartRequired || res.SecurityRestartRequired || (res.Warm && !cfg.AllowWarm) {
		return false
	}
	if !st.ManagedPolicy || st.ManagedProjectionVersion != domain.ManagedProjectionVersion {
		return false
	}
	expectedRun := cfg.RunOpID
	if cfg.InPlaceIdentityRepair && res.Warm {
		expectedRun = runtimeRunOpID(inst)
	}
	return res.EffectiveRunOpID == expectedRun && res.AppliedPolicyRunOpID == expectedRun && res.ObservedConfigSeq == cfg.ConfigSeq &&
		res.OgInitBootEpoch == st.OgInitBootEpoch && revision >= inst.CapabilitySyncRevision &&
		validPolicyReceiptEnvelope(res.PolicyReceipt, expectedRun, cfg.ConfigSeq, cfg.PolicyGeneration, st.OgInitBootEpoch) &&
		res.PolicyReceipt.CapabilityRevision == revision
}

func (c *Controller) retryPolicyConfiguration(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	c.clearConfig(op.ID)
	if timeNow().Sub(op.PhaseStartedAt.Time) > c.o.ReadyTimeout {
		return c.fail(ctx, op, inst, ReasonRuntimeNotReady, "the runtime did not confirm the current managed policy in time")
	}
	return waitFor(c.startupPollInterval(op)), nil
}
