package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (c *Controller) SetCapabilitySource(s CapabilitySource) { c.caps = s }

func (c *Controller) SetModelSource(s ModelSource) { c.models = s }

func (c *Controller) SetNotifier(n *notify.Notifier) { c.notifier = n }

func (c *Controller) syncCapabilities(ctx context.Context, tenantID, instanceID string) error {
	if c.caps == nil {
		return nil
	}
	if instanceID == "" {
		return c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, Platform: tenantID == ""}, func(q *sqlc.Queries, tx pgx.Tx) error {
			rows, err := q.ListCapabilitySyncInstances(ctx, pgtype.Text{String: tenantID, Valid: tenantID != ""})
			if err != nil {
				return fmt.Errorf("list instances to reconcile: %w", err)
			}
			if len(rows) > 0 {
				items := make([]CapabilitySyncArgs, len(rows))
				for i, inst := range rows {
					items[i] = CapabilitySyncArgs{TenantID: inst.TenantID, InstanceID: inst.ID}
				}
				if err := c.queue.EnqueueCapabilitySyncManyTx(ctx, tx, items); err != nil {
					return err
				}
			}
			if c.queue != nil {
				holders, err := q.ListPendingCapabilityDrainHoldersScope(ctx, sqlc.ListPendingCapabilityDrainHoldersScopeParams{
					TenantID:    pgtype.Text{String: tenantID, Valid: tenantID != ""},
					StaleBefore: pgtype.Timestamptz{Time: timeNow().Add(-staleCapabilityDrainHolderAge), Valid: true},
				})
				if err != nil {
					return fmt.Errorf("list pending drain holders to reconcile: %w", err)
				}
				if len(holders) > 0 {
					releases := make([]CapabilityDrainReleaseArgs, len(holders))
					for i, h := range holders {
						releases[i] = CapabilityDrainReleaseArgs{
							TenantID:    h.TenantID,
							InstanceID:  h.InstanceID,
							RunOpID:     h.RunOpID,
							Holder:      h.Holder,
							RestartOpID: h.RestartOpID,
						}
					}
					if err := c.queue.EnqueueCapabilityDrainReleaseManyTx(ctx, tx, releases); err != nil {
						return err
					}
				}
			}
			return nil
		})
	}
	var failures []error
	if relErr := c.reconcilePendingCapabilityDrainHolders(ctx, tenantID, instanceID); relErr != nil {
		failures = append(failures, fmt.Errorf("reconcile drain holders for %s: %w", instanceID, relErr))
	}
	var rows []sqlc.AgentInstance
	var policyErr error
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListRunningInstancesForSync(ctx, sqlc.ListRunningInstancesForSyncParams{
			TenantID: tenantID, ID: pgtype.Text{String: instanceID, Valid: instanceID != ""},
		})
		if err == nil && len(rows) > 0 && rows[0].PolicyGeneration > 0 {
			policyErr = checkRunnablePolicy(ctx, q, tenantID)
		}
		return err
	})
	if err != nil {
		return errors.Join(append(failures, fmt.Errorf("list instances to sync: %w", err))...)
	}
	for _, inst := range rows {
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		if !inst.NodeID.Valid && c.providerFor(ctx, inst).Capabilities().Nodes {
			continue
		}
		if LegacyMCPRevocationPending(inst) {
			if err := c.stopLegacyMCPRun(ctx, inst); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		opts, st, ready, err := c.configOptionsWithStatus(ctx, inst)
		if err != nil {
			if inst.CapabilityRevocationPending {
				err = errors.Join(err, c.requestPolicyRestart(ctx, inst, ConfigOptions{}))
			}
			failures = append(failures, fmt.Errorf("runtime status for %s: %w", inst.ID, err))
			continue
		}
		if inst.CapabilityRevocationPending {
			if policyErr != nil {
				opts.Undrain = false
			}
			if err := errors.Join(policyErr, c.revokeAndRestart(ctx, inst, opts, st)); err != nil {
				failures = append(failures, fmt.Errorf("reconcile revoked capabilities for %s: %w", inst.ID, err))
			}
			continue
		}
		if policyErr != nil {
			failures = append(failures, policyErr)
			continue
		}
		if !ready {
			if inst.PolicyGeneration > 0 {
				failures = append(failures, errManagedPolicyReceiptUnavailable)
			}
			continue
		}
		enableProjection, err := projectionProtocol(inst, st)
		if err != nil {
			failures = append(failures, fmt.Errorf("runtime projection for %s: %w", inst.ID, err))
			continue
		}
		if enableProjection && inst.PolicyGeneration == 0 {
			if err := c.requestPolicyRestart(ctx, inst, opts); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if inst.PolicyGeneration > 0 {
			if err := c.reconcileManagedCapabilities(ctx, inst, opts, st); err != nil {
				failures = append(failures, fmt.Errorf("sync managed capabilities for %s: %w", inst.ID, err))
			}
			continue
		}
		caps, err := c.caps(ctx, inst, opts)
		if err != nil {
			failures = append(failures, fmt.Errorf("build capabilities for %s: %w", inst.ID, err))
			continue
		}
		if caps == nil {
			failures = append(failures, fmt.Errorf("no capability payload for %s", inst.ID))
			continue
		}
		if inst.CapabilityDesiredGrants == nil && inst.CapabilitySyncRevision > 0 && len(caps.LegacyUnsupportedMCPs) > 0 {
			if err := c.stopLegacyMCPRun(ctx, inst); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, runtimeConfigureTimeout)
		res, err := c.agent(inst).PutCapabilities(cctx, *caps)
		cancel()
		if errors.Is(err, runtimeagent.ErrStaleCapabilities) {
			c.o.Logger.InfoContext(ctx, "skipped stale capability sync", "instance_id", inst.ID, "revision", caps.Revision)
			continue
		}
		if auditErr := c.auditRemovedCapabilities(ctx, inst, res.Removed); auditErr != nil {
			failures = append(failures, auditErr)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("push capabilities to %s: %w", inst.ID, err))
			continue
		}
		skippedGateway := sortedUniqueStrings(caps.SkippedGatewayMCPs)
		curDirectKeys := directSecretMCPEnvKeys(caps)
		restarted, applied, err := c.applyCapabilitySyncResult(ctx, inst, caps.Revision, skippedGateway, curDirectKeys, opts, res.RestartRequired)
		if err != nil {
			failures = append(failures, fmt.Errorf("apply capability sync state for %s: %w", inst.ID, err))
			continue
		}
		c.o.Logger.InfoContext(ctx, "capabilities pushed", "instance_id", inst.ID, "revision", caps.Revision,
			"applied", applied, "restarted", restarted, "skipped_gateway_mcps", len(skippedGateway), "warnings", len(res.Warnings))
		if restarted {
			continue
		}
		opts.ModelSyncStatus = &st
		if err := c.pushModelsWithOptions(ctx, inst, opts); err != nil {
			failures = append(failures, fmt.Errorf("push models to %s: %w", inst.ID, err))
		}
	}
	return errors.Join(failures...)
}

