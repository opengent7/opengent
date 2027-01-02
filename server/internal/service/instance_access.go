package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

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
	ID               string
	TenantID         string
	ProjectID        string
	OwnerID          string
	TenantStatus     string
	ProjectStatus    string
	MembershipStatus string
	OwnerInProject   bool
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

func evaluateOwnerAccess(r instanceAccessRow) instanceAccessDecision {
	switch {
	case r.TenantStatus != "active":
		return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonTenantSuspended}
	case r.ProjectStatus != "active":
		return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonProjectArchived}
	case r.MembershipStatus != "active" || !r.OwnerInProject:
		return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonOwnerRevoked}
	default:
		return instanceAccessDecision{Kind: instanceAccessOwner, Reason: accessReasonAllowed}
	}
}

func evaluateInstanceAccessWithGrant(
	ctx context.Context,
	q *sqlc.Queries,
	r instanceAccessRow,
	userID string,
	now time.Time,
	allowBreakGlass bool,
	g sqlc.BreakGlassGrant,
	err error,
) (instanceAccessDecision, error) {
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

func evaluateInstanceAccess(
	ctx context.Context,
	q *sqlc.Queries,
	r instanceAccessRow,
	userID string,
	now time.Time,
	allowBreakGlass bool,
) (instanceAccessDecision, error) {
	if r.OwnerID == userID {
		return evaluateOwnerAccess(r), nil
	}

	g, err := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
		TenantID: r.TenantID, InstanceID: r.ID, RequesterID: userID, Now: ts(now),
	})
	return evaluateInstanceAccessWithGrant(ctx, q, r, userID, now, allowBreakGlass, g, err)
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
		ID: row.ID, TenantID: row.TenantID, ProjectID: row.ProjectID, OwnerID: row.OwnerID,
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

type pgxPoolProvider interface {
	Pool() *pgxpool.Pool
}

func storePool(st Store) *pgxpool.Pool {
	if p, ok := st.(pgxPoolProvider); ok && p != nil {
		return p.Pool()
	}
	return nil
}

const instanceAccessSetScopeSQL = "SELECT set_config('app.tenant_id', $1, true), set_config('app.user_id', $2, true), set_config('app.platform_scope', $3, true)"

func cleanupPooledTxConn(ctx context.Context, conn *pgx.Conn) {
	if conn == nil || conn.IsClosed() {
		return
	}
	closeBestEffort := func() {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		cctx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
		_ = conn.Close(cctx)
		cancel()
	}
	pgConn := conn.PgConn()
	if pgConn.IsBusy() {
		closeBestEffort()
		return
	}
	if pgConn.TxStatus() != 'I' {
		baseCtx := context.Background()
		if ctx != nil {
			baseCtx = context.WithoutCancel(ctx)
		}
		rbCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
		_, rbErr := conn.Exec(rbCtx, "rollback")
		cancel()
		if rbErr != nil || conn.IsClosed() || conn.PgConn().IsBusy() || conn.PgConn().TxStatus() != 'I' {
			closeBestEffort()
		}
	}
}

func runPlatformBatchSQL(ctx context.Context, pool *pgxpool.Pool, readOnly bool, queue func(b *pgx.Batch), consume func(br pgx.BatchResults) error) error {
	batch := &pgx.Batch{}
	if readOnly {
		batch.Queue("begin read only")
	} else {
		batch.Queue("begin")
	}
	batch.Queue(instanceAccessSetScopeSQL, "", "", "on")
	queue(batch)
	batch.Queue("commit")

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer conn.Release()

	pgxConn := conn.Conn()
	br := pgxConn.SendBatch(ctx, batch)
	brClosed := false
	defer func() {
		if !brClosed {
			_ = br.Close()
		}
		cleanupPooledTxConn(ctx, pgxConn)
	}()

	if _, err := br.Exec(); err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if _, err := br.Exec(); err != nil {
		return fmt.Errorf("set scope: %w", err)
	}
	if err := consume(br); err != nil {
		return err
	}
	tag, commitErr := br.Exec()
	closeErr := br.Close()
	brClosed = true
	if commitErr != nil {
		return fmt.Errorf("commit tx: %w", commitErr)
	}
	if tag.String() == "ROLLBACK" {
		return fmt.Errorf("commit tx: %w", pgx.ErrTxCommitRollback)
	}
	if tag.String() != "COMMIT" {
		return fmt.Errorf("commit tx: unexpected command tag %q", tag.String())
	}
	if closeErr != nil {
		return fmt.Errorf("close batch: %w", closeErr)
	}
	return nil
}

