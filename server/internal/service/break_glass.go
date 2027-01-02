package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type BreakGlassRuntime interface {
	IssueBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, scopes []string, label string) (runtimeagent.Pairing, error)
	RevokeBreakGlassSessions(ctx context.Context, inst sqlc.AgentInstance, label string) error
	AbortBreakGlassPairing(ctx context.Context, inst sqlc.AgentInstance, pairingID string) error
}

type BreakGlassService struct {
	store     Store
	audit     *audit.Recorder
	clock     clock.Clock
	notifier  *notify.Notifier
	instances *InstanceService
	runtime   BreakGlassRuntime
	logger    *slog.Logger
}

func NewBreakGlassService(s Store, rec *audit.Recorder, c clock.Clock, n *notify.Notifier, instances *InstanceService,
	runtime BreakGlassRuntime, logger *slog.Logger,
) *BreakGlassService {
	return &BreakGlassService{store: s, audit: rec, clock: c, notifier: n, instances: instances, runtime: runtime, logger: logger}
}

func BreakGlassLabel(grantID string) string { return "opengent-break-glass-" + grantID }

func ShareLabel(grantID string) string { return "opengent-share-" + grantID }

func validGrantIdentity(g sqlc.BreakGlassGrant) bool {
	return ids.Valid(ids.BreakGlassGrant, g.ID) && strings.ToLower(g.ID) == g.ID && (g.Kind == domain.GrantKindShare || g.Kind == domain.GrantKindBreakGlass)
}

func grantLabel(g sqlc.BreakGlassGrant) string {
	if g.Kind == domain.GrantKindShare {
		return ShareLabel(g.ID)
	}
	return BreakGlassLabel(g.ID)
}

func noticeKey(g sqlc.BreakGlassGrant, key string) string {
	if g.Kind == domain.GrantKindShare {
		return "share_" + strings.TrimPrefix(key, "break_glass_")
	}
	return key
}

type BreakGlassFilter struct {
	Kind               string
	InstanceID, Status string
}

type BreakGlassPage = Page[BreakGlassGrantView]

type pendingNotice struct {
	to, locale, key string
	data            map[string]any
}

func timePtrTS(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return ts(*t)
}

func (s *BreakGlassService) Create(ctx context.Context, instanceID string, req domain.BreakGlassRequest) (BreakGlassGrantView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return BreakGlassGrantView{}, err
	}
	req, err := req.Normalize()
	if err != nil {
		field := "reason"
		if errors.Is(err, domain.ErrBreakGlassDuration) {
			field = "duration_minutes"
		}
		return BreakGlassGrantView{}, invalidArgument(field, err)
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return BreakGlassGrantView{}, err
	}
	var (
		out    sqlc.BreakGlassGrant
		view   BreakGlassGrantView
		notice *pendingNotice
	)
	now := s.clock.Now()
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if inst.OwnerID == p.UserID {
			return invalidArgument("instance", errors.New("the owner enters the instance directly and does not need break-glass access"))
		}
		if !admin {
			return errs.New(errs.CodePermissionDenied, "only tenant admins and project admins can request break-glass access")
		}
		raw, err := q.GetTenantSecurityPolicy(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		policy, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		status, deadline, activated, expires := domain.BreakGlassStart(policy.BreakGlassApproval, req.DurationMinutes, now)
		out, err = q.CreateBreakGlassGrant(ctx, sqlc.CreateBreakGlassGrantParams{
			ID: ids.New(ids.BreakGlassGrant), TenantID: sc.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID,
			OwnerID: inst.OwnerID, RequesterID: p.UserID, Reason: req.Reason, DurationMinutes: int32(req.DurationMinutes), //nolint:gosec // 15–240
			IncludeFilesystem: req.IncludeFilesystem, ApprovalMode: policy.BreakGlassApproval, Status: status,
			ApprovalDeadline: timePtrTS(deadline), ActivatedAt: timePtrTS(activated), ExpiresAt: timePtrTS(expires),
			Kind: domain.GrantKindBreakGlass,
		})
		if err != nil {
			return conflictOr(err, "you already have a pending or active break-glass grant on this instance")
		}
		key := "break_glass_granted"
		if status == domain.BreakGlassPending {
			key = "break_glass_approval_requested"
		}
		if notice, err = s.notifyUser(ctx, q, out, inst, out.OwnerID, key, now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createBreakGlassGrant", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{
				"grant_id": out.ID, "reason": req.Reason, "duration_minutes": req.DurationMinutes,
				"include_filesystem": req.IncludeFilesystem, "approval_mode": policy.BreakGlassApproval, "status": status,
			},
		}); err != nil {
			return err
		}
		view = enrichBreakGlassView(ctx, q, sc.TenantID, newBreakGlassGrantView(out))
		return nil
	})
	if err != nil {
		return BreakGlassGrantView{}, fmt.Errorf("break-glass for %s: %w", instanceID, err)
	}
	s.sendMail(ctx, notice)
	return view, nil
}

type visibility struct {
	all     bool
	managed []string
}

func visibilityFromRoles(roles []sqlc.ListMyProjectRolesRow) visibility {
	v := visibility{managed: []string{}}
	for _, r := range roles {
		if r.Role == authz.ProjectAdmin {
			v.managed = append(v.managed, r.ProjectID)
		}
	}
	return v
}

func (s *BreakGlassService) visibility(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) (visibility, error) {
	if authz.CanTenant(p, authz.InstanceListAll) == nil {
		return visibility{all: true}, nil
	}
	roles, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return visibility{}, err
	}
	return visibilityFromRoles(roles), nil
}

func (v visibility) sees(g sqlc.BreakGlassGrant, userID string) bool {
	if v.all || g.RequesterID == userID || g.OwnerID == userID {
		return true
	}
	for _, id := range v.managed {
		if id == g.ProjectID {
			return true
		}
	}
	return false
}

func (s *BreakGlassService) List(ctx context.Context, f BreakGlassFilter, pageSize int, pageToken string) (*BreakGlassPage, error) {
	switch f.Kind {
	case "", domain.GrantKindBreakGlass, domain.GrantKindShare:
	default:
		return nil, invalidArgument("kind", errors.New("unknown kind"))
	}
	switch f.Status {
	case "", domain.BreakGlassPending, domain.BreakGlassActive, domain.BreakGlassDenied, domain.BreakGlassExpired, domain.BreakGlassRevoked:
	default:
		return nil, invalidArgument("status", errors.New("unknown status"))
	}
	at, id, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	v := visibility{all: authz.CanTenant(p, authz.InstanceListAll) == nil}
	if !v.all {
		var roles []sqlc.ListMyProjectRolesRow
		if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			var err error
			roles, err = q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: sc.TenantID, UserID: p.UserID})
			return err
		}); err != nil {
			return nil, fmt.Errorf("list break-glass grants: %w", err)
		}
		v = visibilityFromRoles(roles)
	}
	var rows []sqlc.BreakGlassGrant
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListBreakGlassGrants(ctx, sqlc.ListBreakGlassGrantsParams{
			TenantID: sc.TenantID, All: v.all, UserID: p.UserID, ManagedProjectIds: v.managed,
			InstanceID: optText(f.InstanceID), Status: optText(f.Status), Kind: optText(f.Kind), BeforeCreatedAt: at, BeforeID: id,
			PageLimit: pageLimit(size),
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("list break-glass grants: %w", err)
	}
	page := buildPage(rows, size, func(g sqlc.BreakGlassGrant) (time.Time, string) { return g.CreatedAt.Time, g.ID }, newBreakGlassGrantView)
	if len(page.Items) > 0 {
		s.enrichViews(ctx, readScope, page.Items)
	}
	return &page, nil
}