func (c *Controller) syncManagedCapabilities(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions, st runtimeagent.StatusResponse, caps *runtimeagent.Capabilities) error {
	opts.ModelSyncStatus = &st
	if caps.Revision < inst.CapabilitySyncRevision {
		return runtimeagent.ErrStaleCapabilities
	}
	if !st.Ready || !st.RuntimeRunning || st.DrainRunID == "" || st.DrainRunID != effectiveDrainRunID(inst, opts) {
		return errManagedPolicyReceiptUnavailable
	}
	var previous domain.PolicyReceipt
	hasPrevious := json.Unmarshal(inst.PolicyReceipt, &previous) == nil && validPolicyReceipt(&previous)
	modelRetry := inst.PolicyReceiptSeq > 0 && inst.PolicyReceiptSeq < inst.T3MigrationConfigSeq
	if (!st.ConfigApplied && !modelRetry) || strings.HasPrefix(st.DrainRunID, oginit.BootRunPrefix) || caps.Revision != inst.CapabilitySyncRevision ||
		(hasPrevious && previous.PolicyGeneration != inst.PolicyGeneration) ||
		hasStaleDirectMCP(directMCPDeliveryTracked(inst), inst.DeliveredDirectMcpEnvKeys, directSecretMCPEnvKeys(caps), !opts.MCPGateway) {
		return c.requestPolicyRestart(ctx, inst, opts)
	}
	if !opts.ManagedPolicy || st.AppliedPolicyRunOpID != st.DrainRunID {
		return errManagedPolicyReceiptUnavailable
	}
	if st.OgInitBootEpoch != inst.T3MigrationBootEpoch {
		return c.requestPolicyRestart(ctx, inst, opts)
	}
	if !policyStatusMatches(inst, st) {
		if !hasPrevious || !modelRetry || !receiptMatchesHandshake(inst, &previous, inst.PolicyReceiptSeq) ||
			st.ObservedConfigSeq < inst.PolicyReceiptSeq || st.ObservedConfigSeq > inst.T3MigrationConfigSeq {
			return errManagedPolicyReceiptUnavailable
		}
		if st.PolicyReceipt != nil && st.PolicyReceipt.Loaded && (!receiptMatchesHandshake(inst, st.PolicyReceipt, st.ObservedConfigSeq) ||
			(st.ObservedConfigSeq == inst.PolicyReceiptSeq && previous.NormalizedDigest != st.PolicyReceipt.NormalizedDigest)) {
			return errManagedPolicyReceiptUnavailable
		}
		if c.models == nil || !opts.ModelGateway {
			return errManagedPolicyReceiptUnavailable
		}
		return c.pushModelsWithOptions(ctx, inst, opts)
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeConfigureTimeout)
	defer cancel()
	res, err := c.agent(inst).PutCapabilities(cctx, *caps)
	auditErr := c.auditRemovedCapabilities(ctx, inst, res.Removed)
	if res.RestartRequired || res.SecurityRestartRequired {
		return errors.Join(err, auditErr, c.requestPolicyRestart(ctx, inst, opts))
	}
	if err != nil || auditErr != nil {
		return errors.Join(err, auditErr)
	}
	if res.PolicyReceipt == nil || res.PolicyReceipt.NormalizedDigest != st.PolicyReceipt.NormalizedDigest ||
		!slices.Equal(res.PolicyReceipt.MCPLimitations, st.PolicyReceipt.MCPLimitations) {
		return errManagedPolicyReceiptUnavailable
	}
	if err := c.confirmPolicyReceipt(ctx, inst, res); err != nil {
		return err
	}
	return c.pushModelsWithOptions(ctx, inst, opts)
}

func (c *Controller) applyCapabilitySyncResult(
	ctx context.Context,
	inst sqlc.AgentInstance,
	revision int64,
	skippedGateway, curDirectKeys []string,
	opts ConfigOptions,
	runtimeRestartRequired bool,
) (restarted, applied bool, err error) {
	preTracked := directMCPDeliveryTracked(inst)
	preNeedRestart := runtimeRestartRequired || hasStaleDirectMCP(preTracked, inst.DeliveredDirectMcpEnvKeys, curDirectKeys, !opts.MCPGateway)
	if revision == 0 && !preNeedRestart && !inst.CapabilityRestartRequiredAt.Valid && len(skippedGateway) == 0 && len(inst.McpGatewayUnsupportedServers) == 0 {
		return false, true, nil
	}
	drainRunID := effectiveDrainRunID(inst, opts)
	stopFenced := c.providerStopGenerationFenced(ctx, inst)
	allowAutoRestart := c.queue != nil && !inst.Pinned && opts.Undrain && stopFenced &&
		drainRunID != "" &&
		domain.ModelPlatformRestartAllowed(timePtr(inst.CapabilityPlatformRestartedAt), timeNow())
	inUse := true
	drained := false
	holder := ""
	var drainReleaseErr error
	if preNeedRestart && allowAutoRestart {
		holder = "cap:" + drainRunID + ":" + ids.New(ids.Operation)
		inUse, drained, drainReleaseErr = c.conditionalDrainForCapabilityRestart(ctx, inst, drainRunID, holder)
	}
	var pendingOpID string
	var txApplied bool
	err = c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		pendingOpID = ""
		txApplied = false
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State != string(domain.StateRunning) {
			return nil
		}
		if !sameCapabilityRunRound(cur, inst) || cur.PolicyGeneration != inst.PolicyGeneration ||
			(inst.PolicyGeneration > 0 && !samePolicySnapshot(cur, inst)) {
			return nil
		}
		if revision > 0 {
			if !matchesDesiredRevision(cur, revision) {
				return runtimeagent.ErrStaleCapabilities
			}
			if revision <= cur.CapabilitySyncRevision {
				return nil
			}
			prevSkipped := cur.McpGatewayUnsupportedServers
			updated, err := q.AdvanceInstanceCapabilitySync(ctx, sqlc.AdvanceInstanceCapabilitySyncParams{
				TenantID:                     cur.TenantID,
				ID:                           cur.ID,
				McpGatewayUnsupportedServers: skippedGateway,
				Revision:                     revision,
			})
			if err != nil {
				return err
			}
			if updated == 0 {
				return nil
			}
			if len(skippedGateway) > 0 && !slices.Equal(skippedGateway, prevSkipped) {
				if err := c.emitMCPGatewayUnsupportedTx(ctx, q, cur, skippedGateway); err != nil {
					return err
				}
			}
		}
		txApplied = true

		tracked := directMCPDeliveryTracked(cur)
		needRestart := runtimeRestartRequired || hasStaleDirectMCP(tracked, cur.DeliveredDirectMcpEnvKeys, curDirectKeys, !opts.MCPGateway)
		if !needRestart {
			if !cur.CapabilityRestartRequiredAt.Valid {
				return nil
			}
			return q.ClearInstanceCapabilityRestartRequired(ctx, sqlc.ClearInstanceCapabilityRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID})
		}
		marked, err := q.MarkInstanceCapabilityRestartRequired(ctx, sqlc.MarkInstanceCapabilityRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID})
		if err != nil {
			return err
		}
		if c.queue != nil && allowAutoRestart && !inUse && !cur.Pinned && domain.ModelPlatformRestartAllowed(timePtr(cur.CapabilityPlatformRestartedAt), timeNow()) {
			canClaimHolder, checkErr := q.HasUnclaimedCapabilityDrainHolder(ctx, sqlc.HasUnclaimedCapabilityDrainHolderParams{
				TenantID: cur.TenantID,
				Holder:   holder,
			})
			if checkErr != nil {
				return checkErr
			}
			if !canClaimHolder {
				c.o.Logger.InfoContext(ctx, "defer capability auto-restart: drain holder was already claimed for release",
					"instance_id", cur.ID, "tenant_id", cur.TenantID)
			} else {
				op, _, opErr := BeginCapabilityAutoRestart(ctx, q, tx, c.queue, cur, Actor{System: true})
				if opErr == nil {
					claimed, err := q.ClaimCapabilityDrainHolderForRestart(ctx, sqlc.ClaimCapabilityDrainHolderForRestartParams{
						TenantID:    cur.TenantID,
						Holder:      holder,
						RestartOpID: op.ID,
					})
					if err != nil {
						return err
					}
					if claimed != 1 {
						return fmt.Errorf("claim capability drain holder %s for restart %s: lost ownership", holder, op.ID)
					}
					if err := q.RecordInstanceCapabilityPlatformRestart(ctx, sqlc.RecordInstanceCapabilityPlatformRestartParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
						return err
					}
					if c.o.Audit != nil {
						if err := c.o.Audit.Record(ctx, q, audit.Entry{
							TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
							Action: "restartInstanceForCapabilityChange", ResourceType: "instance", ResourceID: cur.ID,
							Params: map[string]any{"operation_id": op.ID, "reason": "capability_restart_required"},
						}); err != nil {
							return err
						}
					}
					c.o.Logger.InfoContext(ctx, "auto-restarting idle instance to apply capability credential changes",
						"instance_id", cur.ID, "tenant_id", cur.TenantID, "operation_id", op.ID)
					pendingOpID = op.ID
					return nil
				}
				if !errors.Is(opErr, domain.ErrOperationInProgress) && !errors.Is(opErr, domain.ErrInvalidState) {
					return opErr
				}
			}
		}
		if marked == 0 {
			return nil
		}
		if err := EmitInstanceWarning(ctx, q, cur, map[string]any{
			"code":    WarningCapabilityRestartRequired,
			"message": CapabilityRestartRequiredMessage,
		}); err != nil {
			return err
		}
		return c.notifyInstanceOwner(ctx, q, cur, "capability_restart_required", "instance.capability_restart_required",
			map[string]any{"Instance": cur.Name}, map[string]any{"instance_id": cur.ID})
	})
	if err == nil {
		applied = txApplied
		restarted = pendingOpID != ""
	}
	if drained && !restarted {
		if pendingOpID == "" {
			if rerr := c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, drainRunID, holder, ""); err == nil && rerr != nil {
				err = rerr
			}
		} else {
			persisted, known := c.checkRestartOperationPersisted(context.WithoutCancel(ctx), inst.TenantID, inst.ID, pendingOpID)
			if persisted {
				applied = true
				restarted = true
				err = nil
			} else if known || isConfirmedPostgresRollback(err) {
				_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, drainRunID, holder, "")
			} else {
				c.o.Logger.WarnContext(ctx, "capability auto-restart commit outcome unknown; scheduling durable holder reconciliation",
					"instance_id", inst.ID, "operation_id", pendingOpID, "error", err)
				_ = c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, drainRunID, holder, pendingOpID)
			}
		}
	}
	if err == nil && drainReleaseErr != nil {
		err = drainReleaseErr
	}
	return restarted, applied, err
}

