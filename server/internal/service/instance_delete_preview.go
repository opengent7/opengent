package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const maxDeletePreviewInstances = 100

type DeletePreviewOutcome string

const (
	DeleteOutcomeImmediatePurge    DeletePreviewOutcome = "immediate_purge"
	DeleteOutcomeGracePeriod       DeletePreviewOutcome = "grace_period"
	DeleteOutcomeRecoveryProtected DeletePreviewOutcome = "recovery_protected"
	DeleteOutcomeRecoveryBlocked   DeletePreviewOutcome = "recovery_blocked"
	DeleteOutcomeIneligible        DeletePreviewOutcome = "ineligible"
)

type InstanceDeletePreviewItem struct {
	InstanceID         string
	Name               string
	State              string
	Outcome            DeletePreviewOutcome
	DeletionGraceHours int64
}

type InstanceDeletePreview struct {
	ImmediatePurgeCount    int
	GracePeriodCount       int
	RecoveryProtectedCount int
	RecoveryBlockedCount   int
	IneligibleCount        int
	Items                  []InstanceDeletePreviewItem
}

func classifyInstanceDelete(
	state domain.InstanceState,
	admin, force bool,
	graceHours int64,
	hasRecovery bool,
	hasActiveOp bool,
) (DeletePreviewOutcome, int64) {
	action := domain.ActionDelete
	if force {
		action = domain.ActionForceDelete
	}
	if err := domain.CheckAction(state, action, admin); err != nil {
		return DeleteOutcomeIneligible, 0
	}
	if state == domain.StateArchived {
		return DeleteOutcomeImmediatePurge, 0
	}
	effectiveGrace := graceHours
	if force || state == domain.StateDeletePending {
		effectiveGrace = 0
	}
	immediate := force || state == domain.StateDeletePending || effectiveGrace <= 0
	recoveryProtected := false
	if immediate && hasRecovery {
		if state == domain.StateDeletePending {
			return DeleteOutcomeRecoveryBlocked, 0
		}
		immediate = false
		recoveryProtected = true
		effectiveGrace = max(effectiveGrace, recoveryProtectionGraceHours)
	}
	if hasActiveOp && (immediate || state != domain.StateStopped) {
		return DeleteOutcomeIneligible, 0
	}
	if recoveryProtected {
		return DeleteOutcomeRecoveryProtected, effectiveGrace
	}
	if immediate {
		return DeleteOutcomeImmediatePurge, 0
	}
	return DeleteOutcomeGracePeriod, effectiveGrace
}

func (s *InstanceService) PreviewDelete(ctx context.Context, instanceIDs []string, force bool) (*InstanceDeletePreview, error) {
	if len(instanceIDs) == 0 || len(instanceIDs) > maxDeletePreviewInstances {
		return nil, invalidArgument("instance_ids", fmt.Errorf("instance_ids must contain between 1 and %d items", maxDeletePreviewInstances))
	}
	uniqueIDs := make([]string, 0, len(instanceIDs))
	seen := make(map[string]struct{}, len(instanceIDs))
	for _, raw := range instanceIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, invalidArgument("instance_ids", errors.New("instance_ids must not contain empty strings"))
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}

	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}

	type authorizedInstance struct {
		inst       sqlc.AgentInstance
		state      domain.InstanceState
		admin      bool
		graceHours int64
	}
	out := &InstanceDeletePreview{
		Items: make([]InstanceDeletePreviewItem, 0, len(uniqueIDs)),
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListInstancesByIDs(ctx, sqlc.ListInstancesByIDsParams{TenantID: sc.TenantID, Ids: uniqueIDs})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		byID := make(map[string]sqlc.AgentInstance, len(rows))
		for _, r := range rows {
			byID[r.ID] = r
		}
		roleRows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		roles := make(map[string]string, len(roleRows))
		for _, rr := range roleRows {
			roles[rr.ProjectID] = rr.Role
		}

		authorized := make([]authorizedInstance, 0, len(rows))
		needPolicyCount := 0
		for _, id := range uniqueIDs {
			inst, ok := byID[id]
			if !ok {
				continue
			}
			admin, aerr := authz.CanInstance(p, roles[inst.ProjectID], inst.OwnerID == p.UserID)
			if aerr != nil {
				continue
			}
			state := domain.InstanceState(inst.State)
			if !force && state != domain.StateArchived && state != domain.StateDeletePending {
				needPolicyCount++
			}
			authorized = append(authorized, authorizedInstance{inst: inst, state: state, admin: admin})
		}
		if len(authorized) == 0 {
			return nil
		}

		var resolver *tenantLifecycleResolver
		if needPolicyCount > 1 {
			if resolver, err = loadTenantLifecycleResolver(ctx, q, sc.TenantID); err != nil {
				return err
			}
		}

		recoveryIDs := make([]string, 0, len(authorized))
		activeOpIDs := make([]string, 0, len(authorized))
		for i := range authorized {
			it := &authorized[i]
			if !force && it.state != domain.StateArchived && it.state != domain.StateDeletePending {
				if resolver != nil {
					policy, perr := resolver.forInstance(it.inst)
					if perr != nil {
						return perr
					}
					it.graceHours = policy.DeletionGraceHours
				} else {
					policy, perr := instanceLifecycle(ctx, q, it.inst)
					if perr != nil {
						return perr
					}
					it.graceHours = policy.DeletionGraceHours
				}
			}
			if force || it.state == domain.StateDeletePending || it.graceHours <= 0 {
				recoveryIDs = append(recoveryIDs, it.inst.ID)
			}
			if it.state != domain.StateArchived {
				activeOpIDs = append(activeOpIDs, it.inst.ID)
			}
		}

		hasRecovery := map[string]bool{}
		if len(recoveryIDs) > 0 {
			recIDs, err := q.ListInstanceRecoveriesByIDs(ctx, sqlc.ListInstanceRecoveriesByIDsParams{
				TenantID: sc.TenantID, InstanceIds: recoveryIDs,
			})
			if err != nil {
				return err
			}
			for _, id := range recIDs {
				hasRecovery[id] = true
			}
		}

		hasActiveOp := map[string]bool{}
		if len(activeOpIDs) > 0 {
			opIDs, err := q.ListActiveOperationsByIDs(ctx, sqlc.ListActiveOperationsByIDsParams{
				TenantID: sc.TenantID, InstanceIds: activeOpIDs,
			})
			if err != nil {
				return err
			}
			for _, id := range opIDs {
				hasActiveOp[id] = true
			}
		}

		for _, it := range authorized {
			outcome, effectiveGrace := classifyInstanceDelete(it.state, it.admin, force, it.graceHours, hasRecovery[it.inst.ID], hasActiveOp[it.inst.ID])
			switch outcome {
			case DeleteOutcomeImmediatePurge:
				out.ImmediatePurgeCount++
			case DeleteOutcomeGracePeriod:
				out.GracePeriodCount++
			case DeleteOutcomeRecoveryProtected:
				out.RecoveryProtectedCount++
			case DeleteOutcomeRecoveryBlocked:
				out.RecoveryBlockedCount++
			case DeleteOutcomeIneligible:
				out.IneligibleCount++
			}
			out.Items = append(out.Items, InstanceDeletePreviewItem{
				InstanceID:         it.inst.ID,
				Name:               it.inst.Name,
				State:              it.inst.State,
				Outcome:            outcome,
				DeletionGraceHours: effectiveGrace,
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
	}
	return out, nil
}
