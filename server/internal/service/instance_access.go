package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type instanceAccessRow struct {
	ID                  string
	TenantID            string
	ProjectID           string
	OwnerID             string
	State               string
	NodeID              string
	EnvironmentIDStatus string
	TenantStatus        string
	ProjectStatus       string
	MembershipStatus    string
	OwnerInProject      bool
}

type instanceAccessKind string

const (
	instanceAccessNone       instanceAccessKind = ""
	instanceAccessOwner      instanceAccessKind = "owner"
	instanceAccessShare      instanceAccessKind = "share"
	instanceAccessBreakGlass instanceAccessKind = "break_glass"
)

type instanceAccessReason string

const (
	accessReasonAllowed         instanceAccessReason = ""
	accessReasonNotFound        instanceAccessReason = "not_found"
	accessReasonTenantSuspended instanceAccessReason = "tenant_suspended"
	accessReasonProjectArchived instanceAccessReason = "project_archived"
	accessReasonOwnerRevoked    instanceAccessReason = "owner_revoked"
)

type instanceAccessDecision struct {
	Kind   instanceAccessKind
	Reason instanceAccessReason
	Grant  *sqlc.BreakGlassGrant
}

func evaluateInstanceAccess(
	ctx context.Context,
	q *sqlc.Queries,
	r instanceAccessRow,
	userID string,
	now time.Time,
	allowBreakGlass bool,
) (instanceAccessDecision, error) {
	if r.OwnerID == userID {
		switch {
		case r.TenantStatus != "active":
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonTenantSuspended}, nil
		case r.ProjectStatus != "active":
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonProjectArchived}, nil
		case r.MembershipStatus != "active" || !r.OwnerInProject:
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonOwnerRevoked}, nil
		default:
			return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonAllowed}, nil
		}
	}

	g, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
		TenantID: r.TenantID, InstanceID: r.ID, RequesterID: userID, Now: ts(now),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}, nil
	}
	if err != nil {
		return instanceAccessDecision{}, err
	}
	if g.OwnerID != r.OwnerID || g.TenantID != r.TenantID || g.ProjectID != r.ProjectID || g.InstanceID != r.ID || g.RequesterID != userID ||
		!validGrantIdentity(g) || g.Status != domain.BreakGlassActive ||
		!g.ExpiresAt.Valid || !g.ExpiresAt.Time.After(now) {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}, nil
	}

	ok, err := validateGrantGrantee(ctx, q, r.TenantID, r.ProjectID, g, userID, allowBreakGlass)
	if err != nil {
		return instanceAccessDecision{}, err
	}
	if !ok {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}, nil
	}

	kind := instanceAccessShare
	if g.Kind == domain.GrantKindBreakGlass {
		kind = instanceAccessBreakGlass
	}
	switch {
	case r.TenantStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonTenantSuspended, Grant: &g}, nil
	case r.ProjectStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonProjectArchived, Grant: &g}, nil
	case kind != instanceAccessBreakGlass && (r.MembershipStatus != "active" || !r.OwnerInProject):
		return instanceAccessDecision{Kind: kind, Reason: accessReasonOwnerRevoked, Grant: &g}, nil
	default:
		return instanceAccessDecision{Kind: kind, Reason: accessReasonAllowed, Grant: &g}, nil
	}
}

func validateGrantGrantee(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID, projectID string,
	g sqlc.BreakGlassGrant,
	userID string,
	allowBreakGlass bool,
) (bool, error) {
	if g.Kind == domain.GrantKindBreakGlass && !allowBreakGlass {
		return false, nil
	}
	m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		if g.Kind != domain.GrantKindBreakGlass {
			return false, nil
		}
		u, uerr := q.GetUser(ctx, userID)
		if errors.Is(uerr, pgx.ErrNoRows) {
			return false, nil
		}
		if uerr != nil {
			return false, uerr
		}
		return u.Status == "active" && u.IsSuperAdmin, nil
	}
	if err != nil {
		return false, err
	}
	if m.Status != "active" {
		return false, nil
	}
	if g.Kind == domain.GrantKindShare {
		_, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: tenantID, ProjectID: projectID, UserID: userID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, nil
	}
	if m.Role == authz.TenantAdmin {
		return true, nil
	}
	u, err := q.GetUser(ctx, userID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if err == nil && u.Status == "active" && u.IsSuperAdmin {
		return true, nil
	}
	role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
		TenantID: tenantID, ProjectID: g.ProjectID, UserID: userID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return role == authz.ProjectAdmin, nil
}