const staleCapabilityDrainHolderAge = drainCallTimeout + 2*time.Minute

func (c *Controller) conditionalDrainForCapabilityRestart(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder string) (inUse, drained bool, releaseErr error) {
	if a, aerr := c.Activity(ctx, inst); ActivityInUse(a, aerr) {
		return true, false, nil
	}
	if runOpID == "" {
		return true, false, nil
	}
	if err := c.persistCapabilityDrainHolder(ctx, inst, runOpID, holder); err != nil {
		c.o.Logger.WarnContext(ctx, "defer capability auto-restart: persist drain holder failed", "instance_id", inst.ID, "error", err)
		return true, false, nil
	}
	dctx, cancel := context.WithTimeout(ctx, drainCallTimeout)
	res, derr := c.agent(inst).DrainFor(dctx, holder, runOpID)
	cancel()
	if errors.Is(derr, runtimeagent.ErrStaleRunOp) {
		c.o.Logger.InfoContext(ctx, "defer capability auto-restart: runtime run_op_id changed before drain",
			"instance_id", inst.ID, "run_op_id", runOpID)
		if delErr := c.deleteCapabilityDrainHolder(context.WithoutCancel(ctx), inst.TenantID, holder); delErr != nil {
			return true, false, c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
		}
		return true, false, nil
	}
	if derr != nil || !res.RuntimeRunning || !res.Settled {
		c.o.Logger.WarnContext(ctx, "defer capability auto-restart: conditional drain did not settle",
			"instance_id", inst.ID, "error", derr, "runtime_running", res.RuntimeRunning, "settled", res.Settled, "running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
		return true, false, c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
	}
	if a, aerr := c.Activity(ctx, inst); ActivityInUse(a, aerr) {
		c.o.Logger.InfoContext(ctx, "defer capability auto-restart: runtime became active before drain gate closed",
			"instance_id", inst.ID, "activity_error", aerr, "active_runs", a.ActiveRuns, "pending_approval", a.PendingApprovalSince != nil)
		return true, false, c.releaseOrScheduleDrainHolder(context.WithoutCancel(ctx), inst, runOpID, holder, "")
	}
	return false, true, nil
}

func (c *Controller) persistCapabilityDrainHolder(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder string) error {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.scope(pctx, inst.TenantID, func(q *sqlc.Queries) error {
		return q.InsertCapabilityDrainHolder(pctx, sqlc.InsertCapabilityDrainHolderParams{
			Holder:     holder,
			TenantID:   inst.TenantID,
			InstanceID: inst.ID,
			RunOpID:    runOpID,
		})
	})
}

func (c *Controller) markCapabilityDrainHolderReleasing(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder, restartOpID, releaseToken string) (bool, error) {
	mctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var n int64
	err := c.scope(mctx, inst.TenantID, func(q *sqlc.Queries) error {
		var qerr error
		n, qerr = q.MarkCapabilityDrainHolderReleasing(mctx, sqlc.MarkCapabilityDrainHolderReleasingParams{
			Holder:       holder,
			TenantID:     inst.TenantID,
			InstanceID:   inst.ID,
			RunOpID:      runOpID,
			RestartOpID:  restartOpID,
			ReleaseToken: releaseToken,
		})
		return qerr
	})
	return n > 0, err
}

func (c *Controller) deleteCapabilityDrainHolder(ctx context.Context, tenantID, holder string) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.scope(dctx, tenantID, func(q *sqlc.Queries) error {
		return q.DeleteCapabilityDrainHolder(dctx, sqlc.DeleteCapabilityDrainHolderParams{
			TenantID: tenantID,
			Holder:   holder,
		})
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "delete capability drain holder record", "tenant_id", tenantID, "error", err)
		return err
	}
	return nil
}

func (c *Controller) deleteCapabilityDrainHolderIfToken(ctx context.Context, tenantID, holder, releaseToken string) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.scope(dctx, tenantID, func(q *sqlc.Queries) error {
		return q.DeleteCapabilityDrainHolderIfToken(dctx, sqlc.DeleteCapabilityDrainHolderIfTokenParams{
			TenantID:     tenantID,
			Holder:       holder,
			ReleaseToken: releaseToken,
		})
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "delete capability drain holder record by release token", "tenant_id", tenantID, "error", err)
		return err
	}
	return nil
}

func (c *Controller) checkRestartOperationPersisted(ctx context.Context, tenantID, instanceID, opID string) (persisted, known bool) {
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := c.scope(qctx, tenantID, func(q *sqlc.Queries) error {
		if _, err := q.LockInstance(qctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID}); err != nil {
			return err
		}
		_, err := q.GetOperation(qctx, sqlc.GetOperationParams{TenantID: tenantID, ID: opID})
		return err
	})
	if err == nil {
		return true, true
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, true
	}
	return false, false
}

func isConfirmedPostgresRollback(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	code := pgErr.Code
	return strings.HasPrefix(code, "22") ||
		strings.HasPrefix(code, "23") ||
		code == "40001" ||
		code == "40002" ||
		code == "40P01" ||
		code == "P0001"
}

