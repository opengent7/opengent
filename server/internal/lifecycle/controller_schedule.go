package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func pickOwnThenPool(candsByArch [][]domain.NodeCandidate, pool map[string]bool, cpu, memory int64) (domain.NodeCandidate, int, error) {
	for idx, cands := range candsByArch {
		var own []domain.NodeCandidate
		for _, c := range cands {
			if !pool[c.NodeID] {
				own = append(own, c)
			}
		}
		if chosen, err := domain.PickNode(own, cpu, memory, ""); err == nil {
			return chosen, idx, nil
		}
	}
	for idx, cands := range candsByArch {
		var shared []domain.NodeCandidate
		for _, c := range cands {
			if pool[c.NodeID] {
				shared = append(shared, c)
			}
		}
		if len(shared) == 0 {
			continue
		}
		if chosen, err := domain.PickNode(shared, cpu, memory, ""); err == nil {
			return chosen, idx, nil
		}
	}
	return domain.NodeCandidate{}, -1, domain.ErrNoCapacity
}

func (c *Controller) schedule(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	if IsSystemInPlaceIdentityRepair(op) {
		return c.setPhaseFor(ctx, op, inst, phaseEnsure, 0)
	}
	if op.Type != OpStart && op.Type != OpWake && !inst.NodeID.Valid &&
		(inst.PendingRuntimeVersionID.Valid || len(inst.PendingImage) > 0 || (inst.CustomImageID.Valid && inst.TargetID.Valid)) {
		if err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
			cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if op.Type == OpRetry && cur.TargetID.Valid && !cur.NodeID.Valid {
				if cur.SandboxImage.Valid || cur.ActualState != "" {
					return nil
				}
				placed, perr := q.InstanceHasPlacementHistory(ctx, sqlc.InstanceHasPlacementHistoryParams{
					TenantID: cur.TenantID, InstanceID: cur.ID,
				})
				if perr != nil || placed {
					return perr
				}
			}
			cur, err = resolveTargetImage(ctx, q, cur, op.ID)
			if err != nil {
				return err
			}
			inst = cur
			return nil
		}); err != nil {
			if errors.Is(err, errRolloutBusy) {
				return waitFor(c.o.PollInterval), nil
			}
			return next{}, fmt.Errorf("resolve target image of %s: %w", inst.ID, err)
		}
	}
	err := c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockTenantInstances(ctx, inst.TenantID); err != nil {
			return err
		}
		if curInst, gerr := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); gerr == nil {
			inst = curInst
		} else if !errors.Is(gerr, pgx.ErrNoRows) {
			return gerr
		}
		effInst, imageArch, err := EffectiveEnsureInstance(ctx, q, inst)
		if err != nil {
			return err
		}
		if inst.TargetID.Valid && (op.Type == OpStart || op.Type == OpWake || (op.Type == OpRetry && inst.NodeID.Valid)) {
			revoked, err := q.InstancePoolGrantRevoked(ctx, sqlc.InstancePoolGrantRevokedParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			if err != nil {
				return err
			}
			if revoked {
				return errPoolGrantRevoked
			}
		}
		var lockedInst sqlc.AgentInstance
		lockForSchedule := func() error {
			var err error
			if lockedInst, err = q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
				return err
			}
			curOp, err := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: op.TenantID, ID: op.ID})
			if err != nil {
				return err
			}
			op = curOp
			if curOp.CancelRequestedAt.Valid {
				return errCancelRequested
			}
			return nil
		}
		finishStartWake := func() error {
			if err := lockForSchedule(); err != nil {
				return err
			}
			if c.egress != nil && c.queue != nil {
				if err := c.queue.EnqueueEgressSync(ctx, tx); err != nil {
					return err
				}
			}
			_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure})
			return err
		}
		if (op.Type == OpStart || op.Type == OpWake) && (inst.NodeID.Valid || inst.TargetID.Valid) {
			if err := c.checkPlacedStartWakeCapacity(ctx, q, inst, imageArch); err != nil {
				return err
			}
			return finishStartWake()
		}
		placedSandbox := false
		if !inst.NodeID.Valid && inst.TargetID.Valid {
			switch op.Type {
			case OpStart, OpWake:
				placedSandbox = true
			case OpRetry:
				if inst.SandboxImage.Valid || inst.ActualState != "" {
					placedSandbox = true
				} else {
					var perr error
					placedSandbox, perr = q.InstanceHasPlacementHistory(ctx, sqlc.InstanceHasPlacementHistoryParams{
						TenantID: inst.TenantID, InstanceID: inst.ID,
					})
					if perr != nil {
						return perr
					}
				}
			}
		}
		class, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{
			TenantID: inst.TenantID, Key: inst.InstanceClass,
		})
		classDeleted := errors.Is(err, pgx.ErrNoRows)
		if classDeleted && !inst.NodeID.Valid && !placedSandbox {
			return errInstanceClassDeleted
		}
		if err != nil && !classDeleted {
			return err
		}
		targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
			TenantID: inst.TenantID, ProjectIds: []string{inst.ProjectID}, TargetID: inst.TargetID,
		})
		if err != nil {
			return err
		}
		runtimes := map[string]string{}
		var targetIDs, poolIDs, sandboxIDs []string
		for _, t := range targets {
			if !classDeleted && !inst.NodeID.Valid && !placedSandbox && !domain.TargetTypeAllowed(class.AllowedTargetTypes, t.Type) {
				continue
			}
			if effInst.CustomImageID.Valid && t.Type != "sandbox" && !domain.TargetSupportsCustomImage(t.Type) {
				continue
			}
			level := domain.StrongerSandbox(inst.SandboxLevel, t.MinSandboxLevel)
			if t.TenantID == ids.PoolTenant {
				runtimes[t.ID] = domain.SandboxRuntimeFor(domain.PoolSandboxLevel(level))
				poolIDs = append(poolIDs, t.ID)
				continue
			}
			runtimes[t.ID] = domain.SandboxRuntimeFor(level)
			if t.Type == "sandbox" {
				if runtimes[t.ID] == "" {
					sandboxIDs = append(sandboxIDs, t.ID)
				}
				continue
			}
			targetIDs = append(targetIDs, t.ID)
		}
		nodes, err := q.ListSchedulableNodes(ctx, sqlc.ListSchedulableNodesParams{
			RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: targetIDs,
		})
		if err != nil {
			return err
		}
		var poolNodes []sqlc.ListSchedulablePoolNodesRow
		if len(poolIDs) > 0 {
			if err := q.LockPoolTargets(ctx, poolIDs); err != nil {
				return err
			}
			if poolNodes, err = q.ListSchedulablePoolNodes(ctx, sqlc.ListSchedulablePoolNodesParams{
				RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: poolIDs,
			}); err != nil {
				return err
			}
		}
		pool := map[string]bool{}
		for _, n := range poolNodes {
			pool[n.ID] = true
			nodes = append(nodes, sqlc.ListSchedulableNodesRow(n))
		}
		now := timeNow()
		candsForArch := func(arch string) []domain.NodeCandidate {
			out := make([]domain.NodeCandidate, 0, len(nodes))
			for _, n := range nodes {
				var capacity, external nodeResources
				_ = json.Unmarshal(n.Capacity, &capacity)
				_ = json.Unmarshal(n.External, &external)
				members, archOK := clusterScheduleFilter(n.Arch, n.Cluster, arch)
				cand := domain.NodeCandidate{
					NodeID: n.ID, TargetID: n.TargetID, Cordoned: n.Cordoned, Draining: n.Draining,
					Ready:       domain.NodeStatus(timePtr(n.LastHeartbeatAt), now) == domain.NodeReady,
					CapacityCPU: capacity.CPUMillis, CapacityMemory: capacity.MemoryBytes,
					AllocatedCPU: n.AllocatedCpuMillis + external.CPUMillis, AllocatedMemory: n.AllocatedMemoryBytes + external.MemoryBytes,
					SandboxRuntimes: n.SandboxRuntimes, Members: members,
				}
				if op.Type == OpRetry && inst.NodeID.Valid && inst.NodeID.String == n.ID {
					cand.Members = nil
				}
				if rt := runtimes[n.TargetID]; rt != "" && !slices.Contains(n.SandboxRuntimes, rt) {
					cand.Ready = false
				}
				if !archOK {
					cand.Ready = false
				}
				out = append(out, cand)
			}
			return out
		}
		cands := candsForArch(imageArch)
		if op.Type == OpStart || op.Type == OpWake {
			return finishStartWake()
		}
		var chosen domain.NodeCandidate
		var chosenBuild domain.ImageBuildCandidate
		switch {
		case inst.NodeID.Valid:
			for _, cand := range cands {
				if cand.NodeID == inst.NodeID.String {
					if picked, perr := domain.PickNode([]domain.NodeCandidate{cand}, inst.CpuMillis, inst.MemoryBytes, ""); perr == nil {
						chosen = picked
					}
				}
			}
			if chosen.NodeID == "" {
				return domain.ErrNoCapacity
			}
		case placedSandbox:
			if chosen.TargetID, err = c.pickSandbox(ctx, q, effInst, []string{inst.TargetID.String}, imageArch); err != nil {
				return err
			}
		default:
			candsByArch := [][]domain.NodeCandidate{cands}
			var archBuilds []domain.ImageBuildCandidate
			if effInst.CustomImageID.Valid {
				archBuilds = append(archBuilds, domain.ImageBuildCandidate{})
				for _, altPlatform := range []string{domain.PlatformAMD64, domain.PlatformARM64} {
					altArch := domain.PlatformArch(altPlatform)
					if altArch == imageArch {
						continue
					}
					altBuild, ok, berr := ResolveInstanceArchBuild(ctx, q, effInst, []string{altPlatform})
					if berr != nil {
						return berr
					}
					if !ok {
						continue
					}
					candsByArch = append(candsByArch, candsForArch(altArch))
					archBuilds = append(archBuilds, altBuild)
				}
			}
			var archIdx int
			if chosen, archIdx, err = pickOwnThenPool(candsByArch, pool, inst.CpuMillis, inst.MemoryBytes); err != nil {
				if !errors.Is(err, domain.ErrNoCapacity) || len(sandboxIDs) == 0 {
					return err
				}
				sandboxArch := imageArch
				var sandboxBuild domain.ImageBuildCandidate
				if effInst.CustomImageID.Valid && imageArch != sandbox.ImageArch {
					altBuild, ok, berr := ResolveInstanceArchBuild(ctx, q, effInst, []string{domain.PlatformForArch(sandbox.ImageArch)})
					if berr != nil {
						return berr
					}
					if ok {
						sandboxArch, sandboxBuild = sandbox.ImageArch, altBuild
					}
				}
				if chosen.TargetID, err = c.pickSandbox(ctx, q, effInst, sandboxIDs, sandboxArch); err != nil {
					return err
				}
				chosenBuild = sandboxBuild
			} else if archIdx > 0 && archIdx < len(archBuilds) {
				chosenBuild = archBuilds[archIdx]
			}
		}
		if err := lockForSchedule(); err != nil {
			return err
		}
		if chosenBuild.BuildID != "" {
			if lockedInst.CustomImageID != inst.CustomImageID || lockedInst.CustomImageBuildID != inst.CustomImageBuildID {
				return domain.ErrNoCapacity
			}
			_, bound, err := bindInstanceArchBuild(ctx, q, lockedInst, chosenBuild)
			if err != nil {
				return err
			}
			if !bound {
				return domain.ErrNoCapacity
			}
		}
		if err := q.SetInstancePlacement(ctx, sqlc.SetInstancePlacementParams{
			TenantID: inst.TenantID, ID: inst.ID, TargetID: text(chosen.TargetID), NodeID: pgtype.Text{String: chosen.NodeID, Valid: chosen.NodeID != ""},
			SandboxRuntime: runtimes[chosen.TargetID],
		}); err != nil {
			return err
		}
		if op.Type != OpRebuild {
			if _, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
				TenantID: inst.TenantID, ID: inst.ID, State: string(domain.StateProvisioning),
			}); err != nil {
				return err
			}
		}
		if c.egress != nil && c.queue != nil {
			if err := c.queue.EnqueueEgressSync(ctx, tx); err != nil {
				return err
			}
		}
		_, err = q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{TenantID: op.TenantID, ID: op.ID, Phase: phaseEnsure})
		if err == nil {
			inst.TargetID = text(chosen.TargetID)
			inst.NodeID = pgtype.Text{String: chosen.NodeID, Valid: chosen.NodeID != ""}
		}
		return err
	})
	if errors.Is(err, errCancelRequested) {
		return c.cancelled(ctx, op, inst)
	}
	if errors.Is(err, errNoCustomImageSandbox) {
		return c.waitForCapacity(ctx, op, inst,
			"no available node has enough free capacity for this instance, and no available sandbox target can run its custom image (the driver does not support custom images or the image architecture differs)")
	}
	var limitsErr *domain.SandboxLimitsError
	if errors.As(err, &limitsErr) {
		return c.waitForCapacity(ctx, op, inst, "no available node has enough free capacity for this instance, and "+limitsErr.Error())
	}
	if errors.Is(err, domain.ErrNoCapacity) {
		return c.waitForCapacity(ctx, op, inst, "no available node has enough free capacity for this instance")
	}
	if errors.Is(err, errInstanceClassDeleted) {
		return c.fail(ctx, op, inst, ReasonInstanceClassDeleted,
			"the instance class "+inst.InstanceClass+" was deleted before this instance was placed on a node")
	}
	if errors.Is(err, errPoolGrantRevoked) {
		return c.fail(ctx, op, inst, ReasonPoolGrantRevoked,
			"the platform pool target holding this instance is no longer granted to this tenant; rebuild the instance to move it")
	}
	if err != nil {
		return next{}, fmt.Errorf("schedule %s: %w", inst.ID, err)
	}
	c.observePhaseCompleted(ctx, op, inst, phaseEnsure)
	return proceed, nil
}