type preloadedGrantAccess struct {
	found                bool
	grant                sqlc.BreakGlassGrant
	granteeHasMembership bool
	granteeMemberStatus  string
	granteeMemberRole    string
	granteeUserFound     bool
	granteeUserStatus    string
	granteeIsSuperAdmin  bool
	granteeInProject     bool
	granteeProjectRole   string
}

func validatePreloadedGrantGrantee(p preloadedGrantAccess, allowBreakGlass bool) bool {
	if p.grant.Kind == domain.GrantKindBreakGlass && !allowBreakGlass {
		return false
	}
	if !p.granteeHasMembership {
		if p.grant.Kind != domain.GrantKindBreakGlass {
			return false
		}
		return p.granteeUserFound && p.granteeUserStatus == "active" && p.granteeIsSuperAdmin
	}
	if p.granteeMemberStatus != "active" {
		return false
	}
	if p.grant.Kind == domain.GrantKindShare {
		return p.granteeInProject
	}
	if p.granteeMemberRole == authz.TenantAdmin {
		return true
	}
	if p.granteeUserFound && p.granteeUserStatus == "active" && p.granteeIsSuperAdmin {
		return true
	}
	return p.granteeInProject && p.granteeProjectRole == authz.ProjectAdmin
}

func evaluatePreloadedInstanceAccess(r instanceAccessRow, userID string, now time.Time, allowBreakGlass bool, p preloadedGrantAccess) instanceAccessDecision {
	if r.OwnerID == userID {
		return evaluateOwnerAccess(r)
	}
	if !p.found {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}
	}
	g := p.grant
	if g.OwnerID != r.OwnerID || g.TenantID != r.TenantID || g.ProjectID != r.ProjectID || g.InstanceID != r.ID || g.RequesterID != userID ||
		!validGrantIdentity(g) || g.Status != domain.BreakGlassActive ||
		!g.ExpiresAt.Valid || !g.ExpiresAt.Time.After(now) {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}
	}
	if !validatePreloadedGrantGrantee(p, allowBreakGlass) {
		return instanceAccessDecision{Kind: instanceAccessNone, Reason: accessReasonNotFound}
	}
	kind := instanceAccessShare
	if g.Kind == domain.GrantKindBreakGlass {
		kind = instanceAccessBreakGlass
	}
	switch {
	case r.TenantStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonTenantSuspended, Grant: &g}
	case r.ProjectStatus != "active":
		return instanceAccessDecision{Kind: kind, Reason: accessReasonProjectArchived, Grant: &g}
	case kind != instanceAccessBreakGlass && (r.MembershipStatus != "active" || !r.OwnerInProject):
		return instanceAccessDecision{Kind: kind, Reason: accessReasonOwnerRevoked, Grant: &g}
	default:
		return instanceAccessDecision{Kind: kind, Reason: accessReasonAllowed, Grant: &g}
	}
}