func (c *Controller) releaseOrScheduleDrainHolder(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder, restartOpID string) error {
	if holder == "" {
		return nil
	}
	releaseToken := ids.New(ids.Operation)
	marked, markErr := c.markCapabilityDrainHolderReleasing(ctx, inst, runOpID, holder, restartOpID, releaseToken)
	if markErr != nil {
		c.o.Logger.WarnContext(ctx, "mark capability drain holder releasing", "instance_id", inst.ID, "error", markErr)
	}
	if restartOpID == "" {
		if err := c.undrainRuntime(ctx, inst, runOpID, holder); err == nil {
			if marked {
				_ = c.deleteCapabilityDrainHolderIfToken(ctx, inst.TenantID, holder, releaseToken)
			}
			return nil
		}
	}
	if c.queue == nil {
		return errors.New("capability drain release queue unavailable")
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := c.queue.EnqueueCapabilityDrainRelease(qctx, CapabilityDrainReleaseArgs{
		TenantID:    inst.TenantID,
		InstanceID:  inst.ID,
		RunOpID:     runOpID,
		Holder:      holder,
		RestartOpID: restartOpID,
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "schedule capability drain holder release",
			"instance_id", inst.ID, "operation_id", restartOpID, "error", err)
		return err
	}
	return nil
}

func (c *Controller) scheduleCapabilityDrainHoldersForDrain(ctx context.Context) time.Duration {
	nextWait := drainV2HolderSweepInterval
	if nextWait <= 0 {
		nextWait = 2 * time.Second
	}
	if c == nil || c.o.Store == nil || c.queue == nil {
		return nextWait
	}
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var holders []sqlc.ListAllCapabilityDrainHoldersScopeRow
	if err := c.o.Store.WithScope(lctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		holders, err = q.ListAllCapabilityDrainHoldersScope(lctx)
		return err
	}); err != nil {
		c.o.Logger.WarnContext(ctx, "scan capability drain holders during rollback drain", "error", err)
		return nextWait
	}
	now := timeNow()
	dueHolders := make([]CapabilityDrainReleaseArgs, 0, len(holders))
	for _, h := range holders {
		due := h.ReleaseRequestedAt.Valid || (h.RestartOpID != "" && !h.RestartOpActive)
		if !due && h.RestartOpID == "" {
			expiry := h.CreatedAt.Time.Add(staleCapabilityDrainHolderAge)
			if !expiry.After(now) {
				due = true
			} else if rem := expiry.Sub(now); rem < nextWait {
				nextWait = rem
			}
		}
		if !due {
			continue
		}
		dueHolders = append(dueHolders, CapabilityDrainReleaseArgs{
			TenantID:    h.TenantID,
			InstanceID:  h.InstanceID,
			RunOpID:     h.RunOpID,
			Holder:      h.Holder,
			RestartOpID: h.RestartOpID,
		})
	}
	if len(dueHolders) > 0 {
		qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if err := c.queue.EnqueueCapabilityDrainReleaseMany(qctx, dueHolders); err != nil {
			c.o.Logger.WarnContext(ctx, "enqueue capability drain holders during rollback drain", "count", len(dueHolders), "error", err)
		}
		qcancel()
	}
	return max(nextWait, 50*time.Millisecond)
}

func (c *Controller) reconcilePendingCapabilityDrainHolders(ctx context.Context, tenantID, instanceID string) error {
	if c.queue == nil {
		return nil
	}
	var rows []sqlc.CapabilityDrainHolder
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := c.o.Store.WithScope(lctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var qerr error
		rows, qerr = q.ListPendingCapabilityDrainHolders(lctx, sqlc.ListPendingCapabilityDrainHoldersParams{
			TenantID:    tenantID,
			InstanceID:  instanceID,
			StaleBefore: pgtype.Timestamptz{Time: timeNow().Add(-staleCapabilityDrainHolderAge), Valid: true},
		})
		return qerr
	})
	cancel()
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	items := make([]CapabilityDrainReleaseArgs, len(rows))
	for i, h := range rows {
		items[i] = CapabilityDrainReleaseArgs{
			TenantID:    h.TenantID,
			InstanceID:  h.InstanceID,
			RunOpID:     h.RunOpID,
			Holder:      h.Holder,
			RestartOpID: h.RestartOpID,
		}
	}
	qctx, qcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	qerr := c.queue.EnqueueCapabilityDrainReleaseMany(qctx, items)
	qcancel()
	return qerr
}