func (s *BreakGlassService) Get(ctx context.Context, grantID string) (BreakGlassGrantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return BreakGlassGrantView{}, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	isAdmin := authz.CanTenant(p, authz.InstanceListAll) == nil
	var (
		out         sqlc.BreakGlassGrant
		grantLoaded bool
		roles       []sqlc.ListMyProjectRolesRow
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 2)
	steps = append(steps, func(q *sqlc.Queries) error {
		g, err := q.GetBreakGlassGrant(ctx, sqlc.GetBreakGlassGrantParams{TenantID: sc.TenantID, ID: grantID})
		if err != nil {
			return err
		}
		out = g
		grantLoaded = true
		return nil
	})
	if !isAdmin {
		steps = append(steps, func(q *sqlc.Queries) error {
			var err error
			roles, err = q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: sc.TenantID, UserID: p.UserID})
			return err
		})
	}
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		if !grantLoaded {
			return BreakGlassGrantView{}, notFoundOr(err, "break-glass grant")
		}
		return BreakGlassGrantView{}, err
	}
	v := visibility{all: isAdmin}
	if !isAdmin {
		v = visibilityFromRoles(roles)
	}
	if !v.sees(out, p.UserID) {
		return BreakGlassGrantView{}, errs.NotFound("break-glass grant")
	}
	views := []BreakGlassGrantView{newBreakGlassGrantView(out)}
	s.enrichViews(ctx, readScope, views)
	return views[0], nil
}

func (s *BreakGlassService) load(ctx context.Context, q *sqlc.Queries, tenantID, grantID string, p authz.Principal, lock bool) (sqlc.BreakGlassGrant, error) {
	var (
		g   sqlc.BreakGlassGrant
		err error
	)
	if lock {
		g, err = q.GetBreakGlassGrantForUpdate(ctx, sqlc.GetBreakGlassGrantForUpdateParams{TenantID: tenantID, ID: grantID})
	} else {
		g, err = q.GetBreakGlassGrant(ctx, sqlc.GetBreakGlassGrantParams{TenantID: tenantID, ID: grantID})
	}
	if err != nil {
		return g, notFoundOr(err, "break-glass grant")
	}
	v, err := s.visibility(ctx, q, tenantID, p)
	if err != nil {
		return g, err
	}
	if !v.sees(g, p.UserID) {
		return g, errs.NotFound("break-glass grant")
	}
	return g, nil
}

func (s *BreakGlassService) Approve(ctx context.Context, grantID string) (BreakGlassGrantView, error) {
	return s.decide(ctx, grantID, true)
}

func (s *BreakGlassService) Deny(ctx context.Context, grantID string) (BreakGlassGrantView, error) {
	return s.decide(ctx, grantID, false)
}

func (s *BreakGlassService) decide(ctx context.Context, grantID string, approve bool) (BreakGlassGrantView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return BreakGlassGrantView{}, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return BreakGlassGrantView{}, err
	}
	now := s.clock.Now()
	var (
		out    sqlc.BreakGlassGrant
		view   BreakGlassGrantView
		notice *pendingNotice
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		g, err := s.load(ctx, q, sc.TenantID, grantID, p, true)
		if err != nil {
			return err
		}
		if g.OwnerID != p.UserID {
			return errs.New(errs.CodePermissionDenied, "only the instance owner can approve or deny break-glass access")
		}
		if g.Status != domain.BreakGlassPending || (g.ApprovalDeadline.Valid && !g.ApprovalDeadline.Time.After(now)) {
			return errs.New(errs.CodeInvalidState, "the grant is not waiting for approval").WithDetails(map[string]any{"status": g.Status})
		}
		inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: g.InstanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if approve && inst.State == string(domain.StatePurged) {
			return errs.New(errs.CodeInvalidState, "cannot approve break-glass access for a purged instance").WithDetails(map[string]any{"state": inst.State})
		}
		params := sqlc.DecideBreakGlassGrantParams{
			Status: domain.BreakGlassDenied, Now: ts(now), DecidedBy: text(p.UserID), TenantID: sc.TenantID, ID: g.ID,
		}
		action, key := "denyBreakGlassGrant", "break_glass_denied"
		if approve {
			params.Status, params.ActivatedAt = domain.BreakGlassActive, ts(now)
			params.ExpiresAt = ts(now.Add(time.Duration(g.DurationMinutes) * time.Minute))
			action, key = "approveBreakGlassGrant", "break_glass_approved"
		}
		if out, err = q.DecideBreakGlassGrant(ctx, params); err != nil {
			return err
		}
		if notice, err = s.notifyUser(ctx, q, out, inst, out.RequesterID, key, now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "instance", ResourceID: g.InstanceID, Params: map[string]any{"grant_id": g.ID},
		}); err != nil {
			return err
		}
		view = enrichBreakGlassView(ctx, q, sc.TenantID, newBreakGlassGrantView(out))
		return nil
	})
	if err != nil {
		return BreakGlassGrantView{}, fmt.Errorf("decide break-glass grant %s: %w", grantID, err)
	}
	s.sendMail(ctx, notice)
	return view, nil
}