const (
	accessBatchSessionUserSQL = `
SELECT u.id, u.status, u.must_change_password
FROM auth_sessions s JOIN users u ON u.id = s.user_id
WHERE s.family_id = $1 AND s.user_id = $2
  AND s.revoked_at IS NULL AND s.expires_at > $3::timestamptz
LIMIT 1`

	accessBatchRawAPIRecordSQL = `
SELECT t.id, t.scopes, u.id, u.status, u.must_change_password
FROM api_tokens t JOIN users u ON u.id = t.user_id
WHERE t.token_hash = $1 AND t.revoked_at IS NULL AND t.expires_at > $2::timestamptz`

	accessBatchBoundAPIRecordSQL = `
SELECT u.id, u.status, u.must_change_password,
       coalesce(t.id, '')::text, coalesce(t.scopes, '{}'::text[]), t.expires_at
FROM users u
LEFT JOIN api_tokens t
  ON t.id = $1 AND t.user_id = u.id
 AND t.revoked_at IS NULL
 AND (t.expires_at IS NULL OR t.expires_at > $3::timestamptz)
WHERE u.id = $2`

	accessBatchJoinedRouteSQL = `
SELECT i.id, i.tenant_id, i.project_id, i.owner_id, i.state, i.node_id,
       i.runtime_version_id, i.sandbox_runtime_version_id, i.runtime_run_op_id, i.policy_remote_pending,
       i.policy_generation, i.runtime_version_mutation_seq, t.status AS tenant_status,
       p.status AS project_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS owner_in_project,
       t.t3_policy,
       t.security_policy,
       coalesce(rv.min_client_version, '')::text AS min_client_version,
       (rv.id IS NOT NULL)::boolean AS runtime_found,
       coalesce(bg.id, '')::text AS grant_id,
       coalesce(bg.tenant_id, '')::text AS grant_tenant_id,
       coalesce(bg.project_id, '')::text AS grant_project_id,
       coalesce(bg.instance_id, '')::text AS grant_instance_id,
       coalesce(bg.owner_id, '')::text AS grant_owner_id,
       coalesce(bg.requester_id, '')::text AS grant_requester_id,
       coalesce(bg.include_filesystem, false)::boolean AS grant_include_filesystem,
       coalesce(bg.status, '')::text AS grant_status,
       bg.expires_at AS grant_expires_at,
       coalesce(bg.kind, '')::text AS grant_kind,
       coalesce(bg.grantee_has_membership, false)::boolean AS grantee_has_membership,
       coalesce(bg.grantee_member_status, '')::text AS grantee_member_status,
       coalesce(bg.grantee_member_role, '')::text AS grantee_member_role,
       coalesce(bg.grantee_user_found, false)::boolean AS grantee_user_found,
       coalesce(bg.grantee_user_status, '')::text AS grantee_user_status,
       coalesce(bg.grantee_is_super_admin, false)::boolean AS grantee_is_super_admin,
       coalesce(bg.grantee_in_project, false)::boolean AS grantee_in_project,
       coalesce(bg.grantee_project_role, '')::text AS grantee_project_role
FROM agent_instances i
JOIN tenants t ON t.id = i.tenant_id
JOIN projects p ON p.tenant_id = i.tenant_id AND p.id = i.project_id
LEFT JOIN memberships m ON m.tenant_id = i.tenant_id AND m.user_id = i.owner_id
LEFT JOIN project_members pm ON pm.tenant_id = i.tenant_id AND pm.project_id = i.project_id AND pm.user_id = i.owner_id
LEFT JOIN runtime_versions rv ON rv.id = CASE
    WHEN i.sandbox_runtime_version_id IS NOT NULL AND i.sandbox_runtime_version_id <> ''
    THEN i.sandbox_runtime_version_id
    ELSE i.runtime_version_id
END
LEFT JOIN LATERAL (
    SELECT g.id, g.tenant_id, g.project_id, g.instance_id, g.owner_id, g.requester_id,
           g.include_filesystem, g.status, g.expires_at, g.kind,
           (gm.user_id IS NOT NULL)::boolean AS grantee_has_membership,
           coalesce(gm.status, '')::text AS grantee_member_status,
           coalesce(gm.role, '')::text AS grantee_member_role,
           (gu.id IS NOT NULL)::boolean AS grantee_user_found,
           coalesce(gu.status, '')::text AS grantee_user_status,
           coalesce(gu.is_super_admin, false)::boolean AS grantee_is_super_admin,
           (gpm.user_id IS NOT NULL)::boolean AS grantee_in_project,
           coalesce(gpm.role, '')::text AS grantee_project_role
    FROM break_glass_grants g
    LEFT JOIN memberships gm ON gm.tenant_id = g.tenant_id AND gm.user_id = g.requester_id
    LEFT JOIN users gu ON gu.id = g.requester_id
    LEFT JOIN project_members gpm ON gpm.tenant_id = g.tenant_id AND gpm.project_id = g.project_id AND gpm.user_id = g.requester_id
    WHERE $2::text <> ''
      AND i.owner_id <> $2::text
      AND g.tenant_id = i.tenant_id
      AND g.instance_id = i.id
      AND g.requester_id = $2::text
      AND g.status = 'active'
      AND g.expires_at > $3::timestamptz
      AND (g.kind = 'break_glass' OR EXISTS (
          SELECT 1 FROM project_members pm2
          WHERE pm2.tenant_id = g.tenant_id AND pm2.project_id = g.project_id AND pm2.user_id = g.requester_id))
    LIMIT 1
) bg ON true
WHERE i.id = $1 AND i.state <> 'purged'`

	accessBatchGrantLookupSQL = `
SELECT g.id, g.tenant_id, g.project_id, g.instance_id, g.owner_id, g.requester_id,
       g.include_filesystem, g.status, g.expires_at, g.kind,
       (gm.user_id IS NOT NULL)::boolean AS grantee_has_membership,
       coalesce(gm.status, '')::text AS grantee_member_status,
       coalesce(gm.role, '')::text AS grantee_member_role,
       (gu.id IS NOT NULL)::boolean AS grantee_user_found,
       coalesce(gu.status, '')::text AS grantee_user_status,
       coalesce(gu.is_super_admin, false)::boolean AS grantee_is_super_admin,
       (gpm.user_id IS NOT NULL)::boolean AS grantee_in_project,
       coalesce(gpm.role, '')::text AS grantee_project_role
FROM break_glass_grants g
LEFT JOIN memberships gm ON gm.tenant_id = g.tenant_id AND gm.user_id = g.requester_id
LEFT JOIN users gu ON gu.id = g.requester_id
LEFT JOIN project_members gpm ON gpm.tenant_id = g.tenant_id AND gpm.project_id = g.project_id AND gpm.user_id = g.requester_id
WHERE g.tenant_id = $1 AND g.instance_id = $2 AND g.requester_id = $3
  AND g.status = 'active' AND g.expires_at > $4::timestamptz
  AND (g.kind = 'break_glass' OR EXISTS (
      SELECT 1 FROM project_members pm2
      WHERE pm2.tenant_id = g.tenant_id AND pm2.project_id = g.project_id AND pm2.user_id = g.requester_id))
LIMIT 1`

	accessBatchPlatformT3PolicySQL = `SELECT t3_policy FROM platform_settings WHERE id = 'default'`

	accessBatchConsumeTicketSQL = `
UPDATE gateway_tickets gt
SET used_at = $5::timestamptz
FROM agent_instances i
JOIN tenants t ON t.id = i.tenant_id
JOIN projects p ON p.tenant_id = i.tenant_id AND p.id = i.project_id
WHERE i.id = $1 AND i.state <> 'purged'
  AND gt.tenant_id = i.tenant_id
  AND gt.instance_id = $1
  AND gt.token_hash = $2
  AND gt.purpose = $3
  AND gt.port = $4
  AND gt.used_at IS NULL
  AND gt.expires_at > $5::timestamptz
RETURNING gt.tenant_id, gt.instance_id, gt.user_id, gt.session_id, gt.purpose, gt.port, gt.expires_at,
          gt.access_kind, gt.grant_id, gt.access_scopes, gt.client_version_state, gt.client_version_parts,
          gt.run_op_id, gt.runtime_id, gt.mutation_seq, gt.policy_generation`
)