type TokenVerifier interface {
	Verify(token string) (*auth.Claims, error)
}

type InstanceAccessService struct {
	store  Store
	tokens TokenVerifier
	clock  clock.Clock
	waker  Waker
}

type Waker interface {
	WakeForAccess(ctx context.Context, tenantID, instanceID, userID string) error
}

func NewInstanceAccessService(s Store, tokens TokenVerifier, c clock.Clock, waker Waker) *InstanceAccessService {
	return &InstanceAccessService{store: s, tokens: tokens, clock: c, waker: waker}
}

type InstanceRoute = gateway.Route

func loadAccessDecision(ctx context.Context, q *sqlc.Queries, tenantID, instanceID, userID string, now time.Time, allowBreakGlass bool) (sqlc.GetInstanceAccessRowRow, instanceAccessDecision, error) {
	row, err := q.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		return row, instanceAccessDecision{}, notFoundOr(err, "instance")
	}
	dec, err := evaluateInstanceAccess(ctx, q, instanceAccessRow{
		ID: row.ID, TenantID: row.TenantID, ProjectID: row.ProjectID, OwnerID: row.OwnerID, State: row.State, NodeID: row.NodeID.String,
		TenantStatus: row.TenantStatus, ProjectStatus: row.ProjectStatus, MembershipStatus: row.MembershipStatus, OwnerInProject: row.OwnerInProject,
	}, userID, now, allowBreakGlass)
	return row, dec, err
}

func decisionError(dec instanceAccessDecision) error {
	switch dec.Reason {
	case accessReasonAllowed:
		if dec.Kind != instanceAccessNone {
			return nil
		}
	case accessReasonTenantSuspended:
		return errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	case accessReasonProjectArchived:
		return errs.New(errs.CodePermissionDenied, "project is archived")
	case accessReasonOwnerRevoked:
		return errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	return errs.NotFound("instance")
}

func (s *InstanceAccessService) AuthorizeToken(ctx context.Context, accessToken, instanceID string, wake bool) (InstanceRoute, error) {
	claims, err := s.tokens.Verify(accessToken)
	if err != nil {
		return InstanceRoute{}, errs.Wrap(errs.CodeUnauthenticated, "invalid access token", err)
	}
	identity := InstanceRoute{UserID: claims.Subject, SessionID: claims.SessionID}
	if claims.ExpiresAt != nil {
		identity.TokenExpires = claims.ExpiresAt.Unix()
	}
	return s.authorize(ctx, identity, instanceID, wake)
}

func (s *InstanceAccessService) AuthorizeAPIToken(ctx context.Context, token, instanceID string) (InstanceRoute, error) {
	invalid := errs.New(errs.CodeUnauthenticated, "invalid API token")
	if !strings.HasPrefix(token, APITokenPrefix) || len(token) > 256 {
		return InstanceRoute{}, invalid
	}
	row, err := s.store.Queries().GetActiveApiTokenUser(ctx, sqlc.GetActiveApiTokenUserParams{TokenHash: auth.HashToken(token), Now: ts(s.clock.Now())})
	if errors.Is(err, pgx.ErrNoRows) {
		return InstanceRoute{}, invalid
	}
	if err != nil {
		return InstanceRoute{}, fmt.Errorf("load API token: %w", err)
	}
	switch {
	case row.Status != "active":
		return InstanceRoute{}, errAccountDisabled
	case row.MustChangePassword:
		return InstanceRoute{}, errs.New(errs.CodePasswordChangeRequired, "the initial password must be changed first")
	case !slices.Contains(row.Scopes, ScopeWrite):
		return InstanceRoute{}, errs.New(errs.CodePermissionDenied, "the API token lacks the write scope").
			WithDetails(map[string]any{"scope": ScopeWrite})
	}
	return s.authorize(ctx, InstanceRoute{UserID: row.ID, APITokenID: row.TokenID, APITokenScopes: row.Scopes}, instanceID, true)
}

func (s *InstanceAccessService) AuthorizeSession(ctx context.Context, userID, sessionID, instanceID string, wake bool) (InstanceRoute, error) {
	identity := InstanceRoute{UserID: userID, SessionID: sessionID}
	if bound := gateway.RequestAccess(ctx).Binding; bound != nil {
		identity.TokenExpires = bound.TokenExpires
	}
	return s.authorize(ctx, identity, instanceID, wake)
}

func (s *InstanceAccessService) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (InstanceRoute, error) {
	identity := InstanceRoute{UserID: userID, SessionID: sessionID}
	if bound := gateway.RequestAccess(ctx).Binding; bound != nil {
		identity.APITokenID = bound.APITokenID
		identity.APITokenScopes = bound.APITokenScopes
		identity.TokenExpires = bound.TokenExpires
	}
	return s.authorize(ctx, identity, instanceID, false)
}

func checkRouteIdentity(ctx context.Context, q *sqlc.Queries, identity InstanceRoute, now time.Time) error {
	if identity.UserID == "" || (identity.TokenExpires != 0 && now.Unix() >= identity.TokenExpires) {
		return errInvalidSession
	}
	if identity.APITokenID == "" {
		if identity.SessionID == "" {
			return errInvalidSession
		}
		user, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{FamilyID: identity.SessionID, UserID: identity.UserID, Now: ts(now)})
		return validateSessionUser(user, err, identity.SessionID)
	}
	if identity.SessionID != "" || !slices.Contains(identity.APITokenScopes, ScopeWrite) {
		return errInvalidSession
	}
	user, err := q.GetUser(ctx, identity.UserID)
	if err := validateSessionUser(user, err, ""); err != nil {
		return err
	}
	tokens, err := q.ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: identity.UserID, Now: ts(now)})
	if err != nil {
		return err
	}
	for _, token := range tokens {
		if token.ID == identity.APITokenID && slices.Equal(token.Scopes, identity.APITokenScopes) {
			return nil
		}
	}
	return errInvalidSession
}

