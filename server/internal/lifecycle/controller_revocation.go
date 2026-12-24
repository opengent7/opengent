package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func LegacyMCPRevocationPending(inst sqlc.AgentInstance) bool {
	return inst.CapabilityRevocationPending && inst.CapabilityDesiredRevision == 0 && inst.PolicyReceiptSeq == 0
}

func (c *Controller) stopLegacyMCPRun(ctx context.Context, inst sqlc.AgentInstance) error {
	if c.queue == nil {
		return errManagedProjectionUpgrade
	}
	return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return err
		}
		if cur.State != string(domain.StateRunning) || !sameCapabilityRunRound(cur, inst) || !samePolicyFence(cur, inst) ||
			cur.CapabilityDesiredRevision != 0 || cur.PolicyReceiptSeq != 0 || cur.TargetID != inst.TargetID || cur.NodeID != inst.NodeID {
			return runtimeagent.ErrStaleCapabilities
		}
		if !cur.CapabilityRevocationPending {
			if cur.PolicyGeneration != 0 || cur.CapabilityDesiredGrants != nil || cur.CapabilitySyncRevision != inst.CapabilitySyncRevision {
				return runtimeagent.ErrStaleCapabilities
			}
			n, err := q.RevokeCapabilityGrants(ctx, sqlc.RevokeCapabilityGrantsParams{
				TenantID: cur.TenantID, InstanceID: cur.ID, LegacyKeys: []string{}, Keys: []string{},
			})
			if err != nil {
				return err
			}
			if n != 1 {
				return errManagedPolicyReceiptUnavailable
			}
		}
		if err := q.MarkInstanceSessionRevokePending(ctx, sqlc.MarkInstanceSessionRevokePendingParams{
			TenantID: cur.TenantID, ID: cur.ID,
		}); err != nil {
			return err
		}
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
			TenantID: cur.TenantID, ID: cur.ID, DesiredState: string(domain.StateStopped),
		}); err != nil {
			return err
		}
		op, _, err := BeginStop(ctx, q, tx, c.queue, cur, Actor{System: true}, "")
		if err != nil {
			return err
		}
		if c.o.Audit == nil {
			return nil
		}
		return c.o.Audit.Record(ctx, q, audit.Entry{
			TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
			Action: "stopInstance", ResourceType: "instance", ResourceID: cur.ID,
			Params: map[string]any{"operation_id": op.ID, "reason": "mcp_projection_upgrade_required"},
		})
	})
}

func (c *Controller) reconcileManagedCapabilities(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions, st runtimeagent.StatusResponse) error {
	caps, buildErr := c.caps(ctx, inst, opts)
	var cur sqlc.AgentInstance
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		cur, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		return err
	})
	if err != nil {
		return errors.Join(buildErr, err)
	}
	if cur.State != string(domain.StateRunning) || !sameCapabilityRunRound(cur, inst) || cur.NodeID != inst.NodeID || cur.TargetID != inst.TargetID {
		return errManagedPolicyReceiptUnavailable
	}
	if cur.CapabilityRevocationPending {
		return errors.Join(buildErr, c.revokeAndRestart(ctx, cur, opts, st))
	}
	if !samePolicySnapshot(cur, inst) {
		return errManagedPolicyReceiptUnavailable
	}
	if cur.PolicyRemotePending || cur.PolicyRestartRequiredAt.Valid || cur.CapabilityRestartRequiredAt.Valid {
		return errors.Join(buildErr, c.requestPolicyRestart(ctx, cur, opts))
	}
	if buildErr != nil {
		return buildErr
	}
	if caps == nil {
		return errors.New("no capability payload")
	}
	if !matchesDesiredRevision(cur, caps.Revision) {
		return runtimeagent.ErrStaleCapabilities
	}
	return c.syncManagedCapabilities(ctx, cur, opts, st, caps)
}

func capabilityRevocationFor(inst sqlc.AgentInstance, st runtimeagent.StatusResponse) (domain.CapabilityRevocation, error) {
	var previous domain.PolicyReceipt
	if !inst.CapabilityRevocationPending || !inst.PolicyRemotePending ||
		st.ManagedProjectionVersion != domain.ManagedProjectionVersion || !st.ManagedPolicy ||
		!inst.RuntimeRunOpID.Valid || inst.RuntimeRunOpID.String != st.DrainRunID || inst.T3MigrationObservedRunOpID != st.DrainRunID ||
		st.OgInitBootEpoch != inst.T3MigrationBootEpoch || st.AppliedPolicyRunOpID != st.DrainRunID ||
		(st.ObservedRunOpID != "" && st.ObservedRunOpID != st.DrainRunID) ||
		st.ObservedConfigSeq < inst.PolicyReceiptSeq || st.ObservedConfigSeq > inst.T3MigrationConfigSeq ||
		json.Unmarshal(inst.PolicyReceipt, &previous) != nil ||
		!validPolicyReceipt(&previous) || previous.RunOpID != st.DrainRunID || previous.BootEpoch != st.OgInitBootEpoch ||
		previous.ConfigSeq != inst.PolicyReceiptSeq ||
		previous.PolicyGeneration > inst.PolicyGeneration || previous.CapabilityRevision != inst.CapabilitySyncRevision {
		return domain.CapabilityRevocation{}, errManagedPolicyReceiptUnavailable
	}
	if r := st.PolicyReceipt; r != nil && (r.ProjectionVersion != domain.ManagedProjectionVersion ||
		r.RunOpID != st.DrainRunID || r.BootEpoch != st.OgInitBootEpoch ||
		r.PolicyGeneration != previous.PolicyGeneration || r.CapabilityRevision != previous.CapabilityRevision ||
		r.ConfigSeq < st.ObservedConfigSeq || r.ConfigSeq > inst.T3MigrationConfigSeq || (r.Loaded && r.ConfigSeq != st.ObservedConfigSeq)) {
		return domain.CapabilityRevocation{}, errManagedPolicyReceiptUnavailable
	}
	return domain.CapabilityRevocation{
		RunOpID: st.DrainRunID, BootEpoch: st.OgInitBootEpoch, ConfigSeq: st.ObservedConfigSeq,
		PolicyGeneration: previous.PolicyGeneration, CapabilityRevision: previous.CapabilityRevision,
	}, nil
}

func (c *Controller) revokeAndRestart(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions, st runtimeagent.StatusResponse) error {
	req, revokeErr := capabilityRevocationFor(inst, st)
	if revokeErr == nil {
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		revokeErr = c.agent(inst).RevokeCapabilities(rctx, req)
		cancel()
	} else {
		opts.Undrain = false
	}
	if revokeErr != nil {
		revokeErr = fmt.Errorf("revoke managed capabilities: %w", revokeErr)
	}
	return errors.Join(revokeErr, c.requestPolicyRestart(ctx, inst, opts))
}