type joinedInstanceRoute struct {
	route            sqlc.GetInstanceRouteRow
	tenantT3Policy   []byte
	tenantSecPolicy  []byte
	minClientVersion string
	runtimeFound     bool
	grant            preloadedGrantAccess
}

func scanJoinedInstanceRoute(row pgx.Row) (joinedInstanceRoute, error) {
	var out joinedInstanceRoute
	var grantID string
	err := row.Scan(
		&out.route.ID,
		&out.route.TenantID,
		&out.route.ProjectID,
		&out.route.OwnerID,
		&out.route.State,
		&out.route.NodeID,
		&out.route.RuntimeVersionID,
		&out.route.SandboxRuntimeVersionID,
		&out.route.RuntimeRunOpID,
		&out.route.PolicyRemotePending,
		&out.route.PolicyGeneration,
		&out.route.RuntimeVersionMutationSeq,
		&out.route.TenantStatus,
		&out.route.ProjectStatus,
		&out.route.MembershipStatus,
		&out.route.OwnerInProject,
		&out.tenantT3Policy,
		&out.tenantSecPolicy,
		&out.minClientVersion,
		&out.runtimeFound,
		&grantID,
		&out.grant.grant.TenantID,
		&out.grant.grant.ProjectID,
		&out.grant.grant.InstanceID,
		&out.grant.grant.OwnerID,
		&out.grant.grant.RequesterID,
		&out.grant.grant.IncludeFilesystem,
		&out.grant.grant.Status,
		&out.grant.grant.ExpiresAt,
		&out.grant.grant.Kind,
		&out.grant.granteeHasMembership,
		&out.grant.granteeMemberStatus,
		&out.grant.granteeMemberRole,
		&out.grant.granteeUserFound,
		&out.grant.granteeUserStatus,
		&out.grant.granteeIsSuperAdmin,
		&out.grant.granteeInProject,
		&out.grant.granteeProjectRole,
	)
	if err != nil {
		return joinedInstanceRoute{}, err
	}
	if grantID != "" {
		out.grant.found = true
		out.grant.grant.ID = grantID
	}
	return out, nil
}