func (s *BreakGlassService) Revoke(ctx context.Context, grantID string) (BreakGlassGrantView, error) {
	if err := requireHumanSession(ctx); err != nil {
		return BreakGlassGrantView{}, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return BreakGlassGrantView{}, err
	}
	now := s.clock.Now()
	var (
		out    sqlc.BreakGlassGrant
		view   BreakGlassGrantView
		inst   sqlc.AgentInstance
		notice *pendingNotice
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		g, err := s.load(ctx, q, sc.TenantID, grantID, p, true)
		if err != nil {
			return err
		}
		if g.OwnerID != p.UserID && g.RequesterID != p.UserID && authz.CanTenant(p, authz.InstanceListAll) != nil {
			return errs.New(errs.CodePermissionDenied, "only the owner, the requester or a tenant admin can revoke the grant")
		}
		if g.Status != domain.BreakGlassPending && g.Status != domain.BreakGlassActive {
			return errs.New(errs.CodeInvalidState, "the grant has already ended").WithDetails(map[string]any{"status": g.Status})
		}
		if out, err = q.RevokeBreakGlassGrant(ctx, sqlc.RevokeBreakGlassGrantParams{
			Now: ts(now), RevokedBy: text(p.UserID), TenantID: sc.TenantID, ID: g.ID,
		}); err != nil {
			return err
		}
		if inst, err = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: sc.TenantID, ID: g.InstanceID}); err != nil {
			return notFoundOr(err, "instance")
		}
		to := g.OwnerID
		if p.UserID == g.OwnerID {
			to = g.RequesterID
		}
		if notice, err = s.notifyUser(ctx, q, out, inst, to, noticeKey(out, "break_glass_revoked"), now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "revokeBreakGlassGrant", ResourceType: "instance", ResourceID: g.InstanceID, Params: map[string]any{"grant_id": g.ID, "kind": g.Kind},
		}); err != nil {
			return err
		}
		view = enrichBreakGlassView(ctx, q, sc.TenantID, newBreakGlassGrantView(out))
		return nil
	})
	if err != nil {
		return BreakGlassGrantView{}, fmt.Errorf("revoke break-glass grant %s: %w", grantID, err)
	}
	s.sendMail(ctx, notice)
	if out.ActivatedAt.Valid {
		s.revokeSessions(ctx, out, inst)
	}
	return view, nil
}

func revokeBreakGlassGrantsFor(
	ctx context.Context, q *sqlc.Queries,
	tenantID, projectID, userID, kindOnly string, keepProjectAdmins map[string]bool,
	revokeOwnedShares bool, now time.Time, actorID string,
) (int, error) {
	const batch = 200
	revoked := 0
	for _, st := range []string{domain.BreakGlassPending, domain.BreakGlassActive} {
		var beforeAt pgtype.Timestamptz
		var beforeID pgtype.Text
		for {
			rows, err := q.ListBreakGlassGrants(ctx, sqlc.ListBreakGlassGrantsParams{
				TenantID:        tenantID,
				All:             false,
				UserID:          userID,
				Status:          text(st),
				Kind:            optText(kindOnly),
				BeforeCreatedAt: beforeAt,
				BeforeID:        beforeID,
				PageLimit:       batch,
			})
			if err != nil {
				return revoked, err
			}
			for _, g := range rows {
				revoke := g.RequesterID == userID || (revokeOwnedShares && g.OwnerID == userID && g.Kind == domain.GrantKindShare)
				if !revoke {
					continue
				}
				if projectID != "" && g.ProjectID != projectID {
					continue
				}
				if keepProjectAdmins[g.ProjectID] {
					continue
				}
				locked, err := q.GetBreakGlassGrantForUpdate(ctx, sqlc.GetBreakGlassGrantForUpdateParams{
					TenantID: tenantID, ID: g.ID,
				})
				if errors.Is(err, pgx.ErrNoRows) {
					continue
				}
				if err != nil {
					return revoked, err
				}
				if locked.Status != st {
					continue
				}
				g = locked
				stillAuthorized, err := grantStillAuthorized(ctx, q, g)
				if err != nil {
					return revoked, err
				}
				if stillAuthorized {
					continue
				}
				if _, err := q.RevokeBreakGlassGrant(ctx, sqlc.RevokeBreakGlassGrantParams{
					TenantID: tenantID, ID: g.ID, Now: ts(now), RevokedBy: optText(actorID),
				}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return revoked, err
				} else if err == nil {
					revoked++
				}
			}
			if len(rows) < batch {
				break
			}
			last := rows[len(rows)-1]
			beforeAt = last.CreatedAt
			beforeID = text(last.ID)
		}
	}
	return revoked, nil
}

func grantStillAuthorized(ctx context.Context, q *sqlc.Queries, g sqlc.BreakGlassGrant) (bool, error) {
	ok, _, err := grantStillAuthorizedWithUsers(ctx, q, g)
	return ok, err
}

func grantStillAuthorizedWithUsers(ctx context.Context, q *sqlc.Queries, g sqlc.BreakGlassGrant) (bool, map[string]sqlc.User, error) {
	users := make(map[string]sqlc.User, 2)
	requester, err := q.GetUser(ctx, g.RequesterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, users, nil
	}
	if err != nil {
		return false, nil, err
	}
	users[requester.ID] = requester
	if requester.Status != "active" || requester.Kind != "human" {
		return false, users, nil
	}

	ok, err := validateGrantGrantee(ctx, q, g.TenantID, g.ProjectID, g, g.RequesterID, true)
	if err != nil || !ok {
		return ok, users, err
	}
	if g.Kind != domain.GrantKindShare {
		return true, users, nil
	}

	owner, ok := users[g.OwnerID]
	if !ok {
		owner, err = q.GetUser(ctx, g.OwnerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, users, nil
		}
		if err != nil {
			return false, nil, err
		}
		users[owner.ID] = owner
	}
	if owner.Status != "active" || owner.Kind != "human" {
		return false, users, nil
	}
	ownerMembership, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: g.TenantID, UserID: g.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && ownerMembership.Status != "active") {
		return false, users, nil
	}
	if err != nil {
		return false, nil, err
	}
	_, err = q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
		TenantID: g.TenantID, ProjectID: g.ProjectID, UserID: g.OwnerID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, users, nil
	}
	return err == nil, users, err
}

type connectLockHint struct {
	kind      string
	ownerID   string
	projectID string
}

