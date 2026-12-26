package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
	values := query["expected_access"]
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

func evaluateContentAccessDecision(row sqlc.GetInstanceAccessRowRow, kind instanceAccessKind, grant *sqlc.BreakGlassGrant) instanceAccessDecision {
	switch {
	case row.TenantStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonTenantSuspended, Grant: grant}
	case row.ProjectStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonProjectArchived, Grant: grant}
	case row.MembershipStatus != "active" || !row.OwnerInProject:
		return instanceAccessDecision{Kind: kind, Reason: accessReasonOwnerRevoked, Grant: grant}
	default:
		return instanceAccessDecision{Kind: kind, Reason: accessReasonAllowed, Grant: grant}
	}
}

func checkContentAccessRow(row sqlc.GetInstanceAccessRowRow, dec instanceAccessDecision, expected string) error {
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
	return nil
}

func checkRawRemotePolicy(remotePending bool, platRaw []byte, platErr error, tenRaw []byte, tenErr error) error {
	if remotePending {
		return t3PolicyBlocked("policy_generation_pending", nil)
	}
	if platErr != nil {
		return platErr
	}
	plat, err := domain.ParsePlatformT3Policy(platRaw)
	if err != nil {
		return err
	}
	if tenErr != nil {
		return notFoundOr(tenErr, "tenant")
	}
	ten, err := domain.ParseTenantT3Policy(tenRaw)
	if err != nil {
		return notFoundOr(err, "tenant")
	}
	return checkEffectiveRemotePolicy(domain.ResolveEffectiveT3Policy(plat, ten))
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
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	var (
		row       sqlc.GetInstanceAccessRowRow
		rowLoaded bool
		dec       instanceAccessDecision
		plat      domain.PlatformT3Policy
		platRaw   []byte
		platErr   error
		tenRaw    []byte
		tenErr    error
	)
	err = withScopeReadBatch(ctx, s.store, scope,
		func(q *sqlc.Queries) error {
			r, err := q.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: sc.TenantID, ID: instanceID})
			if err != nil {
				return notFoundOr(err, "instance")
			}
			row = r
			rowLoaded = true
			if row.OwnerID != p.UserID {
				return nil
			}
			dec = evaluateContentAccessDecision(row, instanceAccessOwner, nil)
			if err := checkContentAccessRow(row, dec, expected); err != nil {
				return err
			}
			if row.PolicyRemotePending {
				return t3PolicyBlocked("policy_generation_pending", nil)
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetPlatformT3Policy(ctx)
			if !rowLoaded {
				return err
			}
			platRaw, platErr = raw, err
			if row.OwnerID != p.UserID {
				return nil
			}
			if err != nil {
				return err
			}
			plat, err = domain.ParsePlatformT3Policy(raw)
			return err
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetTenantT3Policy(ctx, sc.TenantID)
			if !rowLoaded {
				return err
			}
			tenRaw, tenErr = raw, err
			if row.OwnerID != p.UserID {
				return nil
			}
			if err != nil {
				return notFoundOr(err, "tenant")
			}
			ten, err := domain.ParseTenantT3Policy(raw)
			if err != nil {
				return notFoundOr(err, "tenant")
			}
			return checkEffectiveRemotePolicy(domain.ResolveEffectiveT3Policy(plat, ten))
		},
	)
	nonOwnerPolicyRollback := rowLoaded && row.OwnerID != p.UserID && errors.Is(err, pgx.ErrTxCommitRollback) && (platErr != nil || tenErr != nil)
	if err != nil && !nonOwnerPolicyRollback {
		return nil, fmt.Errorf("content access for %s: %w", instanceID, err)
	}

	instRef := sqlc.AgentInstance{
		ID: row.ID, TenantID: row.TenantID, RuntimeVersionID: row.RuntimeVersionID,
		SandboxRuntimeVersionID: row.SandboxRuntimeVersionID, PolicyRemotePending: row.PolicyRemotePending,
	}
	original, current, needRuntimeVersion, versionPreErr := prepareClientVersionEvidence(ctx)

	if row.OwnerID == p.UserID {
		if versionPreErr != nil {
			return nil, fmt.Errorf("content access for %s: %w", instanceID, versionPreErr)
		}
		if needRuntimeVersion {
			rtID := effectiveInstanceRuntimeVersionID(instRef)
			err = withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
				rv, err := q.GetRuntimeVersionByID(ctx, rtID)
				if err != nil {
					return fmt.Errorf("load runtime %s for client version check: %w", rtID, err)
				}
				return verifyClientVersionMinimum(rv.MinClientVersion, original, current)
			})
			if err != nil {
				return nil, fmt.Errorf("content access for %s: %w", instanceID, err)
			}
		}
	} else {
		now := s.clock.Now()
		rtID := effectiveInstanceRuntimeVersionID(instRef)
		remotePolicyErr := checkRawRemotePolicy(row.PolicyRemotePending, platRaw, platErr, tenRaw, tenErr)
		state := domain.InstanceState(row.State)
		canReachRuntimeCheck := needRuntimeVersion && versionPreErr == nil && remotePolicyErr == nil &&
			row.TenantStatus == "active" && row.ProjectStatus == "active" &&
			row.MembershipStatus == "active" && row.OwnerInProject &&
			state != domain.StateDeletePending && state != domain.StateDeleting && state != domain.StatePurged &&
			(expected == "" || strings.HasPrefix(expected, string(instanceAccessShare)+"/"))

		var grant sqlc.BreakGlassGrant
		steps := make([]func(q *sqlc.Queries) error, 0, 4)
		steps = append(steps,
			func(q *sqlc.Queries) error {
				g, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
					TenantID: row.TenantID, InstanceID: row.ID, RequesterID: p.UserID, Now: ts(now),
				})
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("instance")
				}
				if err != nil {
					return err
				}
				if g.OwnerID != row.OwnerID || g.TenantID != row.TenantID || g.ProjectID != row.ProjectID || g.InstanceID != row.ID || g.RequesterID != p.UserID ||
					!validGrantIdentity(g) || g.Status != domain.BreakGlassActive ||
					!g.ExpiresAt.Valid || !g.ExpiresAt.Time.After(now) ||
					g.Kind == domain.GrantKindBreakGlass {
					return errs.NotFound("instance")
				}
				grant = g
				return nil
			},
			func(q *sqlc.Queries) error {
				m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: row.TenantID, UserID: p.UserID})
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("instance")
				}
				if err != nil {
					return err
				}
				if m.Status != "active" {
					return errs.NotFound("instance")
				}
				return nil
			},
			func(q *sqlc.Queries) error {
				_, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: row.TenantID, ProjectID: row.ProjectID, UserID: p.UserID,
				})
				if errors.Is(err, pgx.ErrNoRows) {
					return errs.NotFound("instance")
				}
				if err != nil {
					return err
				}
				grantCopy := grant
				dec = evaluateContentAccessDecision(row, instanceAccessShare, &grantCopy)
				if err := checkContentAccessRow(row, dec, expected); err != nil {
					return err
				}
				if remotePolicyErr != nil {
					return remotePolicyErr
				}
				return versionPreErr
			},
		)
		if canReachRuntimeCheck {
			steps = append(steps, func(q *sqlc.Queries) error {
				rv, err := q.GetRuntimeVersionByID(ctx, rtID)
				if err != nil {
					return fmt.Errorf("load runtime %s for client version check: %w", rtID, err)
				}
				return verifyClientVersionMinimum(rv.MinClientVersion, original, current)
			})
		}
		if err := withScopeReadBatch(ctx, s.store, scope, steps...); err != nil {
			return nil, fmt.Errorf("content access for %s: %w", instanceID, err)
		}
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