func loadPreloadedGrantLookup(ctx context.Context, pool *pgxpool.Pool, tenantID, instanceID, userID string, now time.Time) (preloadedGrantAccess, error) {
	var out preloadedGrantAccess
	var noRows bool
	err := runPlatformBatchSQL(ctx, pool, true, func(b *pgx.Batch) {
		b.Queue(accessBatchGrantLookupSQL, tenantID, instanceID, userID, ts(now))
	}, func(br pgx.BatchResults) error {
		var grantID string
		err := br.QueryRow().Scan(
			&grantID,
			&out.grant.TenantID,
			&out.grant.ProjectID,
			&out.grant.InstanceID,
			&out.grant.OwnerID,
			&out.grant.RequesterID,
			&out.grant.IncludeFilesystem,
			&out.grant.Status,
			&out.grant.ExpiresAt,
			&out.grant.Kind,
			&out.granteeHasMembership,
			&out.granteeMemberStatus,
			&out.granteeMemberRole,
			&out.granteeUserFound,
			&out.granteeUserStatus,
			&out.granteeIsSuperAdmin,
			&out.granteeInProject,
			&out.granteeProjectRole,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			noRows = true
			return nil
		}
		if err != nil {
			return err
		}
		out.found = true
		out.grant.ID = grantID
		return nil
	})
	if err != nil || noRows {
		return preloadedGrantAccess{}, err
	}
	return out, nil
}

