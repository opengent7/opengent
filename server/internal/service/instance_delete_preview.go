package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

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

// classifyInstanceDelete mirrors InstanceService.delete without mutating state so UI bulk-delete
// previews strictly match actual deletion behavior across grace policies and D-068 recovery guards.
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
	// 实际删除进入 lifecycle.Begin（立即清除或非 stopped 软删）时会受 operations_one_active 唯一索引限制返回 ErrOperationInProgress。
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

// PreviewDelete evaluates per-instance delete impact (immediate purge vs grace period vs D-068
// recovery protection vs ineligible) without mutating any instance or enqueuing jobs.
// Invisible or cross-tenant IDs are silently skipped to avoid disclosing existence.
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

	out := &InstanceDeletePreview{
		Items: make([]InstanceDeletePreviewItem, 0, len(uniqueIDs)),
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		for _, id := range uniqueIDs {
			inst, gerr := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: id})
			if errors.Is(gerr, pgx.ErrNoRows) {
				continue
			}
			if gerr != nil {
				return gerr
			}
			admin, aerr := instanceAccess(ctx, q, inst, p)
			if aerr != nil {
				continue
			}

			state := domain.InstanceState(inst.State)
			var graceHours int64
			if !force && state != domain.StateArchived && state != domain.StateDeletePending {
				policy, perr := instanceLifecycle(ctx, q, inst)
				if perr != nil {
					return perr
				}
				graceHours = policy.DeletionGraceHours
			}

			hasRecovery := false
			if force || state == domain.StateDeletePending || graceHours <= 0 {
				if _, rerr := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{
					TenantID: inst.TenantID, InstanceID: inst.ID,
				}); rerr == nil {
					hasRecovery = true
				} else if !errors.Is(rerr, pgx.ErrNoRows) {
					return rerr
				}
			}

			hasActiveOp := false
			if state != domain.StateArchived {
				if _, oerr := q.GetActiveOperation(ctx, sqlc.GetActiveOperationParams{
					TenantID: inst.TenantID, InstanceID: inst.ID,
				}); oerr == nil {
					hasActiveOp = true
				} else if !errors.Is(oerr, pgx.ErrNoRows) {
					return oerr
				}
			}

			outcome, effectiveGrace := classifyInstanceDelete(state, admin, force, graceHours, hasRecovery, hasActiveOp)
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
				InstanceID:         inst.ID,
				Name:               inst.Name,
				State:              inst.State,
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
