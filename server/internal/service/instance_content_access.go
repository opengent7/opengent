package service

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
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

type expectedContentAccessRawKey struct{}

func WithExpectedContentAccessRaw(ctx context.Context, raw string) context.Context {
	return context.WithValue(ctx, expectedContentAccessRawKey{}, raw)
}

func parseExpectedContentAccess(ctx context.Context) (string, error) {
	invalid := errs.New(errs.CodeInvalidArgument, "invalid expected_access")
	raw, ok := ctx.Value(expectedContentAccessRawKey{}).(string)
	if !ok || raw == "" {
		return "", nil
	}
	query, err := url.ParseQuery(raw)
	if err != nil || len(query) > 1 {
		return "", invalid
	}
	for _, part := range strings.Split(raw, "&") {
		key, _, has := strings.Cut(part, "=")
		if !has || key != "expected_access" {
			return "", invalid
		}
	}
	values, present := query["expected_access"]
	if !present {
		return "", nil
	}
	if len(values) != 1 {
		return "", invalid
	}
	if values[0] == "owner" {
		return "owner", nil
	}
	id, valid := strings.CutPrefix(values[0], "share/")
	if !valid || !ids.Valid(ids.BreakGlassGrant, id) || strings.ToLower(id) != id {
		return "", invalid
	}
	return values[0], nil
}

func (s *InstanceService) GetContentAccess(ctx context.Context, instanceID string, gate EnvironmentGate) (*InstanceContentAccess, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	expected, err := parseExpectedContentAccess(ctx)
	if err != nil {
		return nil, err
	}
	var (
		row sqlc.GetInstanceAccessRowRow
		dec instanceAccessDecision
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		row, dec, err = loadAccessDecision(ctx, q, sc.TenantID, instanceID, p.UserID, s.clock.Now(), false)
		if err != nil {
			return err
		}
		if dec.Reason == accessReasonTenantSuspended {
			return errs.New(errs.CodeTenantSuspended, "tenant is suspended")
		}
		if dec.Reason != accessReasonAllowed || (dec.Kind != instanceAccessOwner && dec.Kind != instanceAccessShare) {
			return errs.NotFound("instance")
		}
		state := domain.InstanceState(row.State)
		if state == domain.StateDeletePending || state == domain.StateDeleting || state == domain.StatePurged {
			return errs.NotFound("instance")
		}
		actual := string(dec.Kind)
		if dec.Grant != nil {
			actual += "/" + dec.Grant.ID
		}
		if expected != "" && expected != actual {
			return errs.NotFound("instance")
		}
		return checkClientVersionForInstance(ctx, q, sqlc.AgentInstance{
			ID: row.ID, TenantID: row.TenantID, RuntimeVersionID: row.RuntimeVersionID,
			SandboxRuntimeVersionID: row.SandboxRuntimeVersionID, PolicyRemotePending: row.PolicyRemotePending,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("content access for %s: %w", instanceID, err)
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