func resolvePreloadedRoute(
	ctx context.Context,
	jr joinedInstanceRoute,
	identity InstanceRoute,
	now time.Time,
	platRaw []byte,
	platLoaded, platNoRows bool,
) (InstanceRoute, error) {
	r := jr.route
	dec := evaluatePreloadedInstanceAccess(instanceAccessRow{
		ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, OwnerID: r.OwnerID,
		TenantStatus: r.TenantStatus, ProjectStatus: r.ProjectStatus, MembershipStatus: r.MembershipStatus, OwnerInProject: r.OwnerInProject,
	}, identity.UserID, now, true, jr.grant)
	if err := decisionError(dec); err != nil {
		return InstanceRoute{}, err
	}
	route := identity
	route.MCPPolicyChecked = false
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
		secPol, err := domain.ParseSecurityPolicy(jr.tenantSecPolicy)
		if err != nil {
			return InstanceRoute{}, err
		}
		if !secPol.AllowMCPEndpoint {
			return InstanceRoute{}, errs.NotFound("endpoint")
		}
		if req.MCP && req.PreviewPort == 0 {
			route.MCPPolicyChecked = true
		}
	}
	if err := checkPreloadedRemotePolicy(
		r.PolicyRemotePending,
		platRaw, platLoaded, platNoRows,
		jr.tenantT3Policy, true, false,
		nil,
	); err != nil {
		return InstanceRoute{}, err
	}
	original, current, needRuntime, err := prepareClientVersionEvidence(ctx)
	if err != nil {
		return InstanceRoute{}, err
	}
	inst := sqlc.AgentInstance{ID: r.ID, TenantID: r.TenantID, RuntimeVersionID: r.RuntimeVersionID, SandboxRuntimeVersionID: r.SandboxRuntimeVersionID, PolicyRemotePending: r.PolicyRemotePending}
	if needRuntime {
		if !jr.runtimeFound {
			return InstanceRoute{}, fmt.Errorf("load runtime %s for client version check: %w", effectiveInstanceRuntimeVersionID(inst), pgx.ErrNoRows)
		}
		if err := verifyClientVersionMinimum(jr.minClientVersion, original, current); err != nil {
			return InstanceRoute{}, err
		}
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

func (s *InstanceAccessService) AuthorizeAPIToken(ctx context.Context, token, instanceID string) (InstanceRoute, error) {
	invalid := errs.New(errs.CodeUnauthenticated, "invalid API token")
	if !strings.HasPrefix(token, APITokenPrefix) || len(token) > 256 {
		return InstanceRoute{}, invalid
	}
	tokenHash := auth.HashToken(token)
	if pool := storePool(s.store); pool != nil {
		return s.authorizePool(ctx, pool, InstanceRoute{}, tokenHash, instanceID, true)
	}
	var route InstanceRoute
	var state string
	var identity InstanceRoute
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		now := s.clock.Now()
		row, err := q.GetActiveApiTokenUser(ctx, sqlc.GetActiveApiTokenUserParams{TokenHash: tokenHash, Now: ts(now)})
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid
		}
		if err != nil {
			return fmt.Errorf("load API token: %w", err)
		}
		switch {
		case row.Status != "active":
			return errAccountDisabled
		case row.MustChangePassword:
			return errs.New(errs.CodePasswordChangeRequired, "the initial password must be changed first")
		case !slices.Contains(row.Scopes, ScopeWrite):
			return errs.New(errs.CodePermissionDenied, "the API token lacks the write scope").
				WithDetails(map[string]any{"scope": ScopeWrite})
		}
		identity = InstanceRoute{UserID: row.ID, APITokenID: row.TokenID, APITokenScopes: row.Scopes}
		r, err := q.GetInstanceRoute(ctx, instanceID)
		if err != nil {
			return notFoundOr(err, "instance")
		}
		state = r.State
		route, err = resolveRoute(ctx, q, r, identity, now)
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
	return s.finishAuthorize(ctx, route, identity, instanceID, state, true)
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
	token, err := q.GetActiveApiTokenByID(ctx, sqlc.GetActiveApiTokenByIDParams{
		ID:     identity.APITokenID,
		UserID: identity.UserID,
		Now:    ts(now),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errInvalidSession
	}
	if err != nil {
		return err
	}
	if token.ID != identity.APITokenID || !slices.Equal(token.Scopes, identity.APITokenScopes) ||
		(token.ExpiresAt.Valid && !token.ExpiresAt.Time.After(now)) {
		return errInvalidSession
	}
	return nil
}

func (s *InstanceAccessService) authorizePool(
	ctx context.Context,
	pool *pgxpool.Pool,
	identity InstanceRoute,
	rawAPITokenHash string,
	instanceID string,
	wake bool,
) (InstanceRoute, error) {
	now := s.clock.Now()
	if rawAPITokenHash == "" {
		if identity.UserID == "" || (identity.TokenExpires != 0 && now.Unix() >= identity.TokenExpires) {
			return InstanceRoute{}, errInvalidSession
		}
		if identity.APITokenID == "" {
			if identity.SessionID == "" {
				return InstanceRoute{}, errInvalidSession
			}
		} else if identity.SessionID != "" || !slices.Contains(identity.APITokenScopes, ScopeWrite) {
			return InstanceRoute{}, errInvalidSession
		}
	}

	var (
		identErr    error
		routeFound  bool
		jr          joinedInstanceRoute
		platRaw     []byte
		platLoaded  bool
		platNoRows  bool
		nowParam    = ts(now)
		grantUserID = identity.UserID
	)
	if rawAPITokenHash != "" {
		grantUserID = ""
	}

	err := runPlatformBatchSQL(ctx, pool, true, func(b *pgx.Batch) {
		switch {
		case rawAPITokenHash != "":
			b.Queue(accessBatchRawAPIRecordSQL, rawAPITokenHash, nowParam)
		case identity.APITokenID == "":
			b.Queue(accessBatchSessionUserSQL, identity.SessionID, identity.UserID, nowParam)
		default:
			b.Queue(accessBatchBoundAPIRecordSQL, identity.APITokenID, identity.UserID, nowParam)
		}
		b.Queue(accessBatchJoinedRouteSQL, instanceID, grantUserID, nowParam)
		b.Queue(accessBatchPlatformT3PolicySQL)
	}, func(br pgx.BatchResults) error {
		switch {
		case rawAPITokenHash != "":
			var (
				tokID, userID, status string
				scopes                []string
				mustChange            bool
			)
			err := br.QueryRow().Scan(&tokID, &scopes, &userID, &status, &mustChange)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				identErr = errs.New(errs.CodeUnauthenticated, "invalid API token")
			case err != nil:
				return fmt.Errorf("load API token: %w", err)
			case status != "active":
				identErr = errAccountDisabled
			case mustChange:
				identErr = errs.New(errs.CodePasswordChangeRequired, "the initial password must be changed first")
			case !slices.Contains(scopes, ScopeWrite):
				identErr = errs.New(errs.CodePermissionDenied, "the API token lacks the write scope").
					WithDetails(map[string]any{"scope": ScopeWrite})
			default:
				identity = InstanceRoute{UserID: userID, APITokenID: tokID, APITokenScopes: scopes}
			}
		case identity.APITokenID == "":
			var u sqlc.User
			err := br.QueryRow().Scan(&u.ID, &u.Status, &u.MustChangePassword)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("load session %s: %w", identity.SessionID, err)
			}
			identErr = validateSessionUser(u, err, identity.SessionID)
		default:
			var (
				u          sqlc.User
				tokID      string
				tokScopes  []string
				tokExpires pgtype.Timestamptz
			)
			err := br.QueryRow().Scan(&u.ID, &u.Status, &u.MustChangePassword, &tokID, &tokScopes, &tokExpires)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("load session : %w", err)
			}
			if verr := validateSessionUser(u, err, ""); verr != nil {
				identErr = verr
			} else if tokID == "" || tokID != identity.APITokenID || !slices.Equal(tokScopes, identity.APITokenScopes) ||
				(tokExpires.Valid && !tokExpires.Time.After(now)) {
				identErr = errInvalidSession
			}
		}

		loadedJR, rerr := scanJoinedInstanceRoute(br.QueryRow())
		if errors.Is(rerr, pgx.ErrNoRows) {
			routeFound = false
		} else if rerr != nil {
			return rerr
		} else {
			jr = loadedJR
			routeFound = true
		}

		if perr := br.QueryRow().Scan(&platRaw); errors.Is(perr, pgx.ErrNoRows) {
			platNoRows = true
		} else if perr != nil {
			return perr
		} else {
			platLoaded = true
		}
		return nil
	})
	if err != nil {
		return InstanceRoute{}, err
	}
	if identErr != nil {
		return InstanceRoute{}, identErr
	}
	if !routeFound {
		return InstanceRoute{}, errs.NotFound("instance")
	}
	if rawAPITokenHash != "" && jr.route.OwnerID != identity.UserID {
		grant, gerr := loadPreloadedGrantLookup(ctx, pool, jr.route.TenantID, jr.route.ID, identity.UserID, now)
		if gerr != nil {
			return InstanceRoute{}, gerr
		}
		jr.grant = grant
	}
	route, err := resolvePreloadedRoute(ctx, jr, identity, now, platRaw, platLoaded, platNoRows)
	if err != nil {
		return InstanceRoute{}, err
	}
	state := jr.route.State
	if state == string(domain.StateFailed) {
		if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: jr.route.TenantID, ID: jr.route.ID})
			if err != nil {
				return err
			}
			return wakeFailure(ctx, q, inst)
		}); err != nil {
			return InstanceRoute{}, err
		}
	}
	return s.finishAuthorize(ctx, route, identity, instanceID, state, wake)
}

