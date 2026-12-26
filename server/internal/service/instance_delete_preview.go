package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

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

func mergePreviewLifecycleRows(rows []sqlc.LifecyclePolicy) (domain.Lifecycle, error) {
	byLevel := map[domain.PolicyLevel]sqlc.LifecyclePolicy{}
	for _, r := range rows {
		if r.ScopeID != "" {
			byLevel[domain.PolicyLevel(r.Level)] = r
		}
	}
	var layers []domain.PolicyLayer
	for _, lv := range domain.PolicyLevels {
		r, ok := byLevel[lv]
		if !ok {
			continue
		}
		st, err := domain.ParseLifecycleSettings(r.Settings)
		if err != nil {
			return domain.Lifecycle{}, fmt.Errorf("policy %s: %w", r.ID, err)
		}
		layers = append(layers, domain.PolicyLayer{Level: lv, Settings: st, Bounded: r.Bounded})
	}
	return domain.MergeLifecycle(layers), nil
}

type deletePreviewAuthorizedInstance struct {
	inst       sqlc.AgentInstance
	state      domain.InstanceState
	admin      bool
	graceHours int64
}

func filterDeletePreviewAuthorized(
	uniqueIDs []string,
	rows []sqlc.AgentInstance,
	roleRows []sqlc.ListProjectRolesOfUserRow,
	p authz.Principal,
	force bool,
) ([]deletePreviewAuthorizedInstance, int, int) {
	byID := make(map[string]sqlc.AgentInstance, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	roles := make(map[string]string, len(roleRows))
	for _, rr := range roleRows {
		roles[rr.ProjectID] = rr.Role
	}

	authorized := make([]deletePreviewAuthorizedInstance, 0, len(rows))
	needPolicyCount := 0
	singlePolicyIdx := -1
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
			singlePolicyIdx = len(authorized)
		}
		authorized = append(authorized, deletePreviewAuthorizedInstance{inst: inst, state: state, admin: admin})
	}
	return authorized, needPolicyCount, singlePolicyIdx
}

func collectDeletePreviewLookupIDs(authorized []deletePreviewAuthorizedInstance, force bool) (recoveryIDs, activeOpIDs []string) {
	recoveryIDs = make([]string, 0, len(authorized))
	activeOpIDs = make([]string, 0, len(authorized))
	for i := range authorized {
		it := &authorized[i]
		if force || it.state == domain.StateDeletePending || it.graceHours <= 0 {
			recoveryIDs = append(recoveryIDs, it.inst.ID)
		}
		if it.state != domain.StateArchived {
			activeOpIDs = append(activeOpIDs, it.inst.ID)
		}
	}
	return recoveryIDs, activeOpIDs
}