func (c *Controller) checkPlacedStartWakeCapacity(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, imageArch string) error {
	if inst.NodeID.Valid {
		if inst.TargetID.Valid {
			if err := q.LockPoolTargets(ctx, []string{inst.TargetID.String}); err != nil {
				return err
			}
		}
		placed, err := q.GetPlacedNodeCapacity(ctx, sqlc.GetPlacedNodeCapacityParams{
			RunningStates: domain.RunningStates(), TenantID: inst.TenantID, InstanceID: inst.ID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && domain.NodeStatus(timePtr(placed.LastHeartbeatAt), timeNow()) == domain.NodeReady {
			var capacity, external nodeResources
			_ = json.Unmarshal(placed.Capacity, &capacity)
			_ = json.Unmarshal(placed.External, &external)
			members, archOK := clusterScheduleFilter(placed.Arch, placed.Cluster, imageArch)
			if !archOK {
				return domain.ErrNoCapacity
			}
			cand := domain.NodeCandidate{
				NodeID: placed.ID, TargetID: placed.TargetID, Ready: true,
				CapacityCPU: capacity.CPUMillis, CapacityMemory: capacity.MemoryBytes,
				AllocatedCPU:    placed.AllocatedCpuMillis + external.CPUMillis,
				AllocatedMemory: placed.AllocatedMemoryBytes + external.MemoryBytes,
				Members:         members,
			}
			if !cand.Fits(inst.CpuMillis, inst.MemoryBytes) {
				return domain.ErrNoCapacity
			}
		}
		return nil
	}
	if inst.TargetID.Valid {
		rows, err := q.ListSchedulableSandboxTargets(ctx, sqlc.ListSchedulableSandboxTargetsParams{
			ExcludeInstanceID: inst.ID, RunningStates: domain.RunningStates(), TenantID: inst.TenantID,
			TargetIds: []string{inst.TargetID.String},
		})
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return domain.ErrNoCapacity
		}
		row := rows[0]
		_, caps := c.scheduleSandboxTarget(inst.TenantID, row)
		if caps.Access == "" || (row.MaxConcurrency > 0 && row.Running >= int64(row.MaxConcurrency)) {
			return domain.ErrNoCapacity
		}
	}
	return nil
}

const scheduleRetryInterval = 5 * time.Second

func (c *Controller) waitForCapacity(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance, msg string) (next, error) {
	if timeNow().Sub(op.PhaseStartedAt.Time) >= c.o.ScheduleTimeout {
		return c.fail(ctx, op, inst, ReasonNoCapacity, fmt.Sprintf("%s (waited %s)", msg, c.o.ScheduleTimeout))
	}
	if op.WaitingReason != ReasonNoCapacity {
		c.o.Logger.InfoContext(ctx, "instance waiting for capacity", "instance_id", inst.ID, "operation_id", op.ID,
			"type", op.Type, "timeout", c.o.ScheduleTimeout.String())
	}
	if err := c.setWaiting(ctx, op, ReasonNoCapacity, msg); err != nil {
		return next{}, err
	}
	return waitFor(min(scheduleRetryInterval, max(c.o.ScheduleTimeout/4, c.o.PollInterval))), nil
}

func (c *Controller) setWaiting(ctx context.Context, op sqlc.Operation, reason, msg string) error {
	if op.WaitingReason == reason && op.WaitingMessage == msg {
		return nil
	}
	if r := []rune(msg); len(r) > 500 {
		msg = string(r[:500])
	}
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.SetOperationWaiting(ctx, sqlc.SetOperationWaitingParams{
			TenantID: op.TenantID, ID: op.ID, WaitingReason: reason, WaitingMessage: msg,
		})
	}); err != nil {
		return fmt.Errorf("record waiting reason of %s: %w", op.ID, err)
	}
	return nil
}

