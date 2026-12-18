package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type InstanceContentAccess struct {
	Access    string
	Scopes    []string
	ExpiresAt *time.Time
	GrantID   string
	Instance  InstanceContentAccessInstance
}

type InstanceContentAccessInstance struct {
	State                string
	EnvironmentID        string
	EnvironmentURL       string
	EnvironmentIDStatus  string
	EnvironmentIDPending bool
}

func (s *InstanceService) GetContentAccess(ctx context.Context, instanceID string, gate EnvironmentGate) (*InstanceContentAccess, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var (
		row sqlc.GetInstanceAccessRowRow
		dec instanceAccessDecision
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		row, err = q.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("instance")
			}
			return err
		}
		accessRow := instanceAccessRow{
			ID: row.ID, TenantID: row.TenantID, ProjectID: row.ProjectID, OwnerID: row.OwnerID,
			State: row.State, NodeID: row.NodeID.String, EnvironmentIDStatus: row.EnvironmentIDStatus,
			TenantStatus: row.TenantStatus, ProjectStatus: row.ProjectStatus,
			MembershipStatus: row.MembershipStatus, OwnerInProject: row.OwnerInProject,
		}
		dec, err = evaluateInstanceAccess(ctx, q, accessRow, p.UserID, s.clock.Now(), false)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("content access for %s: %w", instanceID, err)
	}
	if dec.Reason == accessReasonTenantSuspended {
		return nil, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	}
	if dec.Reason != accessReasonAllowed || (dec.Kind != instanceAccessOwner && dec.Kind != instanceAccessShare) {
		return nil, errs.NotFound("instance")
	}
	state := domain.InstanceState(row.State)
	if state == domain.StateDeletePending || state == domain.StateDeleting || state == domain.StatePurged {
		return nil, errs.NotFound("instance")
	}
	status, pending := domain.EnvironmentIDStatusFor(gate.rollout, row.EnvironmentIDStatus)
	inst := InstanceContentAccessInstance{
		State:                row.State,
		EnvironmentID:        envid.ForInstance(row.ID),
		EnvironmentIDStatus:  status,
		EnvironmentIDPending: pending,
	}
	if gate.url != nil {
		inst.EnvironmentURL = gate.url(row.ID)
	}
	out := &InstanceContentAccess{Instance: inst}
	if dec.Kind == instanceAccessOwner {
		out.Access = string(instanceAccessOwner)
		out.Scopes = slices.Clone(oginit.MemberScopes)
		return out, nil
	}
	out.Access = string(instanceAccessShare)
	out.Scopes = domain.BreakGlassScopes(dec.Grant.IncludeFilesystem)
	out.GrantID = dec.Grant.ID
	if dec.Grant.ExpiresAt.Valid {
		exp := dec.Grant.ExpiresAt.Time.UTC()
		out.ExpiresAt = &exp
	}
	return out, nil
}