func sortedUniqueUsers(ids ...string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (s *BreakGlassService) validateConnectGrant(ctx context.Context, q *sqlc.Queries, tenantID, grantID string, p authz.Principal, now time.Time, lockHint *connectLockHint) (sqlc.BreakGlassGrant, sqlc.AgentInstance, error) {
	lockForCommit := lockHint != nil
	if lockForCommit {
		if lockHint.kind == domain.GrantKindShare {
			users := sortedUniqueUsers(p.UserID, lockHint.ownerID)
			for _, uid := range users {
				m, merr := q.GetMembershipForShare(ctx, sqlc.GetMembershipForShareParams{TenantID: tenantID, UserID: uid})
				if errors.Is(merr, pgx.ErrNoRows) || (merr == nil && m.Status != "active") {
					return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
				} else if merr != nil {
					return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, merr
				}
			}
			for _, uid := range users {
				if _, perr := q.GetProjectMemberRoleForShare(ctx, sqlc.GetProjectMemberRoleForShareParams{
					TenantID: tenantID, ProjectID: lockHint.projectID, UserID: uid,
				}); errors.Is(perr, pgx.ErrNoRows) {
					if uid == p.UserID {
						return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, errs.New(errs.CodePermissionDenied, "you are no longer a member of the instance's project")
					}
					return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
				} else if perr != nil {
					return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, perr
				}
			}
		} else if !p.SuperAdmin {
			m, merr := q.GetMembershipForShare(ctx, sqlc.GetMembershipForShareParams{TenantID: tenantID, UserID: p.UserID})
			if errors.Is(merr, pgx.ErrNoRows) || (merr == nil && m.Status != "active") {
				return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, errs.New(errs.CodePermissionDenied, "only tenant admins and project admins can use break-glass access")
			} else if merr != nil {
				return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, merr
			}
			if _, perr := q.GetProjectMemberRoleForShare(ctx, sqlc.GetProjectMemberRoleForShareParams{
				TenantID: tenantID, ProjectID: lockHint.projectID, UserID: p.UserID,
			}); perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
				return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, perr
			}
		}
	}
	g, err := s.load(ctx, q, tenantID, grantID, p, lockForCommit)
	if err != nil {
		return sqlc.BreakGlassGrant{}, sqlc.AgentInstance{}, err
	}
	if g.RequesterID != p.UserID {
		return g, sqlc.AgentInstance{}, errs.New(errs.CodePermissionDenied, "only the requester can use the grant")
	}
	if g.Status != domain.BreakGlassActive || !g.ExpiresAt.Time.After(now) {
		return g, sqlc.AgentInstance{}, errs.New(errs.CodeInvalidState, "the grant is not active").WithDetails(map[string]any{"status": g.Status})
	}
	inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: tenantID, ID: g.InstanceID})
	if err != nil {
		return g, sqlc.AgentInstance{}, notFoundOr(err, "instance")
	}
	if g.OwnerID != inst.OwnerID || g.ProjectID != inst.ProjectID || g.TenantID != tenantID || g.InstanceID != inst.ID || !validGrantIdentity(g) {
		return g, inst, errs.New(errs.CodePermissionDenied, "the grant is no longer valid after instance transfer")
	}
	if lockForCommit && (g.Kind != lockHint.kind || inst.OwnerID != lockHint.ownerID || inst.ProjectID != lockHint.projectID) {
		return g, inst, errs.New(errs.CodePermissionDenied, "the grant is no longer valid")
	}
	proj, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: inst.ProjectID})
	if err != nil {
		return g, inst, notFoundOr(err, "project")
	}
	if err := projectActive(proj); err != nil {
		return g, inst, err
	}
	if g.Kind == domain.GrantKindShare {
		if !lockForCommit {
			if _, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: tenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
			}); errors.Is(err, pgx.ErrNoRows) {
				return g, inst, errs.New(errs.CodePermissionDenied, "you are no longer a member of the instance's project")
			} else if err != nil {
				return g, inst, err
			}
			ownerMem, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: inst.OwnerID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && ownerMem.Status != "active") {
				return g, inst, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
			} else if err != nil {
				return g, inst, err
			}
			if _, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: tenantID, ProjectID: inst.ProjectID, UserID: inst.OwnerID,
			}); errors.Is(err, pgx.ErrNoRows) {
				return g, inst, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
			} else if err != nil {
				return g, inst, err
			}
		}
	} else {
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			var e *errs.Error
			if errors.As(err, &e) && (e.Code == errs.CodeNotFound || e.Code == errs.CodePermissionDenied) {
				return g, inst, errs.New(errs.CodePermissionDenied, "only tenant admins and project admins can use break-glass access")
			}
			return g, inst, err
		}
		if !admin {
			return g, inst, errs.New(errs.CodePermissionDenied, "only tenant admins and project admins can use break-glass access")
		}
	}
	tenant, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return g, inst, err
	}
	if tenant.Status != "active" {
		return g, inst, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	}
	eligible, err := validateGrantGrantee(ctx, q, tenantID, inst.ProjectID, g, p.UserID, true)
	if err != nil {
		return g, inst, err
	}
	if !eligible {
		return g, inst, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
		return g, inst, err
	}
	if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
		return g, inst, err
	}
	if !g.ExpiresAt.Valid || !g.ExpiresAt.Time.After(s.clock.Now()) {
		return g, inst, errs.New(errs.CodeInvalidState, "the grant is not active")
	}
	return g, inst, nil
}

func (s *BreakGlassService) Connect(ctx context.Context, grantID string, wake bool) (*ConnectResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	var (
		g    sqlc.BreakGlassGrant
		inst sqlc.AgentInstance
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		g, inst, err = s.validateConnectGrant(ctx, q, sc.TenantID, grantID, p, now, nil)
		if err != nil {
			return err
		}
		if inst.State == string(domain.StateHibernated) {
			if !wake {
				return errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").
					WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
			}
			return nil
		}
		if err := wakeFailure(ctx, q, inst); err != nil {
			return err
		}
		return connectStateErr(inst)
	})
	if err != nil {
		return nil, fmt.Errorf("break-glass connect %s: %w", grantID, err)
	}
	if inst.State == string(domain.StateHibernated) {
		return nil, s.instances.WakeForAccess(withWakeGrant(ctx, g, inst), sc.TenantID, inst.ID, p.UserID)
	}
	if s.runtime == nil {
		return nil, errs.New(errs.CodeUnavailable, "instance access is not configured")
	}
	if inst.State == string(domain.StateRunning) && s.instances != nil && s.instances.conn.TunnelProbe != nil && inst.TargetID.Valid && !inst.NodeID.Valid {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		perr := s.instances.conn.TunnelProbe(pctx, inst)
		cancel()
		if perr != nil {
			return nil, errs.Wrap(errs.CodeUnavailable, "the instance tunnel is not reachable", perr).
				WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
		}
	}
	pairing, err := s.runtime.IssueBreakGlassPairing(ctx, inst, domain.BreakGlassScopes(g.IncludeFilesystem), grantLabel(g))
	if err != nil {
		return nil, errs.Wrap(errs.CodeInstanceUnavailable, "the instance could not issue a read-only pairing credential", err).
			WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
	}
	recheckErr := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		hint := &connectLockHint{kind: g.Kind, ownerID: inst.OwnerID, projectID: inst.ProjectID}
		currentGrant, current, err := s.validateConnectGrant(ctx, q, sc.TenantID, grantID, p, s.clock.Now(), hint)
		if err != nil {
			return err
		}
		if currentGrant.IncludeFilesystem != g.IncludeFilesystem || currentGrant.ID != g.ID || !sameInstanceRun(inst, current) || current.State != string(domain.StateRunning) {
			return errs.New(errs.CodeInstanceUnavailable, "instance or grant changed during pairing")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "connectBreakGlassGrant", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"grant_id": g.ID, "kind": g.Kind, "pairing_id": pairing.ID, "scopes": pairing.Scopes},
		})
	})
	if recheckErr != nil {
		if s.runtime != nil && inst.State == string(domain.StateRunning) && pairing.ID != "" {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if rerr := s.runtime.AbortBreakGlassPairing(rctx, inst, pairing.ID); rerr != nil && !errors.Is(rerr, runtimeagent.ErrAbortPairingUnsupported) && s.logger != nil {
				s.logger.WarnContext(rctx, "compensate abort break-glass pairing after connect failure",
					"grant_id", g.ID, "instance_id", inst.ID, "pairing_id", pairing.ID, "error", rerr)
			}
			rcancel()
		}
		return nil, fmt.Errorf("break-glass connect %s: %w", grantID, recheckErr)
	}
	env := s.instances.environmentURL(inst.ID)
	pair, _ := url.Parse(env)
	pair.Path = "/pair"
	pair.Fragment = url.Values{"token": {pairing.Credential}}.Encode()
	return &ConnectResult{EnvironmentURL: env, PairingURL: pair.String(), Credential: pairing.Credential, ExpiresAt: pairing.ExpiresAt}, nil
}