func (c *Controller) reconcileCapabilityDrainRelease(ctx context.Context, args CapabilityDrainReleaseArgs) error {
	var (
		inst          sqlc.AgentInstance
		shouldRelease bool
		runOpID       = args.RunOpID
		releaseToken  = ids.New(ids.Operation)
	)
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := c.scope(qctx, args.TenantID, func(q *sqlc.Queries) error {
		shouldRelease = false
		cur, err := q.LockInstance(qctx, sqlc.LockInstanceParams{TenantID: args.TenantID, ID: args.InstanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
		}
		if err != nil {
			return err
		}
		h, err := q.GetCapabilityDrainHolderForUpdate(qctx, sqlc.GetCapabilityDrainHolderForUpdateParams{
			TenantID: args.TenantID,
			Holder:   args.Holder,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if h.RunOpID != "" {
			runOpID = h.RunOpID
		}
		checkOpID := h.RestartOpID
		if checkOpID == "" {
			checkOpID = args.RestartOpID
		}
		if checkOpID != "" {
			op, opErr := q.GetOperation(qctx, sqlc.GetOperationParams{TenantID: args.TenantID, ID: checkOpID})
			if opErr == nil {
				switch op.Status {
				case OpStatusPending, OpStatusRunning:
					if !h.ReleaseRequestedAt.Valid && h.RestartOpID == checkOpID {
						return nil
					}
					return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
				case OpStatusSucceeded:
					return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
				}
			} else if !errors.Is(opErr, pgx.ErrNoRows) {
				return opErr
			}
		}
		state := domain.InstanceState(cur.State)
		if (state != domain.StateRunning && state != domain.StateRestarting && state != domain.StateHibernating && state != domain.StateSnapshotting && state != domain.StateFailed) ||
			(!strings.HasPrefix(runOpID, oginit.BootRunPrefix) && runtimeRunOpID(cur) != runOpID) {
			return q.DeleteCapabilityDrainHolder(qctx, sqlc.DeleteCapabilityDrainHolderParams{TenantID: args.TenantID, Holder: args.Holder})
		}
		if h.UnackedStopAttempt > 0 {
			return nil
		}
		claimed, err := q.ClaimCapabilityDrainHolderForRelease(qctx, sqlc.ClaimCapabilityDrainHolderForReleaseParams{
			ReleaseToken: releaseToken,
			TenantID:     args.TenantID,
			Holder:       args.Holder,
		})
		if err != nil {
			return err
		}
		if claimed == 0 {
			return nil
		}
		inst = cur
		shouldRelease = true
		return nil
	})
	if err != nil {
		return err
	}
	if !shouldRelease {
		return nil
	}
	if err := c.undrainRuntime(ctx, inst, runOpID, args.Holder); err != nil {
		if domain.InstanceState(inst.State) == domain.StateFailed {
			var se *runtimeagent.StatusError
			if !errors.As(err, &se) {
				if stopped, known, inspErr := c.providerConfirmStopped(ctx, inst); inspErr == nil && known && stopped {
					_ = c.deleteCapabilityDrainHolderIfToken(context.WithoutCancel(ctx), args.TenantID, args.Holder, releaseToken)
					return nil
				}
			}
		}
		return err
	}
	_ = c.deleteCapabilityDrainHolderIfToken(context.WithoutCancel(ctx), args.TenantID, args.Holder, releaseToken)
	return nil
}

func (c *Controller) undrainRuntime(ctx context.Context, inst sqlc.AgentInstance, runOpID, holder string) error {
	uctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := c.agent(inst).UndrainFor(uctx, holder, runOpID); err != nil {
		c.o.Logger.WarnContext(ctx, "undrain runtime after deferred capability restart", "instance_id", inst.ID, "error", err)
		return err
	}
	c.o.Logger.InfoContext(ctx, "runtime undrained after deferred capability restart", "instance_id", inst.ID)
	return nil
}

func directSecretMCPEnvKeys(caps *runtimeagent.Capabilities) []string {
	out := []string{}
	if caps == nil {
		return out
	}
	for _, m := range caps.MCP {
		if m.Kind != "remote" || m.GatewayProxy || m.ID == "" {
			continue
		}
		for _, h := range m.Headers {
			if !h.Secret {
				continue
			}
			key := m.ID + ":" + domain.MCPHeaderEnvKey(m.Name, h.Name)
			if h.SecretRef != "" {
				key += ":" + h.SecretRef
			}
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func sortedUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func runtimeRunOpID(inst sqlc.AgentInstance) string {
	if inst.RuntimeRunOpID.Valid && inst.RuntimeRunOpID.String != "" {
		return inst.RuntimeRunOpID.String
	}
	if inst.EnvironmentIDRunOpID.Valid && strings.HasPrefix(inst.EnvironmentIDRunOpID.String, string(ids.Operation)+"_") {
		return inst.EnvironmentIDRunOpID.String
	}
	if inst.DeliveredDirectMcpRunOpID.Valid && strings.HasPrefix(inst.DeliveredDirectMcpRunOpID.String, string(ids.Operation)+"_") {
		return inst.DeliveredDirectMcpRunOpID.String
	}
	return ""
}

func effectiveDrainRunID(inst sqlc.AgentInstance, opts ConfigOptions) string {
	if strings.HasPrefix(opts.DrainRunID, oginit.BootRunPrefix) {
		return opts.DrainRunID
	}
	return runtimeRunOpID(inst)
}

func sameCapabilityRunRound(cur, snap sqlc.AgentInstance) bool {
	rc, rs := runtimeRunOpID(cur), runtimeRunOpID(snap)
	if rc != "" || rs != "" {
		return rc == rs
	}
	if cur.EnvironmentIDRunOpID.Valid != snap.EnvironmentIDRunOpID.Valid ||
		cur.EnvironmentIDRunOpID.String != snap.EnvironmentIDRunOpID.String {
		return false
	}
	if cur.EnvironmentIDRunOpID.Valid && cur.EnvironmentIDRunOpID.String != "" {
		return true
	}
	return cur.StateChangedAt.Time.Equal(snap.StateChangedAt.Time)
}

func directMCPDeliveryTracked(inst sqlc.AgentInstance) bool {
	runOp := runtimeRunOpID(inst)
	return runOp != "" &&
		inst.DeliveredDirectMcpRunOpID.Valid &&
		inst.DeliveredDirectMcpRunOpID.String == runOp
}

func hasStaleDirectMCP(tracked bool, delivered, current []string, legacyRuntime bool) bool {
	if !tracked {
		return legacyRuntime
	}
	for _, key := range delivered {
		if !slices.Contains(current, key) {
			return true
		}
	}
	return false
}

func shouldClearPolicyRestartRequired(expectedRunOpID, appliedPolicyRunOpID, desiredDigest, appliedDigest string) bool {
	if expectedRunOpID == "" || appliedPolicyRunOpID == "" {
		return false
	}
	if strings.HasPrefix(expectedRunOpID, oginit.BootRunPrefix) || strings.HasPrefix(appliedPolicyRunOpID, oginit.BootRunPrefix) {
		return false
	}
	if appliedPolicyRunOpID != expectedRunOpID {
		return false
	}
	if appliedDigest == "" {
		return false
	}
	if desiredDigest == "" {
		return true
	}
	return appliedDigest == desiredDigest
}

func confirmAppliedPolicyStateTx(
	ctx context.Context,
	q *sqlc.Queries,
	cur sqlc.AgentInstance,
	expectedRunOpID, appliedPolicyRunOpID, appliedDigest string,
) (cleared bool, err error) {
	if expectedRunOpID == "" || appliedPolicyRunOpID == "" || appliedDigest == "" {
		return false, nil
	}
	if strings.HasPrefix(expectedRunOpID, oginit.BootRunPrefix) || strings.HasPrefix(appliedPolicyRunOpID, oginit.BootRunPrefix) {
		return false, nil
	}
	if appliedPolicyRunOpID != expectedRunOpID {
		return false, nil
	}
	if cur.PolicyGeneration > 0 && (cur.PolicyRemotePending || !policyReceiptMatchesInstance(cur, cur.PolicyGeneration)) {
		return false, nil
	}
	desiredDigest := cur.DesiredManagedPolicyDigest
	clearRestart := shouldClearPolicyRestartRequired(expectedRunOpID, appliedPolicyRunOpID, desiredDigest, appliedDigest)
	if _, err := q.SetInstanceManagedPolicyState(ctx, sqlc.SetInstanceManagedPolicyStateParams{
		TenantID:             cur.TenantID,
		ID:                   cur.ID,
		DesiredDigest:        desiredDigest,
		AppliedDigest:        appliedDigest,
		ClearRestartRequired: clearRestart,
	}); err != nil {
		return false, err
	}
	return clearRestart, nil
}

func (c *Controller) emitMCPGatewayUnsupportedTx(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, skipped []string) error {
	c.o.Logger.WarnContext(ctx, "runtime does not advertise mcp_gateway capability; gateway-proxied MCP servers skipped",
		"instance_id", inst.ID, "tenant_id", inst.TenantID, "mcp_servers", skipped)
	if err := EmitInstanceWarning(ctx, q, inst, map[string]any{
		"code":        WarningMCPGatewayUnsupported,
		"mcp_servers": skipped,
		"message":     MCPGatewayUnsupportedMessage,
	}); err != nil {
		return err
	}
	return c.notifyInstanceOwner(ctx, q, inst, "mcp_gateway_unsupported", "instance.mcp_gateway_unsupported",
		map[string]any{"Instance": inst.Name, "Servers": strings.Join(skipped, ", ")},
		map[string]any{"instance_id": inst.ID, "mcp_servers": skipped})
}

func (c *Controller) notifyInstanceOwner(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, key, notifType string, tplData, payload map[string]any) error {
	if c.notifier == nil {
		return nil
	}
	owner, err := q.GetUser(ctx, inst.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load instance owner for notification: %w", err)
	}
	title, body, err := c.notifier.Render(key, i18n.Resolve(owner.Locale.String), tplData)
	if err != nil {
		return fmt.Errorf("render instance owner notification %s: %w", key, err)
	}
	raw, _ := json.Marshal(payload)
	if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID: ids.New(ids.Notification), UserID: owner.ID,
		TenantID: pgtype.Text{String: inst.TenantID, Valid: true},
		Type:     notifType, Title: title, Body: body, Data: raw, CreatedAt: pgtype.Timestamptz{Time: timeNow().UTC(), Valid: true},
	}); err != nil {
		return fmt.Errorf("create instance owner notification %s: %w", notifType, err)
	}
	return nil
}

func (c *Controller) pushModelsWithOptions(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) error {
	if c.models == nil || !opts.ModelGateway {
		return c.handleLegacyModelRestartIfMarked(ctx, inst, opts)
	}
	models, ok, err := c.models(ctx, inst, opts)
	if err != nil {
		return err
	}
	if !ok {
		if inst.PolicyGeneration > 0 && inst.PolicyReceiptSeq != inst.T3MigrationConfigSeq {
			return c.requestPolicyRestart(ctx, inst, opts)
		}
		return c.handleLegacyModelRestartIfMarked(ctx, inst, opts)
	}
	if inst.PolicyGeneration > 0 {
		if !opts.ManagedPolicy || opts.DrainRunID != runtimeRunOpID(inst) {
			return errManagedPolicyReceiptUnavailable
		}
		inst, err = c.allocateModelSequence(ctx, inst)
		if err != nil {
			return err
		}
		models.RunOpID = inst.T3MigrationObservedRunOpID
		models.ConfigSeq = inst.T3MigrationConfigSeq
		models.PolicyGeneration = inst.PolicyGeneration
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeConfigureTimeout)
	defer cancel()
	res, err := c.agent(inst).PutModels(cctx, models)
	if errors.Is(err, runtimeagent.ErrModelsNotSupported) && inst.PolicyGeneration == 0 {
		return nil
	}
	auditErr := c.auditScrubbedSubscriptions(ctx, inst, res.ScrubbedSubscriptions)
	if inst.PolicyGeneration > 0 {
		if res.SecurityRestartRequired || res.RestartRequired || errors.Is(err, runtimeagent.ErrModelsNotSupported) {
			return errors.Join(err, auditErr, c.requestPolicyRestart(ctx, inst, opts))
		}
		if err != nil || auditErr != nil {
			return errors.Join(err, auditErr)
		}
		if res.EffectiveRunOpID != models.RunOpID || res.AppliedPolicyRunOpID != models.RunOpID ||
			res.ObservedConfigSeq != models.ConfigSeq || res.OgInitBootEpoch != inst.T3MigrationBootEpoch {
			return errManagedPolicyReceiptUnavailable
		}
		if err := c.confirmPolicyReceipt(ctx, inst, res); err != nil {
			return err
		}
	}
	var restartErr error
	if res.SecurityRestartRequired {
		restartErr = c.handleModelRestart(ctx, inst, true, true)
	}
	if combinedErr := errors.Join(err, auditErr, restartErr); combinedErr != nil {
		return combinedErr
	}
	if len(res.ACPAgents) > 0 {
		c.reportACPAgents(ctx, inst, res.ACPAgents)
	}
	c.o.Logger.InfoContext(ctx, "models pushed", "instance_id", inst.ID, "protocols", len(models.ModelProviders),
		"restart_required", res.RestartRequired, "security_restart_required", res.SecurityRestartRequired, "models_trimmed", res.ModelsTrimmed)
	if res.SecurityRestartRequired {
		return nil
	}
	return c.handleModelRestart(ctx, inst, res.RestartRequired, false)
}

func (c *Controller) handleLegacyModelRestartIfMarked(ctx context.Context, inst sqlc.AgentInstance, opts ConfigOptions) error {
	checkDirectFallback := !inst.ModelRestartRequiredAt.Valid && !opts.Substitute && opts.UserIsolation
	if !inst.ModelRestartRequiredAt.Valid && !checkDirectFallback {
		return nil
	}
	var (
		policy      domain.SecurityPolicy
		needMark    bool
		directMatch bool
	)
	if err := c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
		raw, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
		if err != nil {
			return fmt.Errorf("tenant security policy: %w", err)
		}
		policy, err = domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		if !inst.ModelRestartRequiredAt.Valid &&
			!opts.Substitute && opts.UserIsolation &&
			domain.InstanceModelSourceFor(policy, true, true) == domain.ModelSourceProviders &&
			policy.AllowDirectModelKeys {
			onPool, err := q.InstanceOnPool(ctx, sqlc.InstanceOnPoolParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if err != nil {
				return err
			}
			if !onPool {
				rotated, err := q.HasDirectFallbackSecretRotatedSince(ctx, sqlc.HasDirectFallbackSecretRotatedSinceParams{
					TenantID:  inst.TenantID,
					ProjectID: inst.ProjectID,
					Since:     inst.StateChangedAt,
				})
				if err != nil {
					return err
				}
				directMatch = rotated
			}
		}
		if directMatch {
			needMark = true
			if policy.RestartChanges() == domain.ModelRestartOnNextStart {
				_, err := q.MarkInstanceModelRestartRequired(ctx, sqlc.MarkInstanceModelRestartRequiredParams{
					TenantID: inst.TenantID,
					ID:       inst.ID,
				})
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if needMark {
		if policy.RestartChanges() == domain.ModelRestartOnNextStart {
			return nil
		}
		return c.handleModelRestart(ctx, inst, true, false)
	}
	if !inst.ModelRestartRequiredAt.Valid || policy.RestartChanges() != domain.ModelRestartIdleRestart {
		return nil
	}
	return c.handleModelRestart(ctx, inst, true, false)
}

func (c *Controller) handleModelRestart(ctx context.Context, inst sqlc.AgentInstance, restartRequired, securityRestartRequired bool) error {
	if !restartRequired && !securityRestartRequired {
		if !inst.ModelRestartRequiredAt.Valid {
			return nil
		}
		return c.scope(ctx, inst.TenantID, func(q *sqlc.Queries) error {
			return q.ClearInstanceModelRestartRequired(ctx, sqlc.ClearInstanceModelRestartRequiredParams{TenantID: inst.TenantID, ID: inst.ID})
		})
	}
	if securityRestartRequired {
		return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if cur.State != string(domain.StateRunning) {
				return nil
			}
			if _, err := q.MarkInstanceModelRestartRequired(ctx, sqlc.MarkInstanceModelRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
				return err
			}
			if _, err := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{TenantID: cur.TenantID, InstanceID: cur.ID}); !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			op, _, err := Begin(ctx, q, tx, c.queue, cur, OpRestart, domain.StateRestarting, Actor{System: true}, "")
			if err != nil {
				return err
			}
			if err := q.RecordInstanceModelPlatformRestart(ctx, sqlc.RecordInstanceModelPlatformRestartParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
				return err
			}
			return c.o.Audit.Record(ctx, q, audit.Entry{
				TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "restartInstanceForSecurityPolicy",
				ResourceType: "instance", ResourceID: cur.ID, Params: map[string]any{"operation_id": op.ID, "reason": "personal_login_policy_tightened"},
			})
		})
	}
	var mode string
	if err := c.scopeReadOnly(ctx, inst.TenantID, func(q *sqlc.Queries) error {
		raw, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
		if err != nil {
			return fmt.Errorf("tenant security policy: %w", err)
		}
		policy, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		mode = policy.RestartChanges()
		return nil
	}); err != nil || mode == domain.ModelRestartOnNextStart {
		return err
	}
	inUse := true
	var (
		holder  string
		runOpID string
	)
	now := timeNow()
	if mode == domain.ModelRestartIdleRestart &&
		domain.ModelPlatformRestartAllowed(timePtr(inst.ModelPlatformRestartedAt), now) &&
		IdleCandidate(inst, now) {
		act, actErr := c.Activity(ctx, inst)
		recentWork := actErr == nil && act.LastWorkEndedAt != nil &&
			now.Sub(clampActivityTime(act.LastWorkEndedAt.UTC(), now)) < domain.ScheduledSnapshotIdle
		if !ActivityInUse(act, actErr) && !recentWork {
			drainRes, derr := c.AcquireIdleRestartDrain(ctx, inst, "model")
			if derr != nil {
				return derr
			}
			postRecentWork := drainRes.Activity.LastWorkEndedAt != nil &&
				now.Sub(clampActivityTime(drainRes.Activity.LastWorkEndedAt.UTC(), now)) < domain.ScheduledSnapshotIdle
			if !drainRes.Drained || ActivityInUse(drainRes.Activity, nil) || postRecentWork {
				if drainRes.Holder != "" {
					_ = c.ReleaseIdleDrain(ctx, inst, drainRes.Holder, drainRes.RunOpID, "", nil)
				}
			} else {
				holder = drainRes.Holder
				runOpID = drainRes.RunOpID
				inUse = false
			}
		}
	}
	var attemptedOpID string
	txErr := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		attemptedOpID = ""
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.State != string(domain.StateRunning) {
			return nil
		}
		marked, err := q.MarkInstanceModelRestartRequired(ctx, sqlc.MarkInstanceModelRestartRequiredParams{TenantID: cur.TenantID, ID: cur.ID})
		if err != nil {
			return err
		}
		switch mode {
		case domain.ModelRestartWarn:
			if marked == 0 {
				return nil
			}
			return EmitInstanceWarning(ctx, q, cur, map[string]any{"code": WarningModelRestartRequired, "message": ModelRestartRequiredMessage})
		case domain.ModelRestartIdleRestart:
			if last := timePtr(cur.ModelPlatformRestartedAt); !domain.ModelPlatformRestartAllowed(last, timeNow()) {
				alreadyWarned, err := q.HasModelRestartLimitWarningSince(ctx, sqlc.HasModelRestartLimitWarningSinceParams{
					TenantID:   cur.TenantID,
					InstanceID: cur.ID,
					Since:      pgtype.Timestamptz{Time: last.UTC(), Valid: true},
				})
				if err != nil {
					return err
				}
				if alreadyWarned {
					return nil
				}
				c.o.Logger.WarnContext(ctx, "model change still requires a restart after a platform restart; warning the owner instead",
					"instance_id", cur.ID, "tenant_id", cur.TenantID, "last_platform_restart", last.UTC())
				if err := c.o.Audit.Record(ctx, q, audit.Entry{
					TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "restartInstanceForModelChange",
					ResourceType: "instance", ResourceID: cur.ID, Result: audit.ResultFailure,
					Params: map[string]any{"reason": "restart_limit", "last_platform_restart_at": last.UTC(), "fallback": domain.ModelRestartWarn},
				}); err != nil {
					return err
				}
				return EmitInstanceWarning(ctx, q, cur, map[string]any{
					"code": WarningModelRestartRequired, "message": ModelRestartRequiredMessage, "reason": "restart_limit",
				})
			}
			if inUse || !SameRuntimeRun(inst, cur, runOpID) {
				return nil
			}
			op, err := RestartIfIdle(ctx, q, tx, c.queue, cur, timeNow())
			if err != nil || op == nil {
				return err
			}
			if holder != "" {
				claimed, cerr := q.ClaimCapabilityDrainHolderForRestart(ctx, sqlc.ClaimCapabilityDrainHolderForRestartParams{
					TenantID:    cur.TenantID,
					Holder:      holder,
					RestartOpID: op.ID,
				})
				if cerr != nil {
					return cerr
				}
				if claimed != 1 {
					return errIdleDrainHolderLost
				}
			}
			if err := q.RecordInstanceModelPlatformRestart(ctx, sqlc.RecordInstanceModelPlatformRestartParams{TenantID: cur.TenantID, ID: cur.ID}); err != nil {
				return err
			}
			if err := c.o.Audit.Record(ctx, q, audit.Entry{
				TenantID: cur.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle", Action: "restartInstanceForModelChange",
				ResourceType: "instance", ResourceID: cur.ID, Params: map[string]any{"operation_id": op.ID},
			}); err != nil {
				return err
			}
			attemptedOpID = op.ID
			return nil
		}
		return nil
	})
	if errors.Is(txErr, errIdleDrainHolderLost) {
		return nil
	}
	if holder != "" && (txErr != nil || attemptedOpID == "") {
		if rerr := c.ReleaseIdleDrain(ctx, inst, holder, runOpID, attemptedOpID, txErr); rerr != nil && txErr == nil {
			return rerr
		}
	}
	return txErr
}

func (c *Controller) auditRemovedCapabilities(ctx context.Context, inst sqlc.AgentInstance, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	err := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		return c.o.Audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
			Action: "removeUnmanagedCapabilities", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"removed": removed, "count": len(removed)},
		})
	})
	if err != nil {
		return fmt.Errorf("audit removed capabilities for %s: %w", inst.ID, err)
	}
	return nil
}