func (s *InstanceAccessService) authorize(ctx context.Context, identity InstanceRoute, instanceID string, wake bool) (InstanceRoute, error) {
	var route InstanceRoute
	var state string
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if err := checkRouteIdentity(ctx, q, identity, s.clock.Now()); err != nil {
			return err
		}
		r, err := q.GetInstanceRoute(ctx, instanceID)
		if err != nil {
			return notFoundOr(err, "instance")
		}
		state = r.State
		route, err = resolveRoute(ctx, q, r, identity, s.clock.Now())
		if err != nil {
			return err
		}
		if state == string(domain.StateFailed) {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: r.TenantID, ID: r.ID})
			if err != nil {
				return err
			}
			return wakeFailure(ctx, q, inst)
		}
		return nil
	})
	if err != nil {
		return InstanceRoute{}, err
	}
	if wake && state == string(domain.StateHibernated) && s.waker != nil {
		bound := gateway.WithBinding(ctx, route)
		if err := s.waker.WakeForAccess(bound, route.TenantID, instanceID, identity.UserID); err != nil {
			return InstanceRoute{}, err
		}
		return s.authorize(bound, identity, instanceID, false)
	}
	if err := InstanceReachable(instanceID, domain.InstanceState(state)); err != nil {
		return InstanceRoute{}, err
	}
	return route, nil
}

const (
	GatewayTicketPurposeInstance = "instance"
	GatewayTicketPurposePreview  = "preview"
)

func (s *InstanceAccessService) AuthorizeTicket(ctx context.Context, ticket, instanceID string, wake bool) (InstanceRoute, error) {
	return s.authorizeTicket(ctx, ticket, instanceID, GatewayTicketPurposeInstance, 0, wake)
}

func (s *InstanceAccessService) AuthorizePreviewTicket(ctx context.Context, ticket, instanceID string, port int, wake bool) (InstanceRoute, error) {
	if port < 1024 || port > 65535 {
		return InstanceRoute{}, errs.New(errs.CodeUnauthenticated, "invalid or expired gateway ticket")
	}
	return s.authorizeTicket(ctx, ticket, instanceID, GatewayTicketPurposePreview, int32(port), wake)
}