const breakGlassSweepConcurrency = 8

func loadInstancesAnyStateMap(ctx context.Context, q *sqlc.Queries, grants []sqlc.BreakGlassGrant) (map[[2]string]sqlc.AgentInstance, error) {
	out := make(map[[2]string]sqlc.AgentInstance, len(grants))
	if len(grants) == 0 {
		return out, nil
	}
	tenantIDs := make([]string, 0, len(grants))
	instanceIDs := make([]string, 0, len(grants))
	seen := make(map[[2]string]struct{}, len(grants))
	for _, g := range grants {
		k := [2]string{g.TenantID, g.InstanceID}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		tenantIDs = append(tenantIDs, g.TenantID)
		instanceIDs = append(instanceIDs, g.InstanceID)
	}
	rows, err := q.ListInstancesAnyStateByTenantAndIDs(ctx, sqlc.ListInstancesAnyStateByTenantAndIDsParams{
		TenantIds:   tenantIDs,
		InstanceIds: instanceIDs,
	})
	if err != nil {
		return nil, err
	}
	for _, inst := range rows {
		out[[2]string{inst.TenantID, inst.ID}] = inst
	}
	return out, nil
}

func (s *BreakGlassService) sendMails(ctx context.Context, notices []*pendingNotice) {
	if len(notices) == 0 || !s.notifier.MailEnabled() {
		return
	}
	msgs := make([]notify.TemplateMessage, 0, len(notices))
	for _, n := range notices {
		if n != nil {
			msgs = append(msgs, notify.TemplateMessage{
				To:     n.to,
				Locale: n.locale,
				Key:    n.key,
				Data:   n.data,
			})
		}
	}
	if len(msgs) == 0 {
		return
	}
	if err := s.notifier.SendTemplateMany(ctx, msgs); err != nil && s.logger != nil {
		s.logger.DebugContext(ctx, "break-glass mail not sent", "error", err)
	}
}

func (s *BreakGlassService) Sweep(ctx context.Context, now time.Time) error {
	var (
		ended   []sqlc.BreakGlassGrant
		notices []*pendingNotice
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		notices = nil
		var err error
		if ended, err = q.ExpireBreakGlassGrants(ctx, ts(now)); err != nil {
			return err
		}
		if len(ended) == 0 {
			return nil
		}
		instByKey, err := loadInstancesAnyStateMap(ctx, q, ended)
		if err != nil {
			return err
		}
		var usersByID map[string]sqlc.User
		if s.notifier != nil {
			userIDs := make([]string, 0, len(ended))
			seenUser := make(map[string]struct{}, len(ended))
			addUser := func(id string) {
				if _, ok := seenUser[id]; ok {
					return
				}
				seenUser[id] = struct{}{}
				userIDs = append(userIDs, id)
			}
			for _, g := range ended {
				addUser(g.RequesterID)
				if g.Kind == domain.GrantKindShare {
					addUser(g.OwnerID)
				}
			}
			users, err := q.ListUsersByIDs(ctx, userIDs)
			if err != nil {
				return err
			}
			usersByID = make(map[string]sqlc.User, len(users))
			for _, u := range users {
				usersByID[u.ID] = u
			}
		}

		type notifGroupKey struct {
			tenantID string
			typ      string
		}
		type notifGroup struct {
			key  notifGroupKey
			rows []notificationBatchRow
		}
		var (
			notifGroups   []notifGroup
			notifGroupIdx map[notifGroupKey]int
		)
		if s.notifier != nil {
			notifGroupIdx = make(map[notifGroupKey]int, 4)
			notices = make([]*pendingNotice, 0, len(ended))
		}
		auditEntries := make([]audit.Entry, 0, len(ended))

		for _, g := range ended {
			inst, ok := instByKey[[2]string{g.TenantID, g.InstanceID}]
			if !ok {
				if s.logger != nil {
					s.logger.WarnContext(ctx, "break-glass expired grant references missing instance", "grant_id", g.ID, "instance_id", g.InstanceID)
				}
				inst = sqlc.AgentInstance{ID: g.InstanceID, TenantID: g.TenantID, State: string(domain.StatePurged)}
			}
			key, action := "break_glass_expired", "expireBreakGlassGrant"
			if g.Status == domain.BreakGlassDenied {
				key, action = "break_glass_approval_timeout", "timeoutBreakGlassGrant"
			}
			if s.notifier != nil {
				reqUser, ok := usersByID[g.RequesterID]
				if !ok {
					return pgx.ErrNoRows
				}
				var ownerUser sqlc.User
				if g.Kind == domain.GrantKindShare {
					ownerUser, ok = usersByID[g.OwnerID]
					if !ok {
						return pgx.ErrNoRows
					}
				}
				nKey := noticeKey(g, key)
				row, notice, err := s.buildBreakGlassNotification(g, inst, reqUser, reqUser, ownerUser, nKey)
				if err != nil {
					return err
				}
				gk := notifGroupKey{tenantID: g.TenantID, typ: "break_glass." + nKey}
				idx, exists := notifGroupIdx[gk]
				if !exists {
					idx = len(notifGroups)
					notifGroupIdx[gk] = idx
					notifGroups = append(notifGroups, notifGroup{key: gk})
				}
				notifGroups[idx].rows = append(notifGroups[idx].rows, row)
				notices = append(notices, notice)
			}
			auditEntries = append(auditEntries, audit.Entry{
				TenantID: g.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
				Action: action, ResourceType: "instance", ResourceID: g.InstanceID, Params: map[string]any{"grant_id": g.ID},
			})
		}
		for _, grp := range notifGroups {
			if err := createNotificationsBatch(ctx, q, text(grp.key.tenantID), grp.key.typ, ts(now), grp.rows); err != nil {
				return err
			}
		}
		if s.audit == nil {
			return errors.New("grant audit unavailable")
		}
		return s.audit.RecordBatch(ctx, q, auditEntries)
	})
	if err != nil {
		return fmt.Errorf("expire break-glass grants: %w", err)
	}
	s.sendMails(ctx, notices)

	var (
		disqualified     []sqlc.ListDisqualifiedActiveBreakGlassGrantsRow
		pending          []sqlc.BreakGlassGrant
		pendingInstByKey map[[2]string]sqlc.AgentInstance
		qualificationErr error
	)
	prefetchErr := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var err error
			disqualified, err = q.ListDisqualifiedActiveBreakGlassGrants(ctx, sqlc.ListDisqualifiedActiveBreakGlassGrantsParams{
				Now: ts(now), AfterID: "", MaxRows: breakGlassQualificationBatchSize,
			})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			pending, err = q.ListBreakGlassSessionsToRevoke(ctx)
			return err
		},
	)
	if prefetchErr != nil || len(disqualified) > 0 {
		pending = nil
		if prefetchErr != nil {
			disqualified = nil
			qualificationErr = s.sweepActiveQualifications(ctx, now)
		} else {
			qualificationErr = s.sweepActiveQualificationsFromPage(ctx, now, disqualified)
		}
		if err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			pending, err = q.ListBreakGlassSessionsToRevoke(ctx)
			if err != nil || len(pending) == 0 {
				return err
			}
			pendingInstByKey, err = loadInstancesAnyStateMap(ctx, q, pending)
			return err
		}); err != nil {
			return fmt.Errorf("list break-glass sessions to revoke: %w", err)
		}
	} else if len(pending) > 0 {
		if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			pendingInstByKey, err = loadInstancesAnyStateMap(ctx, q, pending)
			return err
		}); err != nil {
			return fmt.Errorf("list break-glass sessions to revoke: %w", err)
		}
	}
	s.revokePendingSessions(ctx, pending, pendingInstByKey)
	return qualificationErr
}