func (c *Controller) auditScrubbedSubscriptions(ctx context.Context, inst sqlc.AgentInstance, scrubbed []string) error {
	incoming := oginit.SanitizeScrubbedSubscriptionPaths(scrubbed)
	eventID, files, err := c.claimPendingScrubAudit(ctx, inst, incoming)
	if err != nil || len(files) == 0 {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			c.finishPendingScrubAudit(inst, eventID, files, false)
		}
	}()
	err = c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		return c.o.Audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "lifecycle",
			Action: "scrubPersonalSubscriptionCredentials", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"event_id": eventID, "files": files, "count": len(files)},
		})
	})
	if err != nil {
		return fmt.Errorf("audit scrubbed personal subscription credentials for %s: %w", inst.ID, err)
	}
	committed = true
	c.finishPendingScrubAudit(inst, eventID, files, true)
	c.notifyScrubbedSubscriptions(ctx, inst, files)
	return nil
}

func (c *Controller) hasPendingScrubAudit(inst sqlc.AgentInstance) bool {
	key := scrubAuditKey(inst)
	c.scrubAuditMu.Lock()
	defer c.scrubAuditMu.Unlock()
	cur, ok := c.pendingScrubAudit[key]
	return ok && len(cur.files) > 0
}

func (c *Controller) filterUncommittedOpAudits(opID string, removed, scrubbed []string) (remOut, scrOut []string) {
	scrubbed = oginit.SanitizeScrubbedSubscriptionPaths(scrubbed)
	if opID == "" || (len(removed) == 0 && len(scrubbed) == 0) {
		return removed, scrubbed
	}
	c.scrubAuditMu.Lock()
	defer c.scrubAuditMu.Unlock()
	rec, ok := c.committedOpAudits[opID]
	if !ok {
		return removed, scrubbed
	}
	for _, r := range removed {
		if _, done := rec.removed[r]; !done {
			remOut = append(remOut, r)
		}
	}
	for _, s := range scrubbed {
		if _, done := rec.scrubbed[s]; !done {
			scrOut = append(scrOut, s)
		}
	}
	return remOut, scrOut
}