func (s *InstanceAccessService) authorizeTicket(ctx context.Context, ticket, instanceID, purpose string, port int32, wake bool) (InstanceRoute, error) {
	invalid := errs.New(errs.CodeUnauthenticated, "invalid or expired gateway ticket")
	if !strings.HasPrefix(ticket, GatewayTicketPrefix) || len(ticket) > 128 {
		return InstanceRoute{}, invalid
	}
	var (
		target sqlc.GetInstanceRouteRow
		t      sqlc.ConsumeGatewayTicketRow
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		target, err = q.GetInstanceRoute(ctx, instanceID)
		if err != nil {
			return err
		}
		t, err = q.ConsumeGatewayTicket(ctx, sqlc.ConsumeGatewayTicketParams{
			TenantID: target.TenantID, InstanceID: instanceID, TokenHash: auth.HashToken(ticket),
			Purpose: purpose, Port: port, Now: ts(s.clock.Now()),
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return InstanceRoute{}, invalid
	}
	if err != nil {
		return InstanceRoute{}, fmt.Errorf("consume gateway ticket: %w", err)
	}
	// external: The atomic ticket update has committed, so authorization must use a fresh route and clock reading.
	if t.InstanceID != instanceID || t.Purpose != purpose || t.Port != port || !t.ExpiresAt.Valid || !s.clock.Now().Before(t.ExpiresAt.Time) ||
		!t.RunOpID.Valid || !t.RuntimeID.Valid || t.RuntimeID.String == "" || !t.MutationSeq.Valid || !t.PolicyGeneration.Valid ||
		!t.AccessKind.Valid || !t.ClientVersionState.Valid || len(t.AccessScopes) == 0 || t.GrantID.Valid != (t.AccessKind.String != "owner") ||
		(t.GrantID.Valid && t.GrantID.String == "") || (purpose == GatewayTicketPurposePreview && t.AccessKind.String != "owner") {
		return InstanceRoute{}, invalid
	}
	version, err := domain.DecodeClientVersionEvidence(t.ClientVersionState.String, t.ClientVersionParts)
	if err != nil {
		return InstanceRoute{}, invalid
	}
	bound := InstanceRoute{
		InstanceID: instanceID, TenantID: target.TenantID, UserID: t.UserID, SessionID: t.SessionID,
		AccessKind: t.AccessKind.String, Grant: t.GrantID.Valid, GrantID: t.GrantID.String, AllowedScopes: t.AccessScopes, Version: version,
		Run: gateway.RunGeneration{OperationID: t.RunOpID.String, RuntimeID: t.RuntimeID.String, MutationSeq: t.MutationSeq.Int64, PolicyGeneration: t.PolicyGeneration.Int64},
	}
	return s.AuthorizeSession(gateway.WithBinding(ctx, bound), t.UserID, t.SessionID, instanceID, wake)
}

func validateSessionUser(user sqlc.User, err error, sessionID string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errInvalidSession
	}
	if err != nil {
		return fmt.Errorf("load session %s: %w", sessionID, err)
	}
	if user.Status != "active" {
		return errAccountDisabled
	}
	if user.MustChangePassword {
		return errs.New(errs.CodePasswordChangeRequired, "the initial password must be changed first")
	}
	return nil
}

func resolveRoute(ctx context.Context, q *sqlc.Queries, r sqlc.GetInstanceRouteRow, identity InstanceRoute, now time.Time) (InstanceRoute, error) {
	dec, err := evaluateInstanceAccess(ctx, q, instanceAccessRow{
		ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, OwnerID: r.OwnerID, State: r.State, NodeID: r.NodeID.String,
		TenantStatus: r.TenantStatus, ProjectStatus: r.ProjectStatus, MembershipStatus: r.MembershipStatus, OwnerInProject: r.OwnerInProject,
	}, identity.UserID, now, true)
	if err != nil {
		return InstanceRoute{}, err
	}
	if err := decisionError(dec); err != nil {
		return InstanceRoute{}, err
	}
	route := identity
	route.InstanceID, route.TenantID, route.NodeID = r.ID, r.TenantID, r.NodeID.String
	route.AccessKind = string(dec.Kind)
	route.AllowedScopes = accessScopesForDecision(dec)
	route.Grant = dec.Grant != nil
	if route.Grant {
		route.GrantID = dec.Grant.ID
		route.SessionLabel = grantLabel(*dec.Grant)
	}
	req := gateway.RequestAccess(ctx)
	if route.Grant && (req.PreviewPort != 0 || req.MCP || route.APITokenID != "") {
		return InstanceRoute{}, errs.NotFound("instance")
	}
	route.RequestVersion = clientVersionEvidenceFromContext(ctx)
	route.Version = route.RequestVersion
	if req.Binding != nil {
		if !route.SameAccess(*req.Binding) {
			return InstanceRoute{}, errs.New(errs.CodeUnauthenticated, "gateway authorization changed")
		}
		route.Version = req.Binding.Version
	}
	if req.MCP || route.APITokenID != "" {
		allowed, err := tenantAllowsMCP(ctx, q, r.TenantID)
		if err != nil {
			return InstanceRoute{}, err
		}
		if !allowed {
			return InstanceRoute{}, errs.NotFound("endpoint")
		}
	}
	inst := sqlc.AgentInstance{ID: r.ID, TenantID: r.TenantID, RuntimeVersionID: r.RuntimeVersionID, SandboxRuntimeVersionID: r.SandboxRuntimeVersionID, PolicyRemotePending: r.PolicyRemotePending}
	if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
		return InstanceRoute{}, err
	}
	route.Run = gateway.RunGeneration{
		OperationID: r.RuntimeRunOpID.String, RuntimeID: effectiveInstanceRuntimeVersionID(inst),
		MutationSeq: r.RuntimeVersionMutationSeq, PolicyGeneration: r.PolicyGeneration,
	}
	if req.Binding != nil && req.Binding.Run != route.Run {
		return InstanceRoute{}, errs.New(errs.CodeUnauthenticated, "instance generation changed, request a new authorization")
	}
	return route, nil
}