func (s *BreakGlassService) revokePendingSessions(ctx context.Context, pending []sqlc.BreakGlassGrant, pendingInstByKey map[[2]string]sqlc.AgentInstance) {
	if len(pending) == 1 {
		g := pending[0]
		inst, ok := pendingInstByKey[[2]string{g.TenantID, g.InstanceID}]
		if !ok {
			if s.logger != nil {
				s.logger.WarnContext(ctx, "break-glass revoke sessions references missing instance", "grant_id", g.ID, "instance_id", g.InstanceID)
			}
			inst = sqlc.AgentInstance{ID: g.InstanceID, TenantID: g.TenantID, State: string(domain.StatePurged)}
		}
		s.revokeSessions(ctx, g, inst)
	} else if len(pending) > 1 {
		var eg errgroup.Group
		eg.SetLimit(breakGlassSweepConcurrency)
		for _, g := range pending {
			grant := g
			inst, ok := pendingInstByKey[[2]string{grant.TenantID, grant.InstanceID}]
			if !ok {
				if s.logger != nil {
					s.logger.WarnContext(ctx, "break-glass revoke sessions references missing instance", "grant_id", grant.ID, "instance_id", grant.InstanceID)
				}
				inst = sqlc.AgentInstance{ID: grant.InstanceID, TenantID: grant.TenantID, State: string(domain.StatePurged)}
			}
			eg.Go(func() error {
				s.revokeSessions(ctx, grant, inst)
				return nil
			})
		}
		_ = eg.Wait()
	}
}

const breakGlassQualificationBatchSize = 200

func (s *BreakGlassService) sweepActiveQualifications(ctx context.Context, now time.Time) error {
	return s.sweepActiveQualificationsFromPage(ctx, now, nil)
}

func (s *BreakGlassService) sweepActiveQualificationsFromPage(ctx context.Context, now time.Time, firstPage []sqlc.ListDisqualifiedActiveBreakGlassGrantsRow) error {
	afterID := ""
	var firstErr error
	useFirstPage := firstPage != nil
	for {
		var rows []sqlc.ListDisqualifiedActiveBreakGlassGrantsRow
		if useFirstPage {
			rows = firstPage
			useFirstPage = false
		} else {
			if err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
				var err error
				rows, err = q.ListDisqualifiedActiveBreakGlassGrants(ctx, sqlc.ListDisqualifiedActiveBreakGlassGrantsParams{
					Now: ts(now), AfterID: afterID, MaxRows: breakGlassQualificationBatchSize,
				})
				return err
			}); err != nil {
				return err
			}
		}
		if len(rows) == 0 {
			return firstErr
		}
		notices := make([]*pendingNotice, 0, len(rows))
		for _, row := range rows {
			var notice *pendingNotice
			err := s.store.WithScope(ctx, store.Scope{TenantID: row.TenantID}, func(q *sqlc.Queries) error {
				g, err := q.GetBreakGlassGrantForUpdate(ctx, sqlc.GetBreakGlassGrantForUpdateParams(row))
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				if g.Status != domain.BreakGlassActive {
					return nil
				}
				currentTime := s.clock.Now()
				if currentTime.Before(now) {
					currentTime = now
				}
				if !g.ExpiresAt.Valid || !g.ExpiresAt.Time.After(currentTime) {
					return nil
				}
				inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: g.TenantID, ID: g.InstanceID})
				if err != nil {
					return err
				}
				if !validGrantIdentity(g) {
					return errors.New("invalid grant identity")
				}
				var cachedUsers map[string]sqlc.User
				ok := inst.OwnerID == g.OwnerID && inst.ProjectID == g.ProjectID && inst.State != string(domain.StatePurged)
				if ok {
					ok, cachedUsers, err = grantStillAuthorizedWithUsers(ctx, q, g)
				}
				if err != nil || ok {
					return err
				}
				out, err := q.RevokeBreakGlassGrant(ctx, sqlc.RevokeBreakGlassGrantParams{
					TenantID: row.TenantID, ID: row.ID, Now: ts(currentTime),
				})
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				if notice, err = s.notifyUserWithCache(ctx, q, out, inst, out.RequesterID, noticeKey(out, "break_glass_revoked"), now, cachedUsers); err != nil {
					return err
				}
				if s.audit == nil {
					return errors.New("grant audit unavailable")
				}
				return s.audit.Record(ctx, q, audit.Entry{
					TenantID: out.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
					Action: "revokeBreakGlassGrant", ResourceType: "instance", ResourceID: out.InstanceID,
					Params: map[string]any{"grant_id": out.ID, "kind": out.Kind, "reason": "qualification_lost"},
				})
			})
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("recheck grant %s: %w", row.ID, err)
				}
				continue
			}
			if notice != nil {
				notices = append(notices, notice)
			}
		}
		s.sendMails(ctx, notices)
		afterID = rows[len(rows)-1].ID
		if len(rows) < breakGlassQualificationBatchSize {
			return firstErr
		}
	}
}

const (
	breakGlassLegacyResweepDelay = 5*time.Minute + 30*time.Second
	breakGlassRevokeBaseBackoff  = 30 * time.Second
	breakGlassRevokeMaxBackoff   = 30 * time.Minute
)

func breakGlassRevokeBackoff(attempts int32) time.Duration {
	if attempts <= 1 {
		return breakGlassRevokeBaseBackoff
	}
	shift := min(attempts-1, 6)
	return min(breakGlassRevokeBaseBackoff<<shift, breakGlassRevokeMaxBackoff)
}