func populateDeletePreview(
	out *InstanceDeletePreview,
	authorized []deletePreviewAuthorizedInstance,
	force bool,
	recIDs []string,
	opIDs []string,
) {
	hasRecovery := make(map[string]bool, len(recIDs))
	for _, id := range recIDs {
		hasRecovery[id] = true
	}
	hasActiveOp := make(map[string]bool, len(opIDs))
	for _, id := range opIDs {
		hasActiveOp[id] = true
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
}

func (s *InstanceService) previewDeleteWithScope(
	ctx context.Context,
	scope store.Scope,
	p authz.Principal,
	uniqueIDs []string,
	force bool,
) (*InstanceDeletePreview, error) {
	out := &InstanceDeletePreview{
		Items: make([]InstanceDeletePreviewItem, 0, len(uniqueIDs)),
	}
	err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		rows, err := q.ListInstancesByIDs(ctx, sqlc.ListInstancesByIDsParams{TenantID: scope.TenantID, Ids: uniqueIDs})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		roleRows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: scope.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		authorized, needPolicyCount, _ := filterDeletePreviewAuthorized(uniqueIDs, rows, roleRows, p, force)
		if len(authorized) == 0 {
			return nil
		}

		var resolver *tenantLifecycleResolver
		if !force && needPolicyCount > 1 {
			if resolver, err = loadTenantLifecycleResolver(ctx, q, scope.TenantID); err != nil {
				return err
			}
		}
		for i := range authorized {
			it := &authorized[i]
			if !force && it.state != domain.StateArchived && it.state != domain.StateDeletePending {
				var (
					policy domain.Lifecycle
					perr   error
				)
				if resolver != nil {
					policy, perr = resolver.forInstance(it.inst)
				} else {
					policy, perr = instanceLifecycle(ctx, q, it.inst)
				}
				if perr != nil {
					return perr
				}
				it.graceHours = policy.DeletionGraceHours
			}
		}

		recoveryIDs, activeOpIDs := collectDeletePreviewLookupIDs(authorized, force)
		var recIDs []string
		if len(recoveryIDs) > 0 {
			recIDs, err = q.ListInstanceRecoveriesByIDs(ctx, sqlc.ListInstanceRecoveriesByIDsParams{
				TenantID: scope.TenantID, InstanceIds: recoveryIDs,
			})
			if err != nil {
				return err
			}
		}
		var opIDs []string
		if len(activeOpIDs) > 0 {
			opIDs, err = q.ListActiveOperationsByIDs(ctx, sqlc.ListActiveOperationsByIDsParams{
				TenantID: scope.TenantID, InstanceIds: activeOpIDs,
			})
			if err != nil {
				return err
			}
		}

		populateDeletePreview(out, authorized, force, recIDs, opIDs)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
	}
	return out, nil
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
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	if b, ok := s.store.(scopeReadBatcher); !ok || b == nil {
		return s.previewDeleteWithScope(ctx, scope, p, uniqueIDs, force)
	}

	out := &InstanceDeletePreview{
		Items: make([]InstanceDeletePreviewItem, 0, len(uniqueIDs)),
	}

	var rows []sqlc.AgentInstance
	err = withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
		r, err := q.ListInstancesByIDs(ctx, sqlc.ListInstancesByIDsParams{TenantID: sc.TenantID, Ids: uniqueIDs})
		if err != nil {
			return err
		}
		rows = r
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
	}
	if len(rows) == 0 {
		return out, nil
	}

	var roleRows []sqlc.ListProjectRolesOfUserRow
	err = withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
		r, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		roleRows = r
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
	}

	authorized, needPolicyCount, singlePolicyIdx := filterDeletePreviewAuthorized(uniqueIDs, rows, roleRows, p, force)
	if len(authorized) == 0 {
		return out, nil
	}

	if !force && needPolicyCount > 0 {
		if needPolicyCount == 1 {
			it := &authorized[singlePolicyIdx]
			ref := PolicyRef{
				ProjectID:  it.inst.ProjectID,
				InstanceID: it.inst.ID,
				TargetID:   it.inst.TargetID.String,
			}
			err = withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
				c, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{
					TenantID: it.inst.TenantID, Key: it.inst.InstanceClass,
				})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return nil
					}
					return err
				}
				ref.ClassID = c.ID
				return nil
			})
			if err != nil {
				return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
			}

			var policyRows []sqlc.LifecyclePolicy
			err = withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
				r, err := q.ListLifecyclePolicyLayers(ctx, sqlc.ListLifecyclePolicyLayersParams{
					TenantID:   it.inst.TenantID,
					ProjectID:  ref.ProjectID,
					TargetID:   ref.TargetID,
					ClassID:    ref.ClassID,
					InstanceID: ref.InstanceID,
				})
				if err != nil {
					return fmt.Errorf("load lifecycle policies: %w", err)
				}
				policyRows = r
				return nil
			})
			if err != nil {
				return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
			}
			policy, perr := mergePreviewLifecycleRows(policyRows)
			if perr != nil {
				return nil, fmt.Errorf("preview delete instances: %w", instanceErr(perr))
			}
			it.graceHours = policy.DeletionGraceHours
		} else {
			var (
				classes  []sqlc.InstanceClass
				policies []sqlc.LifecyclePolicy
			)
			err = withScopeReadBatch(ctx, s.store, scope,
				func(q *sqlc.Queries) error {
					r, err := q.ListInstanceClasses(ctx, sc.TenantID)
					if err != nil {
						return fmt.Errorf("list instance classes: %w", err)
					}
					classes = r
					return nil
				},
				func(q *sqlc.Queries) error {
					r, err := q.ListLifecyclePolicies(ctx, sqlc.ListLifecyclePoliciesParams{TenantID: sc.TenantID})
					if err != nil {
						return fmt.Errorf("load lifecycle policies: %w", err)
					}
					policies = r
					return nil
				},
			)
			if err != nil {
				return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
			}
			resolver := newTenantLifecycleResolver(classes, policies)
			for i := range authorized {
				it := &authorized[i]
				if !force && it.state != domain.StateArchived && it.state != domain.StateDeletePending {
					policy, perr := resolver.forInstance(it.inst)
					if perr != nil {
						return nil, fmt.Errorf("preview delete instances: %w", instanceErr(perr))
					}
					it.graceHours = policy.DeletionGraceHours
				}
			}
		}
	}

	recoveryIDs, activeOpIDs := collectDeletePreviewLookupIDs(authorized, force)
	var (
		recIDs []string
		opIDs  []string
	)
	if len(recoveryIDs) > 0 || len(activeOpIDs) > 0 {
		steps := make([]func(q *sqlc.Queries) error, 0, 2)
		if len(recoveryIDs) > 0 {
			steps = append(steps, func(q *sqlc.Queries) error {
				r, err := q.ListInstanceRecoveriesByIDs(ctx, sqlc.ListInstanceRecoveriesByIDsParams{
					TenantID: sc.TenantID, InstanceIds: recoveryIDs,
				})
				if err != nil {
					return err
				}
				recIDs = r
				return nil
			})
		}
		if len(activeOpIDs) > 0 {
			steps = append(steps, func(q *sqlc.Queries) error {
				r, err := q.ListActiveOperationsByIDs(ctx, sqlc.ListActiveOperationsByIDsParams{
					TenantID: sc.TenantID, InstanceIds: activeOpIDs,
				})
				if err != nil {
					return err
				}
				opIDs = r
				return nil
			})
		}
		if err := withScopeReadBatch(ctx, s.store, scope, steps...); err != nil {
			return nil, fmt.Errorf("preview delete instances: %w", instanceErr(err))
		}
	}

	populateDeletePreview(out, authorized, force, recIDs, opIDs)
	return out, nil
}