func withWakeGrant(ctx context.Context, g sqlc.BreakGlassGrant, inst sqlc.AgentInstance) context.Context {
	id, _ := auth.FromContext(ctx)
	return gateway.WithBinding(ctx, InstanceRoute{
		InstanceID: g.InstanceID, TenantID: g.TenantID, UserID: id.UserID, SessionID: id.SessionID,
		Run: instanceRunGeneration(inst), AccessKind: g.Kind, Grant: true, GrantID: g.ID, AllowedScopes: domain.BreakGlassScopes(g.IncludeFilesystem), Version: clientVersionEvidenceFromContext(ctx),
	})
}

// external: Revalidate under the wake transaction lock because login or grant state may change while waiting.
func recheckAccessWake(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, userID string, now time.Time) error {
	id, _ := auth.FromContext(ctx)
	identity := InstanceRoute{UserID: userID, SessionID: id.SessionID}
	if bound := gateway.RequestAccess(ctx).Binding; bound != nil {
		identity.SessionID = bound.SessionID
		identity.APITokenID = bound.APITokenID
		identity.APITokenScopes = bound.APITokenScopes
		identity.TokenExpires = bound.TokenExpires
	} else if inst.OwnerID != userID || id.UserID != userID {
		return errs.NotFound("instance")
	}
	if err := checkRouteIdentity(ctx, q, identity, now); err != nil {
		return err
	}
	row, err := q.GetInstanceRoute(ctx, inst.ID)
	if err != nil {
		return notFoundOr(err, "instance")
	}
	_, err = resolveRoute(ctx, q, row, identity, now)
	return err
}

func (s *InstanceAccessService) activeBreakGlass(ctx context.Context, tenantID, instanceID, ownerID, userID string) (bool, string, error) {
	var (
		ok   bool
		kind string
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		g, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
			TenantID: tenantID, InstanceID: instanceID, RequesterID: userID, Now: ts(s.clock.Now()),
		})
		if err != nil {
			return err
		}
		if g.OwnerID != ownerID {
			return nil
		}
		kind = g.Kind
		ok, err = validateGrantGrantee(ctx, q, tenantID, g.ProjectID, g, userID, true)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	if !ok {
		return false, "", nil
	}
	return true, kind, nil
}

func InstanceReachable(instanceID string, state domain.InstanceState) error {
	details := map[string]any{"instance_id": instanceID, "state": string(state)}
	switch state {
	case domain.StateRunning:
		return nil
	case domain.StatePending, domain.StateProvisioning, domain.StateStarting, domain.StateWaking,
		domain.StateRestarting:
		return errs.New(errs.CodeInstanceWaking, "the instance is starting").WithDetails(details)
	case domain.StateStopped, domain.StateStopping:
		return errs.New(errs.CodeInstanceStopped, "the instance is stopped").WithDetails(details)
	case domain.StateHibernated, domain.StateHibernating:
		return errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").WithDetails(details)
	}
	return errs.New(errs.CodeInstanceUnavailable, "the instance is not available").WithDetails(details)
}

func (s *InstanceAccessService) TouchActivity(ctx context.Context, tenantID, instanceID string) error {
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.TouchInstanceActivity(ctx, sqlc.TouchInstanceActivityParams{TenantID: tenantID, ID: instanceID, At: ts(s.clock.Now())})
	})
	if err != nil {
		return fmt.Errorf("touch instance %s: %w", instanceID, err)
	}
	return nil
}