func (c *Controller) scheduleSandboxTarget(tenantID string, row sqlc.ListSchedulableSandboxTargetsRow) (sandbox.Target, provider.Capabilities) {
	target := sandbox.Target{
		ID: row.TargetID, TenantID: tenantID, Driver: row.Driver, Hosting: row.Hosting,
		ConfigurationRevision: row.ConfigurationRevision, EgressMode: row.EgressMode,
		ClusterEgress: row.EgressPolicy == domain.SandboxEgressCluster,
		Settings:      sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(row.Settings)),
		Options:       map[string]string{}, ExtraOptions: map[string]string{},
	}
	if c.o.SandboxCapabilities == nil ||
		(len(row.Options) > 0 && (json.Unmarshal(row.Options, &target.Options) != nil || target.Options == nil)) ||
		(len(row.ExtraOptions) > 0 && (json.Unmarshal(row.ExtraOptions, &target.ExtraOptions) != nil || target.ExtraOptions == nil)) {
		return sandbox.Target{}, provider.Capabilities{}
	}
	return target, c.o.SandboxCapabilities(target)
}

func (c *Controller) pickSandbox(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, targetIDs []string, imageArch string) (string, error) {
	rows, err := q.ListSchedulableSandboxTargets(ctx, sqlc.ListSchedulableSandboxTargetsParams{
		ExcludeInstanceID: inst.ID, RunningStates: domain.RunningStates(), TenantID: inst.TenantID, TargetIds: targetIDs,
	})
	if err != nil {
		return "", err
	}
	var quarantined []string
	if ps, perr := q.GetMultiCloudRolloutSettings(ctx); perr == nil {
		if len(ps.QuarantinedDrivers) > 0 {
			if uerr := json.Unmarshal(ps.QuarantinedDrivers, &quarantined); uerr != nil {
				return "", fmt.Errorf("decode quarantined_drivers: %w", uerr)
			}
		}
	} else if !errors.Is(perr, pgx.ErrNoRows) {
		return "", perr
	}
	cands := make([]domain.SandboxCandidate, 0, len(rows))
	for _, r := range rows {
		if err := domain.CheckTargetDriverAdmission(r.Driver, c.productionMode, quarantined, !c.productionMode); err != nil {
			continue
		}
		if r.Driver == domain.SandboxDriverComputeSDK {
			var extra map[string]string
			if len(r.ExtraOptions) > 0 {
				if uerr := json.Unmarshal(r.ExtraOptions, &extra); uerr != nil {
					continue
				}
			}
			if err := domain.ValidateComputeSDKSubProvider(extra["sub_provider"], c.productionMode, quarantined); err != nil {
				continue
			}
		}
		st, caps := c.scheduleSandboxTarget(inst.TenantID, r)
		if caps.Access == "" {
			continue
		}
		if inst.CustomImageID.Valid {
			if !caps.CustomImage {
				continue
			}
			if imageArch != "" && imageArch != sandbox.ImageArch {
				continue
			}
		}
		cand := domain.SandboxCandidate{TargetID: r.TargetID, Healthy: r.Healthy, MaxConcurrency: int64(r.MaxConcurrency), Running: r.Running}
		if c.o.SandboxLimits != nil {
			var check provider.SandboxCheck
			_ = json.Unmarshal(r.CheckResult, &check)
			l := c.o.SandboxLimits(st, check.Limits)
			cand.Limits = domain.SandboxLimits{MaxCPUMillis: l.MaxCPUMillis, MaxMemoryBytes: l.MaxMemoryBytes, MaxDiskBytes: l.MaxDiskBytes}
		}
		if c.o.SandboxShape != nil {
			res := provider.Resources{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
			if reason, mismatch := c.o.SandboxShape(st, res); mismatch {
				cand.ShapeMismatch = reason
			}
		}
		cands = append(cands, cand)
	}
	if len(cands) == 0 && len(rows) > 0 && inst.CustomImageID.Valid {
		return "", errNoCustomImageSandbox
	}
	return domain.PickSandboxTarget(cands, domain.SandboxSpec{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes})
}