func (c *Controller) markCommittedOpAudits(opID string, removed, scrubbed []string) {
	if opID == "" || (len(removed) == 0 && len(scrubbed) == 0) {
		return
	}
	now := timeNow()
	c.scrubAuditMu.Lock()
	defer c.scrubAuditMu.Unlock()
	if c.committedOpAudits == nil {
		c.committedOpAudits = make(map[string]committedOpAudit)
	}
	if len(c.committedOpAudits) >= 4096 {
		ttl := max(c.o.ReadyTimeout, 5*time.Minute)
		for k, v := range c.committedOpAudits {
			if now.Sub(v.at) > ttl {
				delete(c.committedOpAudits, k)
			}
		}
	}
	rec := c.committedOpAudits[opID]
	rec.at = now
	if len(removed) > 0 {
		if rec.removed == nil {
			rec.removed = make(map[string]struct{}, len(removed))
		}
		for _, r := range removed {
			rec.removed[r] = struct{}{}
		}
	}
	if len(scrubbed) > 0 {
		if rec.scrubbed == nil {
			rec.scrubbed = make(map[string]struct{}, len(scrubbed))
		}
		for _, s := range scrubbed {
			rec.scrubbed[s] = struct{}{}
		}
	}
	c.committedOpAudits[opID] = rec
}