func runtimeRevocationSupport(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (v2 bool, err error) {
	rtID := effectiveInstanceRuntimeVersionID(inst)
	if rtID == "" {
		return false, errors.New("missing runtime version")
	}
	rv, err := q.GetRuntimeVersionByID(ctx, rtID)
	if err != nil {
		return false, err
	}
	if !rv.ControlledAccessV2Known && !rv.ControlledAccessV2 {
		return false, errors.New("unknown runtime revocation support")
	}
	return rv.ControlledAccessV2, nil
}

func (s *BreakGlassService) revokeSessions(ctx context.Context, g sqlc.BreakGlassGrant, inst sqlc.AgentInstance) {
	now := s.clock.Now()
	scheduleBackoff := func() {
		attempts := g.RevokeAttempts + 1
		nextAt := now.Add(breakGlassRevokeBackoff(attempts))
		if berr := s.store.WithScope(ctx, store.Scope{TenantID: g.TenantID}, func(q *sqlc.Queries) error {
			return q.AdvanceBreakGlassRevokeBackoff(ctx, sqlc.AdvanceBreakGlassRevokeBackoffParams{
				TenantID:        g.TenantID,
				ID:              g.ID,
				Attempts:        attempts,
				NextAttemptAt:   ts(nextAt),
				ExpectedRevoked: g.SessionsRevoked,
			})
		}); berr != nil && s.logger != nil {
			s.logger.WarnContext(ctx, "advance break-glass revoke backoff", "grant_id", g.ID, "error", berr)
		}
	}
	if g.TenantID != inst.TenantID || g.InstanceID != inst.ID || !validGrantIdentity(g) {
		scheduleBackoff()
		return
	}
	var v2 bool
	switch inst.State {
	case string(domain.StatePurged):
	case string(domain.StateRunning):
		if s.runtime == nil {
			if s.logger != nil {
				s.logger.WarnContext(ctx, "break-glass runtime revoker unavailable; deferring revocation",
					"grant_id", g.ID, "instance_id", inst.ID)
			}
			scheduleBackoff()
			return
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: g.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			v2, err = runtimeRevocationSupport(ctx, q, inst)
			return err
		}); err != nil {
			scheduleBackoff()
			return
		}
		if err := s.runtime.RevokeBreakGlassSessions(ctx, inst, grantLabel(g)); err != nil {
			if s.logger != nil {
				s.logger.WarnContext(ctx, "revoke break-glass sessions", "grant_id", g.ID, "instance_id", inst.ID, "error", err)
			}
			scheduleBackoff()
			return
		}
	default:
		if s.logger != nil {
			s.logger.DebugContext(ctx, "deferring break-glass session revocation while instance is offline",
				"grant_id", g.ID, "instance_id", inst.ID, "state", inst.State)
		}
		scheduleBackoff()
		return
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: g.TenantID}, func(q *sqlc.Queries) error {
		var legacyResweepAfter pgtype.Timestamptz
		if inst.State == string(domain.StateRunning) && !g.SessionsRevoked && !v2 {
			legacyResweepAfter = ts(now.Add(breakGlassLegacyResweepDelay))
		}
		return q.MarkBreakGlassSessionsRevokedWithLegacyResweep(ctx, sqlc.MarkBreakGlassSessionsRevokedWithLegacyResweepParams{
			TenantID:           g.TenantID,
			ID:                 g.ID,
			ExpectedRevoked:    g.SessionsRevoked,
			LegacyResweepAfter: legacyResweepAfter,
		})
	}); err != nil && s.logger != nil {
		s.logger.WarnContext(ctx, "mark break-glass sessions revoked", "grant_id", g.ID, "error", err)
	}
}

func (s *BreakGlassService) buildBreakGlassNotification(
	g sqlc.BreakGlassGrant,
	inst sqlc.AgentInstance,
	user, requester, owner sqlc.User,
	key string,
) (notificationBatchRow, *pendingNotice, error) {
	locale := i18n.Resolve(user.Locale.String)
	data := map[string]any{
		"Instance": inst.Name, "Requester": requester.Name, "RequesterEmail": requester.Email, "Reason": g.Reason,
		"Minutes": g.DurationMinutes, "URL": s.notifier.Link("/admin/break-glass/" + g.ID + "?tenant=" + url.QueryEscape(g.TenantID)),
	}
	if g.Kind == domain.GrantKindShare {
		data["URL"] = s.notifier.Link("/break-glass/" + g.ID + "?tenant=" + url.QueryEscape(g.TenantID))
		data["Owner"] = owner.Name
	}
	if g.ExpiresAt.Valid {
		data["ExpiresAt"] = g.ExpiresAt.Time.UTC().Format("2006-01-02 15:04 UTC")
	}
	if g.ApprovalDeadline.Valid {
		data["Deadline"] = g.ApprovalDeadline.Time.UTC().Format("2006-01-02 15:04 UTC")
	}
	title, body, err := s.notifier.Render(key, locale, data)
	if err != nil {
		return notificationBatchRow{}, nil, err
	}
	ref, err := json.Marshal(map[string]string{"grant_id": g.ID, "instance_id": g.InstanceID})
	if err != nil {
		return notificationBatchRow{}, nil, err
	}
	row := notificationBatchRow{
		id:     ids.New(ids.Notification),
		userID: user.ID,
		title:  title,
		body:   body,
		data:   ref,
	}
	return row, &pendingNotice{to: user.Email, locale: locale, key: key, data: data}, nil
}

func (s *BreakGlassService) notifyUser(ctx context.Context, q *sqlc.Queries, g sqlc.BreakGlassGrant, inst sqlc.AgentInstance,
	userID, key string, now time.Time,
) (*pendingNotice, error) {
	return s.notifyUserWithCache(ctx, q, g, inst, userID, key, now, nil)
}

func (s *BreakGlassService) notifyUserWithCache(ctx context.Context, q *sqlc.Queries, g sqlc.BreakGlassGrant, inst sqlc.AgentInstance,
	userID, key string, now time.Time, cachedUsers map[string]sqlc.User,
) (*pendingNotice, error) {
	if s.notifier == nil {
		return nil, nil
	}
	loadUser := func(id string) (sqlc.User, error) {
		if u, ok := cachedUsers[id]; ok {
			return u, nil
		}
		u, err := q.GetUser(ctx, id)
		if err != nil {
			return sqlc.User{}, err
		}
		if cachedUsers == nil {
			cachedUsers = make(map[string]sqlc.User, 3)
		}
		cachedUsers[id] = u
		return u, nil
	}
	user, err := loadUser(userID)
	if err != nil {
		return nil, err
	}
	requester, err := loadUser(g.RequesterID)
	if err != nil {
		return nil, err
	}
	var owner sqlc.User
	if g.Kind == domain.GrantKindShare {
		owner, err = loadUser(g.OwnerID)
		if err != nil {
			return nil, err
		}
	}
	row, notice, err := s.buildBreakGlassNotification(g, inst, user, requester, owner, key)
	if err != nil {
		return nil, err
	}
	if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID: row.id, UserID: row.userID, TenantID: text(g.TenantID), Type: "break_glass." + key,
		Title: row.title, Body: row.body, Data: row.data, CreatedAt: ts(now),
	}); err != nil {
		return nil, err
	}
	return notice, nil
}