func (s *InstanceAccessService) finishAuthorize(ctx context.Context, route, identity InstanceRoute, instanceID, state string, wake bool) (InstanceRoute, error) {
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

func (s *InstanceAccessService) authorize(ctx context.Context, identity InstanceRoute, instanceID string, wake bool) (InstanceRoute, error) {
	if pool := storePool(s.store); pool != nil {
		return s.authorizePool(ctx, pool, identity, "", instanceID, wake)
	}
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
	return s.finishAuthorize(ctx, route, identity, instanceID, state, wake)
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
		tenantID string
		t        sqlc.ConsumeGatewayTicketRow
		err      error
	)
	if pool := storePool(s.store); pool != nil {
		var noRows bool
		err = runPlatformBatchSQL(ctx, pool, false, func(b *pgx.Batch) {
			b.Queue(accessBatchConsumeTicketSQL, instanceID, auth.HashToken(ticket), purpose, port, ts(s.clock.Now()))
		}, func(br pgx.BatchResults) error {
			scanErr := br.QueryRow().Scan(
				&tenantID,
				&t.InstanceID, &t.UserID, &t.SessionID, &t.Purpose, &t.Port, &t.ExpiresAt,
				&t.AccessKind, &t.GrantID, &t.AccessScopes, &t.ClientVersionState, &t.ClientVersionParts,
				&t.RunOpID, &t.RuntimeID, &t.MutationSeq, &t.PolicyGeneration,
			)
			if errors.Is(scanErr, pgx.ErrNoRows) {
				noRows = true
				return nil
			}
			return scanErr
		})
		if err == nil && noRows {
			err = pgx.ErrNoRows
		}
	} else {
		err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			target, err := q.GetInstanceRoute(ctx, instanceID)
			if err != nil {
				return err
			}
			tenantID = target.TenantID
			t, err = q.ConsumeGatewayTicket(ctx, sqlc.ConsumeGatewayTicketParams{
				TenantID: target.TenantID, InstanceID: instanceID, TokenHash: auth.HashToken(ticket),
				Purpose: purpose, Port: port, Now: ts(s.clock.Now()),
			})
			return err
		})
	}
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
		InstanceID: instanceID, TenantID: tenantID, UserID: t.UserID, SessionID: t.SessionID,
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
		ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, OwnerID: r.OwnerID,
		TenantStatus: r.TenantStatus, ProjectStatus: r.ProjectStatus, MembershipStatus: r.MembershipStatus, OwnerInProject: r.OwnerInProject,
	}, identity.UserID, now, true)
	if err != nil {
		return InstanceRoute{}, err
	}
	if err := decisionError(dec); err != nil {
		return InstanceRoute{}, err
	}
	route := identity
	route.MCPPolicyChecked = false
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
		if req.MCP && req.PreviewPort == 0 {
			route.MCPPolicyChecked = true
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