func scrubAuditKey(inst sqlc.AgentInstance) string {
	return inst.TenantID + ":" + inst.ID
}

func (c *Controller) claimPendingScrubAudit(ctx context.Context, inst sqlc.AgentInstance, incoming []string) (string, []string, error) {
	key := scrubAuditKey(inst)
	pendingToMerge := incoming
	for {
		c.scrubAuditMu.Lock()
		cur, hasCur := c.pendingScrubAudit[key]
		if len(pendingToMerge) > 0 {
			merged := sortedUniqueStrings(append(append([]string(nil), cur.files...), pendingToMerge...))
			pendingToMerge = nil
			if len(merged) > 0 {
				if cur.eventID == "" {
					cur.eventID = ids.New(ids.AuditLog)
				}
				cur.files = merged
				if c.pendingScrubAudit == nil {
					c.pendingScrubAudit = make(map[string]pendingScrubAuditEvent)
				}
				if !hasCur && len(c.pendingScrubAudit) >= 4096 {
					for k, v := range c.pendingScrubAudit {
						if !v.inFlight {
							delete(c.pendingScrubAudit, k)
							break
						}
					}
				}
				c.pendingScrubAudit[key] = cur
				hasCur = true
			}
		}
		if !hasCur || len(cur.files) == 0 {
			c.scrubAuditMu.Unlock()
			return "", nil, nil
		}
		if cur.inFlight {
			waitCh := cur.done
			c.scrubAuditMu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return "", nil, ctx.Err()
			}
		}
		cur.inFlight = true
		cur.done = make(chan struct{})
		eventID := cur.eventID
		files := slices.Clone(cur.files)
		c.pendingScrubAudit[key] = cur
		c.scrubAuditMu.Unlock()
		return eventID, files, nil
	}
}

func (c *Controller) finishPendingScrubAudit(inst sqlc.AgentInstance, claimedEventID string, committedFiles []string, committed bool) {
	key := scrubAuditKey(inst)
	c.scrubAuditMu.Lock()
	defer c.scrubAuditMu.Unlock()
	cur, ok := c.pendingScrubAudit[key]
	if !ok || !cur.inFlight || cur.eventID != claimedEventID {
		return
	}
	waitCh := cur.done
	cur.inFlight = false
	cur.done = nil
	if committed {
		done := make(map[string]struct{}, len(committedFiles))
		for _, f := range committedFiles {
			done[f] = struct{}{}
		}
		var remaining []string
		for _, f := range cur.files {
			if _, ok := done[f]; !ok {
				remaining = append(remaining, f)
			}
		}
		if len(remaining) == 0 {
			delete(c.pendingScrubAudit, key)
		} else {
			cur.eventID = ids.New(ids.AuditLog)
			cur.files = remaining
			c.pendingScrubAudit[key] = cur
		}
	} else {
		c.pendingScrubAudit[key] = cur
	}
	if waitCh != nil {
		close(waitCh)
	}
}

const scrubbedAdminNotifBatchSize = 500

type scrubbedAdminNotif struct {
	id     string
	userID string
	title  string
	body   string
}

func insertScrubbedAdminNotificationsBatch(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	raw []byte,
	now time.Time,
	rows []scrubbedAdminNotif,
) error {
	tid := pgtype.Text{String: tenantID, Valid: true}
	createdAt := pgtype.Timestamptz{Time: now, Valid: true}
	for start := 0; start < len(rows); start += scrubbedAdminNotifBatchSize {
		end := min(start+scrubbedAdminNotifBatchSize, len(rows))
		chunk := rows[start:end]
		n := len(chunk)
		idsList := make([]string, n)
		userIDs := make([]string, n)
		titles := make([]string, n)
		bodies := make([]string, n)
		dataList := make([][]byte, n)
		for i, r := range chunk {
			idsList[i] = r.id
			userIDs[i] = r.userID
			titles[i] = r.title
			bodies[i] = r.body
			dataList[i] = raw
		}
		if err := q.CreateNotificationsBatch(ctx, sqlc.CreateNotificationsBatchParams{
			Ids:       idsList,
			UserIds:   userIDs,
			TenantID:  tid,
			Type:      "instance.personal_subscription_scrubbed",
			Titles:    titles,
			Bodies:    bodies,
			Data:      dataList,
			CreatedAt: createdAt,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (c *Controller) notifyScrubbedSubscriptions(ctx context.Context, inst sqlc.AgentInstance, files []string) {
	if c.notifier == nil || len(files) == 0 {
		return
	}
	tplData := map[string]any{"Instance": inst.Name, "Files": strings.Join(files, ", ")}
	payload := map[string]any{"instance_id": inst.ID, "files": files}
	if nerr := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		return c.notifyInstanceOwner(ctx, q, inst, "personal_subscription_scrubbed", "instance.personal_subscription_scrubbed", tplData, payload)
	}); nerr != nil {
		c.o.Logger.WarnContext(ctx, "notify owner of scrubbed personal subscription credentials", "instance_id", inst.ID, "error", nerr)
	}
	raw, _ := json.Marshal(payload)
	now := timeNow().UTC()
	var (
		pending []scrubbedAdminNotif
		listErr error
	)
	batchErr := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		admins, err := q.ListTenantAdminContacts(ctx, inst.TenantID)
		if err != nil {
			listErr = err
			return err
		}
		pending = make([]scrubbedAdminNotif, 0, len(admins))
		for _, admin := range admins {
			if admin.ID == inst.OwnerID {
				continue
			}
			title, body, rerr := c.notifier.Render("personal_subscription_scrubbed", i18n.Resolve(admin.Locale.String), tplData)
			if rerr != nil {
				c.o.Logger.WarnContext(ctx, "render tenant admin notification for scrubbed personal subscription credentials", "instance_id", inst.ID, "user_id", admin.ID, "error", rerr)
				continue
			}
			pending = append(pending, scrubbedAdminNotif{
				id:     ids.New(ids.Notification),
				userID: admin.ID,
				title:  title,
				body:   body,
			})
		}
		if len(pending) == 0 {
			return nil
		}
		return insertScrubbedAdminNotificationsBatch(ctx, q, inst.TenantID, raw, now, pending)
	})
	if listErr != nil {
		c.o.Logger.WarnContext(ctx, "list tenant admins for scrubbed personal subscription credentials notification", "instance_id", inst.ID, "error", listErr)
		return
	}
	if batchErr != nil {
		for _, item := range pending {
			if cerr := c.o.Store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
				return q.CreateNotification(ctx, sqlc.CreateNotificationParams{
					ID:        item.id,
					UserID:    item.userID,
					TenantID:  pgtype.Text{String: inst.TenantID, Valid: true},
					Type:      "instance.personal_subscription_scrubbed",
					Title:     item.title,
					Body:      item.body,
					Data:      raw,
					CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
				})
			}); cerr != nil {
				c.o.Logger.WarnContext(ctx, "create tenant admin notification for scrubbed personal subscription credentials", "instance_id", inst.ID, "user_id", item.userID, "error", cerr)
			}
		}
	}
}