func (s *BreakGlassService) sendMail(ctx context.Context, n *pendingNotice) {
	if n == nil || !s.notifier.MailEnabled() {
		return
	}
	if err := s.notifier.SendTemplate(ctx, n.to, n.locale, n.key, n.data); err != nil {
		if s.logger != nil {
			s.logger.DebugContext(ctx, "break-glass mail not sent", "template", n.key, "error", err)
		}
	}
}

func enrichBreakGlassView(ctx context.Context, q *sqlc.Queries, tenantID string, v BreakGlassGrantView) BreakGlassGrantView {
	views := []BreakGlassGrantView{v}
	enrichBreakGlassViews(ctx, q, tenantID, views)
	return views[0]
}

func collectBreakGlassEnrichmentIDs(views []BreakGlassGrantView) (instIDs, projIDs, userIDs []string) {
	instIDs = make([]string, 0, len(views))
	projIDs = make([]string, 0, len(views))
	userIDs = make([]string, 0, len(views))
	seenInst := make(map[string]struct{}, len(views))
	seenProj := make(map[string]struct{}, len(views))
	seenUser := make(map[string]struct{}, len(views))
	for i := range views {
		v := &views[i]
		if v.InstanceID != "" {
			if _, ok := seenInst[v.InstanceID]; !ok {
				seenInst[v.InstanceID] = struct{}{}
				instIDs = append(instIDs, v.InstanceID)
			}
		}
		if v.ProjectID != "" {
			if _, ok := seenProj[v.ProjectID]; !ok {
				seenProj[v.ProjectID] = struct{}{}
				projIDs = append(projIDs, v.ProjectID)
			}
		}
		if v.RequesterID != "" {
			if _, ok := seenUser[v.RequesterID]; !ok {
				seenUser[v.RequesterID] = struct{}{}
				userIDs = append(userIDs, v.RequesterID)
			}
		}
	}
	return instIDs, projIDs, userIDs
}

func applyBreakGlassEnrichment(views []BreakGlassGrantView, instances, projects map[string]string, users map[string]sqlc.User) {
	for i := range views {
		v := &views[i]
		v.InstanceName = instances[v.InstanceID]
		v.ProjectName = projects[v.ProjectID]
		if u, ok := users[v.RequesterID]; ok {
			v.RequesterName, v.RequesterEmail = u.Name, u.Email
		}
	}
}

func enrichBreakGlassViews(ctx context.Context, q *sqlc.Queries, tenantID string, views []BreakGlassGrantView) {
	if len(views) == 0 {
		return
	}
	instIDs, projIDs, userIDs := collectBreakGlassEnrichmentIDs(views)
	instances := make(map[string]string, len(instIDs))
	if len(instIDs) > 0 {
		if rows, err := q.ListInstanceNamesByIDs(ctx, sqlc.ListInstanceNamesByIDsParams{TenantID: tenantID, Ids: instIDs}); err == nil {
			for _, r := range rows {
				instances[r.ID] = r.Name
			}
		}
	}
	projects := make(map[string]string, len(projIDs))
	if len(projIDs) > 0 {
		if rows, err := q.ListProjectNamesByIDs(ctx, sqlc.ListProjectNamesByIDsParams{TenantID: tenantID, Ids: projIDs}); err == nil {
			for _, r := range rows {
				projects[r.ID] = r.Name
			}
		}
	}
	users := make(map[string]sqlc.User, len(userIDs))
	if len(userIDs) > 0 {
		if rows, err := q.ListUsersByIDs(ctx, userIDs); err == nil {
			for _, u := range rows {
				users[u.ID] = u
			}
		}
	}
	applyBreakGlassEnrichment(views, instances, projects, users)
}

func (s *BreakGlassService) enrichViews(ctx context.Context, scope store.Scope, views []BreakGlassGrantView) {
	if len(views) == 0 {
		return
	}
	scope.ReadOnly = true
	instIDs, projIDs, userIDs := collectBreakGlassEnrichmentIDs(views)
	if len(instIDs) == 0 && len(projIDs) == 0 && len(userIDs) == 0 {
		return
	}
	var (
		instRows []sqlc.ListInstanceNamesByIDsRow
		projRows []sqlc.ListProjectNamesByIDsRow
		userRows []sqlc.User
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 3)
	if len(instIDs) > 0 {
		steps = append(steps, func(q *sqlc.Queries) error {
			rows, err := q.ListInstanceNamesByIDs(ctx, sqlc.ListInstanceNamesByIDsParams{TenantID: scope.TenantID, Ids: instIDs})
			if err != nil {
				return err
			}
			instRows = rows
			return nil
		})
	}
	if len(projIDs) > 0 {
		steps = append(steps, func(q *sqlc.Queries) error {
			rows, err := q.ListProjectNamesByIDs(ctx, sqlc.ListProjectNamesByIDsParams{TenantID: scope.TenantID, Ids: projIDs})
			if err != nil {
				return err
			}
			projRows = rows
			return nil
		})
	}
	if len(userIDs) > 0 {
		steps = append(steps, func(q *sqlc.Queries) error {
			rows, err := q.ListUsersByIDs(ctx, userIDs)
			if err != nil {
				return err
			}
			userRows = rows
			return nil
		})
	}

	instances := make(map[string]string, len(instIDs))
	projects := make(map[string]string, len(projIDs))
	users := make(map[string]sqlc.User, len(userIDs))
	if err := withScopeReadBatch(ctx, s.store, scope, steps...); err == nil {
		for _, r := range instRows {
			instances[r.ID] = r.Name
		}
		for _, r := range projRows {
			projects[r.ID] = r.Name
		}
		for _, u := range userRows {
			users[u.ID] = u
		}
	} else if ctx.Err() == nil {
		if len(instIDs) > 0 {
			_ = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				rows, err := q.ListInstanceNamesByIDs(ctx, sqlc.ListInstanceNamesByIDsParams{TenantID: scope.TenantID, Ids: instIDs})
				if err != nil {
					return err
				}
				for _, r := range rows {
					instances[r.ID] = r.Name
				}
				return nil
			})
		}
		if len(projIDs) > 0 {
			_ = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				rows, err := q.ListProjectNamesByIDs(ctx, sqlc.ListProjectNamesByIDsParams{TenantID: scope.TenantID, Ids: projIDs})
				if err != nil {
					return err
				}
				for _, r := range rows {
					projects[r.ID] = r.Name
				}
				return nil
			})
		}
		if len(userIDs) > 0 {
			_ = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
				rows, err := q.ListUsersByIDs(ctx, userIDs)
				if err != nil {
					return err
				}
				for _, u := range rows {
					users[u.ID] = u
				}
				return nil
			})
		}
	}
	applyBreakGlassEnrichment(views, instances, projects, users)
}
