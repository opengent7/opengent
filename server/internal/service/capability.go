package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/capability/magpiemarket"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	SkillProbeRateLimitPerMinute   = 10
	MCPTestRateLimitPerMinute      = 10
	onlineMarketRateLimitPerMinute = 30
)

type PGCapabilityProbeLimiter struct {
	store  Store
	bucket string
	limit  int
	period time.Duration
	clock  clock.Clock
}

func NewPGCapabilityProbeLimiter(s Store, clk clock.Clock, bucket string, limit int) *PGCapabilityProbeLimiter {
	if clk == nil {
		clk = clock.Real{}
	}
	if limit <= 0 {
		limit = SkillProbeRateLimitPerMinute
	}
	return &PGCapabilityProbeLimiter{store: s, bucket: bucket, limit: limit, period: time.Minute, clock: clk}
}

func (l *PGCapabilityProbeLimiter) AllowN(ctx context.Context, tenantID string, cost int) (bool, time.Duration, error) {
	if cost <= 0 {
		cost = 1
	}
	if cost > l.limit {
		return false, l.period, nil
	}
	now := l.clock.Now().UTC()
	var allowed bool
	var retry time.Duration
	err := l.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if err := q.EnsureCapabilityProbeBucket(ctx, sqlc.EnsureCapabilityProbeBucketParams{
			TenantID:    tenantID,
			Bucket:      l.bucket,
			WindowStart: ts(time.Unix(0, 0).UTC()),
		}); err != nil {
			return err
		}
		row, err := q.GetCapabilityProbeBucketForUpdate(ctx, sqlc.GetCapabilityProbeBucketForUpdateParams{
			TenantID: tenantID,
			Bucket:   l.bucket,
		})
		if err != nil {
			return err
		}
		if !row.WindowStart.Valid || now.Sub(row.WindowStart.Time) >= l.period {
			if err := q.UpsertCapabilityProbeBucket(ctx, sqlc.UpsertCapabilityProbeBucketParams{
				TenantID: tenantID, Bucket: l.bucket, WindowStart: ts(now), UsedCount: int32(cost), UpdatedAt: ts(now), //nolint:gosec // cost <= limit
			}); err != nil {
				return err
			}
			allowed = true
			return nil
		}
		used := int(row.UsedCount)
		if used+cost > l.limit {
			retry = row.WindowStart.Time.Add(l.period).Sub(now)
			if retry < 0 {
				retry = 0
			}
			allowed = false
			return nil
		}
		if err := q.UpsertCapabilityProbeBucket(ctx, sqlc.UpsertCapabilityProbeBucketParams{
			TenantID: tenantID, Bucket: l.bucket, WindowStart: row.WindowStart, UsedCount: int32(used + cost), UpdatedAt: ts(now), //nolint:gosec // bounded by limit
		}); err != nil {
			return err
		}
		allowed = true
		return nil
	})
	return allowed, retry, err
}

type GitFetcher interface {
	Fetch(ctx context.Context, src capability.GitSource, agent string) (capability.Files, string, error)
	Probe(ctx context.Context, src capability.GitSource) ([]capability.SkillCandidate, string, bool, error)
	FetchMulti(ctx context.Context, src capability.GitSource, paths []string) (map[string]capability.FetchedPath, string, error)
}

type CapabilityService struct {
	store                Store
	audit                *audit.Recorder
	box                  *secret.Box
	git                  GitFetcher
	sync                 CapabilitySyncer
	egress               EgressAllower
	mcpTester            MCPServerTester
	mcpTestLimiter       ProbeLimiter
	skillProbeLimiter    ProbeLimiter
	onlineMarketLimiter  ProbeLimiter
	oauthCallbackLimiter Limiter
	onlineMarketplace    *magpiemarket.OnlineClient
	oauthHTTPClient      *http.Client
	zipCacheOnce         sync.Once
	zipCache             *capZipLRU
	logger               *slog.Logger
}

func NewCapabilityService(s Store, rec *audit.Recorder, box *secret.Box, git GitFetcher, logger *slog.Logger) *CapabilityService {
	return &CapabilityService{
		store:                s,
		audit:                rec,
		box:                  box,
		git:                  git,
		mcpTestLimiter:       memoryProbeLimiter{mem: ratelimit.NewMemory(MCPTestRateLimitPerMinute, time.Minute, clock.Real{})},
		skillProbeLimiter:    memoryProbeLimiter{mem: ratelimit.NewMemory(SkillProbeRateLimitPerMinute, time.Minute, clock.Real{})},
		onlineMarketLimiter:  memoryProbeLimiter{mem: ratelimit.NewMemory(onlineMarketRateLimitPerMinute, time.Minute, clock.Real{})},
		oauthCallbackLimiter: ratelimit.NewMemory(20, time.Minute, clock.Real{}),
		zipCache:             newCapZipLRU(capZipCacheMaxBytes, capZipCacheMaxEntries),
		logger:               logger,
	}
}

func (s *CapabilityService) getZipCache() *capZipLRU {
	if s.zipCache != nil {
		return s.zipCache
	}
	s.zipCacheOnce.Do(func() {
		if s.zipCache == nil {
			s.zipCache = newCapZipLRU(capZipCacheMaxBytes, capZipCacheMaxEntries)
		}
	})
	return s.zipCache
}

func (s *CapabilityService) SetMCPTestLimiter(l ProbeLimiter) {
	if l != nil {
		s.mcpTestLimiter = l
	}
}

func (s *CapabilityService) SetSkillProbeLimiter(l ProbeLimiter) {
	if l != nil {
		s.skillProbeLimiter = l
	}
}

func (s *CapabilityService) SetOnlineMarketplace(c *magpiemarket.OnlineClient) {
	s.onlineMarketplace = c
}

func (s *CapabilityService) SetOAuthCallbackLimiter(l Limiter) {
	if l != nil {
		s.oauthCallbackLimiter = l
	}
}

func (s *CapabilityService) allowSkillProbe(ctx context.Context, tenantID string) error {
	if s.skillProbeLimiter == nil {
		return nil
	}
	ok, retry, err := s.skillProbeLimiter.AllowN(ctx, tenantID, 1)
	if err != nil {
		return fmt.Errorf("skill probe rate limit: %w", err)
	}
	if !ok {
		return errs.New(errs.CodeRateLimited, "too many skill probe or git import requests; please retry shortly").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	return nil
}

func (s *CapabilityService) allowOnlineMarket(ctx context.Context, tenantID string) bool {
	if s.onlineMarketLimiter == nil {
		return true
	}
	ok, _, err := s.onlineMarketLimiter.AllowN(ctx, tenantID, 1)
	return err == nil && ok
}

type capAccess struct {
	tenantID    string
	tx          pgx.Tx
	p           authz.Principal
	actorRole   string
	tenantAdmin bool
	roles       map[string]string
}

func (s *CapabilityService) withAccess(ctx context.Context, fn func(q *sqlc.Queries, a capAccess) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return err
	}
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		a := capAccess{tenantID: sc.TenantID, tx: tx, p: p, actorRole: sc.ActorRole(), tenantAdmin: authz.CanTenant(p, authz.CapabilityManage) == nil, roles: map[string]string{}}
		rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			a.roles[r.ProjectID] = r.Role
		}
		return fn(q, a)
	})
}

func (a capAccess) visible(scope, projectID, status string) bool {
	if a.tenantAdmin {
		return true
	}
	if scope == "project" && a.roles[projectID] == "" {
		return false
	}
	if status == domain.CapabilityBlocked {
		return scope == "project" && a.roles[projectID] == authz.ProjectAdmin
	}
	return true
}

func (a capAccess) canManage(scope, projectID string) error {
	if scope == "tenant" {
		return authz.CanTenant(a.p, authz.CapabilityManage)
	}
	return authz.CanProject(a.p, a.roles[projectID], authz.ProjectManageCapabilities)
}

func capabilityReadAccess(ctx context.Context) (capAccess, store.Scope, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return capAccess{}, store.Scope{}, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return capAccess{}, store.Scope{}, err
	}
	a := capAccess{
		tenantID:    sc.TenantID,
		p:           p,
		actorRole:   sc.ActorRole(),
		tenantAdmin: authz.CanTenant(p, authz.CapabilityManage) == nil,
		roles:       map[string]string{},
	}
	return a, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, nil
}

func appendCapabilityReadAuthSteps(
	ctx context.Context,
	steps []func(q *sqlc.Queries) error,
	a *capAccess,
	projectID string,
) []func(q *sqlc.Queries) error {
	if !a.tenantAdmin {
		steps = append(steps, func(q *sqlc.Queries) error {
			rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{
				TenantID: a.tenantID, UserID: a.p.UserID,
			})
			if err != nil {
				return err
			}
			for _, r := range rows {
				a.roles[r.ProjectID] = r.Role
			}
			return nil
		})
	}
	if projectID != "" {
		steps = append(steps,
			func(q *sqlc.Queries) error {
				if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: a.tenantID, ID: projectID}); err != nil {
					return notFoundOr(err, "project")
				}
				return nil
			},
			func(q *sqlc.Queries) error {
				role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: a.tenantID, ProjectID: projectID, UserID: a.p.UserID,
				})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				return authz.CanProject(a.p, role, authz.ProjectRead)
			},
		)
	}
	return steps
}

func sortedRoleProjectIDs(roles map[string]string) []string {
	if len(roles) == 0 {
		return nil
	}
	out := make([]string, 0, len(roles))
	for id := range roles {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func newEmptyCapProjectModes() capProjectModes {
	return capProjectModes{tenant: capModes{}, projects: map[string]capModes{}}
}

func buildProjectModes(rows []sqlc.CapabilityAssignment, projectIDs []string) capProjectModes {
	out := newEmptyCapProjectModes()
	for _, id := range projectIDs {
		out.projects[id] = capModes{}
	}
	for _, r := range rows {
		key := capKey(r.CapabilityType, r.CapabilityID)
		if r.ProjectID == "" {
			m := out.tenant[key]
			m.Tenant = r.Mode
			out.tenant[key] = m
			continue
		}
		if pm, ok := out.projects[r.ProjectID]; ok {
			m := pm[key]
			m.Project = r.Mode
			pm[key] = m
		}
	}
	return out
}

func buildDisplayModes(rows []sqlc.CapabilityAssignment, projectID string) capModes {
	out := capModes{}
	for _, r := range rows {
		m := out[capKey(r.CapabilityType, r.CapabilityID)]
		switch r.ProjectID {
		case "":
			m.Tenant = r.Mode
		case projectID:
			m.Project = r.Mode
		}
		out[capKey(r.CapabilityType, r.CapabilityID)] = m
	}
	return out
}

func listCapabilitiesBatched[Row, Extra, View any](
	ctx context.Context, s *CapabilityService, projectID, op string,
	fetch func(q *sqlc.Queries, tenantID string) ([]Row, error),
	fetchExtra func(q *sqlc.Queries, tenantID string) (Extra, error),
	keep func(a capAccess, r Row, projectModes capProjectModes) bool,
	toViews func(a capAccess, rows []Row, modes capModes, extra Extra) ([]View, error),
) ([]View, error) {
	a, readScope, err := capabilityReadAccess(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	var (
		rows       []Row
		assignRows []sqlc.CapabilityAssignment
		extra      Extra
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 6)
	steps = appendCapabilityReadAuthSteps(ctx, steps, &a, projectID)
	steps = append(steps, func(q *sqlc.Queries) error {
		r, err := fetch(q, a.tenantID)
		if err != nil {
			return err
		}
		rows = r
		return nil
	})
	if !a.tenantAdmin && projectID != "" {
		projectIDs := []string{projectID}
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
				TenantID: a.tenantID, ProjectIds: projectIDs,
			})
			if err != nil {
				return err
			}
			assignRows = r
			return nil
		})
	} else {
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{
				TenantID: a.tenantID, ProjectID: projectID,
			})
			if err != nil {
				return err
			}
			assignRows = r
			return nil
		})
	}
	if fetchExtra != nil {
		steps = append(steps, func(q *sqlc.Queries) error {
			e, err := fetchExtra(q, a.tenantID)
			if err != nil {
				return err
			}
			extra = e
			return nil
		})
	}

	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	displayModes := buildDisplayModes(assignRows, projectID)
	projectModes := newEmptyCapProjectModes()
	if !a.tenantAdmin {
		if projectID != "" {
			projectModes = buildProjectModes(assignRows, []string{projectID})
		} else if memberProjects := sortedRoleProjectIDs(a.roles); len(memberProjects) > 0 {
			var memberAssignRows []sqlc.CapabilityAssignment
			if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
				r, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
					TenantID: a.tenantID, ProjectIds: memberProjects,
				})
				if err != nil {
					return err
				}
				memberAssignRows = r
				return nil
			}); err != nil {
				return nil, fmt.Errorf("%s: %w", op, err)
			}
			projectModes = buildProjectModes(memberAssignRows, memberProjects)
		}
	}

	var kept []Row
	for _, r := range rows {
		if keep(a, r, projectModes) {
			kept = append(kept, r)
		}
	}
	out, err := toViews(a, kept, displayModes, extra)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	return out, nil
}

func getCapabilityBatched[Row, Extra, View any](
	ctx context.Context, s *CapabilityService, resource, op string,
	fetch func(q *sqlc.Queries, tenantID string) (Row, error),
	meta func(Row) (entry domain.CapabilityEntry, id string),
	preVisible func(a capAccess, r Row) bool,
	fetchExtra func(q *sqlc.Queries, tenantID string) (Extra, error),
	toView func(a capAccess, r Row, modes capModes, extra Extra) (View, error),
) (View, error) {
	var zero View
	a, readScope, err := capabilityReadAccess(ctx)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", op, err)
	}

	var (
		row        Row
		assignRows []sqlc.CapabilityAssignment
		extra      Extra
	)
	if a.tenantAdmin {
		steps := make([]func(q *sqlc.Queries) error, 0, 3)
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := fetch(q, a.tenantID)
			if err != nil {
				return notFoundOr(err, resource)
			}
			row = r
			return nil
		})
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{
				TenantID: a.tenantID, ProjectID: "",
			})
			if err != nil {
				return err
			}
			assignRows = r
			return nil
		})
		if fetchExtra != nil {
			steps = append(steps, func(q *sqlc.Queries) error {
				e, err := fetchExtra(q, a.tenantID)
				if err != nil {
					return err
				}
				extra = e
				return nil
			})
		}
		if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
			return zero, fmt.Errorf("%s: %w", op, err)
		}
		view, err := toView(a, row, buildDisplayModes(assignRows, ""), extra)
		if err != nil {
			return zero, fmt.Errorf("%s: %w", op, err)
		}
		return view, nil
	}

	if err := withScopeReadBatch(ctx, s.store, readScope,
		func(q *sqlc.Queries) error {
			rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{
				TenantID: a.tenantID, UserID: a.p.UserID,
			})
			if err != nil {
				return err
			}
			for _, r := range rows {
				a.roles[r.ProjectID] = r.Role
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := fetch(q, a.tenantID)
			if err != nil {
				return notFoundOr(err, resource)
			}
			if !preVisible(a, r) {
				return errs.NotFound(resource)
			}
			entry, _ := meta(r)
			if entry.Scope == "tenant" && len(a.roles) == 0 {
				return errs.NotFound(resource)
			}
			row = r
			return nil
		},
	); err != nil {
		return zero, fmt.Errorf("%s: %w", op, err)
	}

	entry, id := meta(row)
	stage2 := make([]func(q *sqlc.Queries) error, 0, 3)
	if entry.Scope == "tenant" {
		memberProjects := sortedRoleProjectIDs(a.roles)
		stage2 = append(stage2, func(q *sqlc.Queries) error {
			rows, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
				TenantID: a.tenantID, ProjectIds: memberProjects,
			})
			if err != nil {
				return err
			}
			pm := buildProjectModes(rows, memberProjects)
			if !a.capabilityVisible(entry, id, "", pm) {
				return errs.NotFound(resource)
			}
			return nil
		})
	}
	stage2 = append(stage2, func(q *sqlc.Queries) error {
		r, err := q.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{
			TenantID: a.tenantID, ProjectID: "",
		})
		if err != nil {
			return err
		}
		assignRows = r
		return nil
	})
	if fetchExtra != nil {
		stage2 = append(stage2, func(q *sqlc.Queries) error {
			e, err := fetchExtra(q, a.tenantID)
			if err != nil {
				return err
			}
			extra = e
			return nil
		})
	}
	if err := withScopeReadBatch(ctx, s.store, readScope, stage2...); err != nil {
		return zero, fmt.Errorf("%s: %w", op, err)
	}

	view, err := toView(a, row, buildDisplayModes(assignRows, ""), extra)
	if err != nil {
		return zero, fmt.Errorf("%s: %w", op, err)
	}
	return view, nil
}

func loadScopedCapability[Row any](
	ctx context.Context, q *sqlc.Queries, a capAccess, resource string, manage bool,
	fetch func() (Row, error),
	meta func(Row) (entry domain.CapabilityEntry, id string),
) (Row, error) {
	r, err := fetch()
	if err != nil {
		return r, notFoundOr(err, resource)
	}
	entry, id := meta(r)
	if !a.visible(entry.Scope, entry.ProjectID, entry.Status) {
		return r, errs.NotFound(resource)
	}
	var denied error
	if manage {
		if denied = a.canManage(entry.Scope, entry.ProjectID); denied == nil {
			return r, nil
		}
	}
	projectModes, err := loadMemberProjectModes(ctx, q, a, "")
	if err != nil {
		return r, err
	}
	if !a.capabilityVisible(entry, id, "", projectModes) {
		return r, errs.NotFound(resource)
	}
	return r, denied
}

func deleteCapability[Row any](
	ctx context.Context, s *CapabilityService, id, capType, action, resourceType, op string,
	load func(q *sqlc.Queries, a capAccess) (Row, error),
	del func(q *sqlc.Queries, tenantID string) error,
	params func(Row) map[string]any,
) error {
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := load(q, a)
		if err != nil {
			return err
		}
		if err := q.DeleteCapabilityReferences(ctx, sqlc.DeleteCapabilityReferencesParams{TenantID: a.tenantID, CapabilityType: capType, CapabilityID: id}); err != nil {
			return err
		}
		if err := del(q, a.tenantID); err != nil {
			return err
		}
		if capType == domain.CapabilityMCP || capType == domain.CapabilityPlugin {
			var projectID string
			if mcp, ok := any(cur).(sqlc.McpServer); ok {
				projectID = mcp.ProjectID
			}
			if err := revokeUpdatedCapability(ctx, q, a, projectID, capType, id); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: resourceType, ResourceID: id, Params: params(cur),
		})
	})
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}

type capModes map[string]domain.CapabilityModes

type capProjectModes struct {
	tenant   capModes
	projects map[string]capModes
}

func (m capProjectModes) get(projectID, key string) domain.CapabilityModes {
	out := m.tenant[key]
	project := m.projects[projectID][key]
	out.Project = project.Project
	return out
}

func capKey(typ, id string) string { return typ + ":" + id }

func loadModes(ctx context.Context, q *sqlc.Queries, tenantID, projectID string) (capModes, error) {
	rows, err := q.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{TenantID: tenantID, ProjectID: projectID})
	if err != nil {
		return nil, err
	}
	out := capModes{}
	for _, r := range rows {
		m := out[capKey(r.CapabilityType, r.CapabilityID)]
		switch r.ProjectID {
		case "":
			m.Tenant = r.Mode
		case projectID:
			m.Project = r.Mode
		}
		out[capKey(r.CapabilityType, r.CapabilityID)] = m
	}
	return out, nil
}

func loadMemberProjectModes(ctx context.Context, q *sqlc.Queries, a capAccess, projectID string) (capProjectModes, error) {
	out := capProjectModes{tenant: capModes{}, projects: map[string]capModes{}}
	if a.tenantAdmin {
		return out, nil
	}
	projectIDs := make([]string, 0, len(a.roles))
	if projectID != "" {
		projectIDs = append(projectIDs, projectID)
	} else {
		for id := range a.roles {
			projectIDs = append(projectIDs, id)
		}
		slices.Sort(projectIDs)
	}
	if len(projectIDs) == 0 {
		return out, nil
	}
	rows, err := q.ListCapabilityAssignmentsForProjects(ctx, sqlc.ListCapabilityAssignmentsForProjectsParams{
		TenantID: a.tenantID, ProjectIds: projectIDs,
	})
	if err != nil {
		return capProjectModes{}, err
	}
	for _, id := range projectIDs {
		out.projects[id] = capModes{}
	}
	for _, r := range rows {
		key := capKey(r.CapabilityType, r.CapabilityID)
		if r.ProjectID == "" {
			m := out.tenant[key]
			m.Tenant = r.Mode
			out.tenant[key] = m
			continue
		}
		m := out.projects[r.ProjectID][key]
		m.Project = r.Mode
		out.projects[r.ProjectID][key] = m
	}
	return out, nil
}

func (a capAccess) capabilityVisible(e domain.CapabilityEntry, id, projectID string, byProject capProjectModes) bool {
	if !a.visible(e.Scope, e.ProjectID, e.Status) {
		return false
	}
	if a.tenantAdmin || e.Scope == "project" {
		return true
	}
	visibleIn := func(pid string) bool {
		return domain.MemberVisibleInProject(e, pid, byProject.get(pid, capKey(e.Type, id)), a.roles[pid] == authz.ProjectAdmin)
	}
	if projectID != "" {
		return visibleIn(projectID)
	}
	for pid := range byProject.projects {
		if visibleIn(pid) {
			return true
		}
	}
	return false
}

func ownMode(e domain.CapabilityEntry, projectID string, m domain.CapabilityModes) string {
	if projectID != "" {
		return domain.EffectiveMode(e, projectID, m)
	}
	if e.Scope == "project" {
		return domain.EffectiveMode(e, e.ProjectID, m)
	}
	return domain.EffectiveMode(e, "", domain.CapabilityModes{Tenant: m.Tenant})
}

func newEntryChecks(ctx context.Context, q *sqlc.Queries, a capAccess, scope, projectID, name, desc string) error {
	switch {
	case scope != "tenant" && scope != "project":
		return invalidArgument("scope", errors.New("must be tenant or project"))
	case scope == "project" && projectID == "":
		return invalidArgument("project_id", errors.New("is required for project capabilities"))
	case scope == "tenant" && projectID != "":
		return invalidArgument("project_id", errors.New("is only for project capabilities"))
	case !domain.ValidCapabilityName(name):
		return invalidArgument("name", errors.New("must be 1-64 lower-case letters, digits or '-'"))
	case utf8.RuneCountInString(desc) > 500:
		return invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	if scope == "project" {
		if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
			return err
		}
	}
	return a.canManage(scope, projectID)
}

func validMode(m string) (string, error) {
	switch m {
	case "":
		return "", nil
	case domain.ModeDefault, domain.ModeOptional:
		return m, nil
	}
	return "", invalidArgument("mode", errors.New("must be default or optional"))
}

func setOwnMode(ctx context.Context, q *sqlc.Queries, tenantID, typ, id, projectID, mode string) error {
	if mode == "" || mode == domain.DefaultMode(typ) {
		return nil
	}
	return q.UpsertCapabilityAssignment(ctx, sqlc.UpsertCapabilityAssignmentParams{
		TenantID: tenantID, ProjectID: projectID, CapabilityType: typ, CapabilityID: id, Mode: mode,
	})
}

func statusChange(a capAccess, current string, next *string) error {
	if next == nil {
		return nil
	}
	switch *next {
	case domain.CapabilityActive, domain.CapabilityDisabled, domain.CapabilityBlocked:
	default:
		return invalidArgument("status", errors.New("must be active, disabled or blocked"))
	}
	if (*next == domain.CapabilityBlocked || current == domain.CapabilityBlocked) && *next != current && !a.tenantAdmin {
		return errs.New(errs.CodePermissionDenied, "only tenant admins can block or unblock a capability").
			WithDetails(map[string]any{"action": "capability.block"})
	}
	return nil
}

func referencedSecret(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID, secretID string) (sqlc.Secret, error) {
	sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: tenantID, ID: secretID})
	bad := invalidArgument("secret_id", fmt.Errorf("secret %s cannot be used here", secretID))
	if errors.Is(err, pgx.ErrNoRows) {
		return sec, bad
	}
	if err != nil {
		return sec, err
	}
	if !domain.SecretSelectable(sec.Purpose) || sec.Type == domain.SecretTypeAPIKey {
		return sec, bad
	}
	switch {
	case sec.Scope == domain.SecretScopeTenant && scope == "tenant" && len(sec.AllowedProjectIds) == 0:
	case sec.Scope == domain.SecretScopeTenant && scope == "project" && domain.ProjectAllowed(sec.AllowedProjectIds, projectID):
	case sec.Scope == domain.SecretScopeProject && scope == "project" && sec.ProjectID == projectID:
	default:
		return sec, bad
	}
	return sec, nil
}

func (s *CapabilityService) gitToken(ctx context.Context, q *sqlc.Queries, a capAccess, scope, projectID, secretID string) (string, error) {
	if secretID == "" {
		return "", nil
	}
	sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: a.tenantID, ID: secretID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", invalidArgument("secret_id", errors.New("the secret cannot be used for this repository"))
	}
	if err != nil {
		return "", err
	}
	gwSecrets, err := gatewayMcpSecretSet(ctx, q, a.tenantID)
	if err != nil {
		return "", err
	}
	reservedEnv := sec.Type == domain.SecretTypeEnv && (domain.ModelEnvType(sec.EnvName) != "" || strings.HasPrefix(sec.EnvName, "T3CODE_"))
	usable := domain.SecretSelectable(sec.Purpose) && !gwSecrets[sec.ID] && !reservedEnv && sec.Type != domain.SecretTypeAPIKey &&
		(sec.Scope == domain.SecretScopeTenant && (scope == "tenant" || domain.ProjectAllowed(sec.AllowedProjectIds, projectID)) ||
			sec.Scope == domain.SecretScopeProject && scope == "project" && sec.ProjectID == projectID ||
			sec.Scope == domain.SecretScopeUser && sec.OwnerID == a.p.UserID)
	if !usable {
		return "", invalidArgument("secret_id", errors.New("the secret cannot be used for this repository"))
	}
	v, err := openSecretValue(s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
	if err != nil {
		return "", fmt.Errorf("decrypt secret %s: %w", sec.ID, err)
	}
	defer clear(v)
	return string(v), nil
}

type PackageInput struct {
	Zip []byte
	Git *GitPackageInput
}

type GitPackageInput struct {
	URL, Ref, Commit, Path, Plugin, SkillID, NameOverride, SecretID string
}

type packageSource struct {
	Type         string `json:"type"`
	URL          string `json:"url,omitempty"`
	Ref          string `json:"ref,omitempty"`
	Commit       string `json:"commit,omitempty"`
	Path         string `json:"path,omitempty"`
	Plugin       string `json:"plugin,omitempty"`
	SkillID      string `json:"skill_id,omitempty"`
	NameOverride string `json:"name_override,omitempty"`
}

func (s *CapabilityService) loadPackage(ctx context.Context, in PackageInput, token, agent, marker string) (capability.Files, packageSource, string, error) {
	switch {
	case in.Git != nil && in.Zip != nil:
		return nil, packageSource{}, "", invalidArgument("body", errors.New("provide either a zip or a git source"))
	case in.Git != nil:
		if s.git == nil {
			return nil, packageSource{}, "", errs.New(errs.CodeUnavailable, "git package fetching is not configured")
		}
		g := in.Git
		if g.Plugin != "" && agent == "" {
			return nil, packageSource{}, "", invalidArgument("plugin", errors.New("is only for agent plugins"))
		}
		files, commit, err := s.git.Fetch(ctx, capability.GitSource{
			URL: g.URL, Ref: g.Ref, Commit: g.Commit, Path: g.Path, Plugin: g.Plugin, SkillID: g.SkillID, Token: token,
		}, agent)
		if err != nil {
			return nil, packageSource{}, "", packageErr(err)
		}
		return files.StripWrapper(marker), packageSource{
			Type: "git", URL: g.URL, Ref: g.Ref, Commit: g.Commit, Path: g.Path,
			Plugin: g.Plugin, SkillID: g.SkillID, NameOverride: g.NameOverride,
		}, commit, nil
	case in.Zip != nil:
		files, err := capability.FromZip(in.Zip)
		if err != nil {
			return nil, packageSource{}, "", packageErr(err)
		}
		return files.StripWrapper(marker), packageSource{Type: "upload"}, "", nil
	}
	return nil, packageSource{}, "", invalidArgument("body", errors.New("a zip or a git source is required"))
}

func packageErr(err error) error {
	switch {
	case errors.Is(err, capability.ErrInvalidPackage):
		return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err)
	case errors.Is(err, capability.ErrFetch):
		return errs.Wrap(errs.CodeUnavailable, "could not fetch the git repository", err).WithDetails(map[string]any{"reason": err.Error()})
	}
	return err
}

type AssignmentView struct {
	Type, ID, Name, Scope string
	TenantMode            string
	ProjectMode           string
	Mode                  string
}

type capItem struct {
	entry    domain.CapabilityEntry
	id, name string
	version  int32
	subagent *sqlc.Subagent
}

type tenantCapabilityRows struct {
	skills       []sqlc.Skill
	mcps         []sqlc.McpServer
	plugins      []sqlc.AgentPlugin
	instructions []sqlc.Instruction
}

func tenantItems(ctx context.Context, q *sqlc.Queries, tenantID string) ([]capItem, error) {
	items, _, err := loadTenantItems(ctx, q, tenantID)
	return items, err
}

func assembleTenantItems(
	skills []sqlc.Skill,
	skillVersions map[string]int32,
	mcps []sqlc.McpServer,
	plugins []sqlc.AgentPlugin,
	pluginVersions map[string]int32,
	instructions []sqlc.Instruction,
	subagents []sqlc.Subagent,
) ([]capItem, tenantCapabilityRows) {
	rows := tenantCapabilityRows{
		skills:       skills,
		mcps:         mcps,
		plugins:      plugins,
		instructions: instructions,
	}
	var out []capItem
	for _, r := range skills {
		out = append(out, capItem{id: r.ID, name: r.Name, version: skillVersions[r.ID], entry: domain.CapabilityEntry{
			Type: domain.CapabilitySkill, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: r.CurrentVersionID.Valid,
		}})
	}
	for _, r := range mcps {
		out = append(out, capItem{id: r.ID, name: r.Name, version: r.ConfigVersion, entry: domain.CapabilityEntry{
			Type: domain.CapabilityMCP, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true,
		}})
	}
	for _, r := range plugins {
		out = append(out, capItem{id: r.ID, name: r.Name, version: pluginVersions[r.ID], entry: domain.CapabilityEntry{
			Type: domain.CapabilityPlugin, Scope: "tenant", Status: r.Status, Published: r.CurrentVersionID.Valid,
		}})
	}
	for _, r := range instructions {
		out = append(out, capItem{id: r.ID, name: r.Name, version: r.Version, entry: domain.CapabilityEntry{
			Type: domain.CapabilityInstruction, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true,
		}})
	}
	for i := range subagents {
		r := &subagents[i]
		out = append(out, capItem{id: r.ID, name: r.Name, version: r.Version, entry: subagentEntry(*r), subagent: r})
	}
	return out, rows
}

func loadTenantItems(ctx context.Context, q *sqlc.Queries, tenantID string) ([]capItem, tenantCapabilityRows, error) {
	var rows tenantCapabilityRows
	skills, err := q.ListSkills(ctx, tenantID)
	if err != nil {
		return nil, rows, err
	}
	skillVersions, err := versionMap(q.SkillVersionNumbers(ctx, tenantID))
	if err != nil {
		return nil, rows, err
	}
	mcps, err := q.ListMcpServers(ctx, tenantID)
	if err != nil {
		return nil, rows, err
	}
	plugins, err := q.ListAgentPlugins(ctx, tenantID)
	if err != nil {
		return nil, rows, err
	}
	pluginVersions, err := pluginVersionMap(q.PluginVersionNumbers(ctx, tenantID))
	if err != nil {
		return nil, rows, err
	}
	instructions, err := q.ListInstructions(ctx, tenantID)
	if err != nil {
		return nil, rows, err
	}
	subagents, err := q.ListSubagents(ctx, tenantID)
	if err != nil {
		return nil, rows, err
	}
	out, rows := assembleTenantItems(skills, skillVersions, mcps, plugins, pluginVersions, instructions, subagents)
	return out, rows, nil
}

func versionMap(rows []sqlc.SkillVersionNumbersRow, err error) (map[string]int32, error) {
	out := map[string]int32{}
	for _, r := range rows {
		out[r.ID] = r.Version
	}
	return out, err
}

func pluginVersionMap(rows []sqlc.PluginVersionNumbersRow, err error) (map[string]int32, error) {
	out := map[string]int32{}
	for _, r := range rows {
		out[r.ID] = r.Version
	}
	return out, err
}

func loadCapabilityItem(ctx context.Context, q *sqlc.Queries, tenantID, typ, id string) (capItem, bool, error) {
	switch typ {
	case domain.CapabilitySkill:
		r, err := q.GetSkill(ctx, sqlc.GetSkillParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return capItem{}, false, nil
		}
		if err != nil {
			return capItem{}, false, err
		}
		return capItem{id: r.ID, name: r.Name, entry: skillEntry(r)}, true, nil
	case domain.CapabilityMCP:
		r, err := q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return capItem{}, false, nil
		}
		if err != nil {
			return capItem{}, false, err
		}
		return capItem{id: r.ID, name: r.Name, version: r.ConfigVersion, entry: mcpEntry(r)}, true, nil
	case domain.CapabilityPlugin:
		r, err := q.GetAgentPlugin(ctx, sqlc.GetAgentPluginParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return capItem{}, false, nil
		}
		if err != nil {
			return capItem{}, false, err
		}
		return capItem{id: r.ID, name: r.Name, entry: pluginEntry(r)}, true, nil
	case domain.CapabilityInstruction:
		r, err := q.GetInstruction(ctx, sqlc.GetInstructionParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return capItem{}, false, nil
		}
		if err != nil {
			return capItem{}, false, err
		}
		return capItem{id: r.ID, name: r.Name, version: r.Version, entry: instructionEntry(r)}, true, nil
	case domain.CapabilitySubagent:
		r, err := q.GetSubagent(ctx, sqlc.GetSubagentParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return capItem{}, false, nil
		}
		if err != nil {
			return capItem{}, false, err
		}
		return capItem{id: r.ID, name: r.Name, version: r.Version, entry: subagentEntry(r)}, true, nil
	default:
		return capItem{}, false, nil
	}
}

func loadCapabilityModes(ctx context.Context, q *sqlc.Queries, tenantID, projectID, typ, id string) (domain.CapabilityModes, error) {
	rows, err := q.ListCapabilityAssignmentsForCapability(ctx, sqlc.ListCapabilityAssignmentsForCapabilityParams{
		TenantID:       tenantID,
		CapabilityType: typ,
		CapabilityID:   id,
		ProjectID:      projectID,
	})
	if err != nil {
		return domain.CapabilityModes{}, err
	}
	var out domain.CapabilityModes
	for _, r := range rows {
		switch r.ProjectID {
		case "":
			out.Tenant = r.Mode
		case projectID:
			out.Project = r.Mode
		}
	}
	return out, nil
}

func (s *CapabilityService) ListAssignments(ctx context.Context, projectID string) ([]AssignmentView, error) {
	a, readScope, err := capabilityReadAccess(ctx)
	if err != nil {
		return nil, fmt.Errorf("list capability assignments: %w", err)
	}
	if projectID == "" {
		if err := authz.CanTenant(a.p, authz.CapabilityManage); err != nil {
			return nil, fmt.Errorf("list capability assignments: %w", err)
		}
	} else {
		stage1Steps := make([]func(q *sqlc.Queries) error, 0, 2)
		stage1Steps = append(stage1Steps, func(q *sqlc.Queries) error {
			if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: a.tenantID, ID: projectID}); err != nil {
				return notFoundOr(err, "project")
			}
			return nil
		})
		if !a.tenantAdmin {
			stage1Steps = append(stage1Steps, func(q *sqlc.Queries) error {
				role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: a.tenantID, ProjectID: projectID, UserID: a.p.UserID,
				})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if err := authz.CanProject(a.p, role, authz.ProjectRead); err != nil {
					return err
				}
				return authz.CanProject(a.p, role, authz.ProjectManageCapabilities)
			})
		}
		stage1Scope := readScope
		stage1Scope.RepeatableRead = len(stage1Steps) > 1
		if err := withScopeReadBatch(ctx, s.store, stage1Scope, stage1Steps...); err != nil {
			return nil, fmt.Errorf("list capability assignments: %w", err)
		}
	}

	var (
		skills       []sqlc.Skill
		mcps         []sqlc.McpServer
		plugins      []sqlc.AgentPlugin
		instructions []sqlc.Instruction
		subagents    []sqlc.Subagent
		assignRows   []sqlc.CapabilityAssignment
	)
	dataScope := readScope
	dataScope.RepeatableRead = true
	if err := withScopeReadBatch(ctx, s.store, dataScope,
		func(q *sqlc.Queries) error {
			r, err := q.ListSkills(ctx, a.tenantID)
			if err != nil {
				return err
			}
			skills = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListMcpServers(ctx, a.tenantID)
			if err != nil {
				return err
			}
			mcps = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListAgentPlugins(ctx, a.tenantID)
			if err != nil {
				return err
			}
			plugins = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListInstructions(ctx, a.tenantID)
			if err != nil {
				return err
			}
			instructions = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListSubagents(ctx, a.tenantID)
			if err != nil {
				return err
			}
			subagents = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{
				TenantID: a.tenantID, ProjectID: projectID,
			})
			if err != nil {
				return err
			}
			assignRows = r
			return nil
		},
	); err != nil {
		return nil, fmt.Errorf("list capability assignments: %w", err)
	}

	items, _ := assembleTenantItems(skills, nil, mcps, plugins, nil, instructions, subagents)
	modes := buildDisplayModes(assignRows, projectID)
	var out []AssignmentView
	for _, it := range items {
		if (projectID == "" && it.entry.Scope != "tenant") || (projectID != "" && it.entry.Scope == "project" && it.entry.ProjectID != projectID) {
			continue
		}
		out = append(out, assignmentView(it, projectID, modes[capKey(it.entry.Type, it.id)]))
	}
	return out, nil
}

func assignmentView(it capItem, projectID string, m domain.CapabilityModes) AssignmentView {
	v := AssignmentView{Type: it.entry.Type, ID: it.id, Name: it.name, Scope: it.entry.Scope, ProjectMode: m.Project}
	if it.entry.Scope == "tenant" {
		v.TenantMode = m.Tenant
		if v.TenantMode == "" {
			v.TenantMode = domain.DefaultMode(it.entry.Type)
		}
	}
	if projectID == "" {
		v.ProjectMode = ""
	}
	v.Mode = ownMode(it.entry, projectID, m)
	return v
}

func (s *CapabilityService) assignmentAccess(ctx context.Context, q *sqlc.Queries, a capAccess, projectID string) error {
	if projectID == "" {
		return authz.CanTenant(a.p, authz.CapabilityManage)
	}
	if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
		return err
	}
	return authz.CanProject(a.p, a.roles[projectID], authz.ProjectManageCapabilities)
}

type AssignmentInput struct {
	ProjectID, Type, ID, Mode string
}

func lockCapabilityAssignments(ctx context.Context, q *sqlc.Queries, tenantID string, items []InstanceToggle) error {
	var mcps, plugins []string
	for _, item := range items {
		switch item.Type {
		case domain.CapabilityMCP:
			mcps = append(mcps, item.ID)
		case domain.CapabilityPlugin:
			plugins = append(plugins, item.ID)
		}
	}
	if len(mcps) > 0 {
		if err := q.LockMcpAssignments(ctx, sqlc.LockMcpAssignmentsParams{TenantID: tenantID, Ids: mcps}); err != nil {
			return err
		}
	}
	if len(plugins) > 0 {
		return q.LockPluginAssignments(ctx, sqlc.LockPluginAssignmentsParams{TenantID: tenantID, Ids: plugins})
	}
	return nil
}

func (s *CapabilityService) SetAssignment(ctx context.Context, in AssignmentInput) (AssignmentView, error) {
	var out AssignmentView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if err := s.assignmentAccess(ctx, q, a, in.ProjectID); err != nil {
			return err
		}
		if err := lockCapabilityAssignments(ctx, q, a.tenantID, []InstanceToggle{{Type: in.Type, ID: in.ID}}); err != nil {
			return err
		}
		it, ok, err := loadCapabilityItem(ctx, q, a.tenantID, in.Type, in.ID)
		if err != nil {
			return err
		}
		if !ok || (it.entry.Scope == "project" && it.entry.ProjectID != in.ProjectID) {
			return errs.NotFound("capability")
		}
		if err := domain.ValidAssignment(it.entry, in.ProjectID != "", in.Mode); err != nil {
			return invalidArgument("mode", err)
		}
		next, err := loadCapabilityModes(ctx, q, a.tenantID, in.ProjectID, in.Type, in.ID)
		if err != nil {
			return err
		}
		key := capKey(in.Type, in.ID)
		previous := ownMode(it.entry, in.ProjectID, next)
		if in.Mode == domain.ModeInherit {
			next.Project = ""
			err = q.DeleteCapabilityAssignment(ctx, sqlc.DeleteCapabilityAssignmentParams{
				TenantID: a.tenantID, ProjectID: in.ProjectID, CapabilityType: in.Type, CapabilityID: in.ID,
			})
		} else {
			if in.ProjectID == "" {
				next.Tenant = in.Mode
			} else {
				next.Project = in.Mode
			}
			err = q.UpsertCapabilityAssignment(ctx, sqlc.UpsertCapabilityAssignmentParams{
				TenantID: a.tenantID, ProjectID: in.ProjectID, CapabilityType: in.Type, CapabilityID: in.ID, Mode: in.Mode,
			})
		}
		if err != nil {
			return err
		}
		out = assignmentView(it, in.ProjectID, next)
		restricted := out.Mode != previous && (out.Mode == domain.ModeDisabled || previous == domain.ModeDefault)
		if restricted && (in.Type == domain.CapabilityMCP || in.Type == domain.CapabilityPlugin) {
			revoke := sqlc.RevokeCapabilityGrantsParams{
				TenantID: a.tenantID, ProjectID: in.ProjectID, Keys: []string{key},
			}
			if out.Mode == domain.ModeOptional {
				revoke.OptionalID, revoke.OptionalType = in.ID, in.Type
			}
			if err := revokeCapabilityGrants(ctx, q, revoke); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setCapabilityAssignment", ResourceType: "capability_assignment", ResourceID: in.ID,
			Params: map[string]any{"capability_type": in.Type, "capability_id": in.ID, "project_id": in.ProjectID, "mode": in.Mode},
		})
	})
	if err != nil {
		return AssignmentView{}, fmt.Errorf("set capability assignment: %w", err)
	}
	return out, nil
}

type InstanceCapability struct {
	Type, ID, Name, Source, Mode string
	Enabled, MemberSet           bool
	Version                      int32
}

func instanceCapabilities(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]InstanceCapability, error) {
	items, _, err := instanceCapabilitiesWithSubagents(ctx, q, inst)
	return items, err
}

func instanceCapabilitiesWithSubagents(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]InstanceCapability, []capsync.Subagent, error) {
	items, subagents, _, err := instanceCapabilitiesWithRows(ctx, q, inst)
	return items, subagents, err
}

func assembleInstanceCapabilities(
	inst sqlc.AgentInstance,
	items []capItem,
	rows tenantCapabilityRows,
	modes capModes,
	overrides []sqlc.InstanceCapability,
) ([]InstanceCapability, []capsync.Subagent, tenantCapabilityRows) {
	member := map[string]bool{}
	for _, o := range overrides {
		member[capKey(o.CapabilityType, o.CapabilityID)] = o.Enabled
	}
	out := []InstanceCapability{}
	subagents := map[string]*sqlc.Subagent{}
	for _, it := range items {
		key := capKey(it.entry.Type, it.id)
		m := modes[key]
		if !domain.InstanceVisible(it.entry, inst.ProjectID, m) {
			continue
		}
		var setting *bool
		if v, ok := member[key]; ok {
			setting = &v
		}
		item := InstanceCapability{
			Type: it.entry.Type, ID: it.id, Name: it.name, Source: it.entry.Scope,
			Mode: domain.EffectiveMode(it.entry, inst.ProjectID, m), Enabled: domain.InstanceEnabled(it.entry, inst.ProjectID, m, setting),
			MemberSet: setting != nil, Version: it.version,
		}
		if it.subagent != nil {
			item.Name = strings.ToLower(strings.TrimSpace(item.Name))
			item.Enabled = item.Enabled && domain.ValidCapabilityName(item.Name)
			subagents[it.id] = it.subagent
		}
		out = append(out, item)
	}
	return out, selectWinningSubagents(out, subagents), rows
}

func instanceCapabilitiesWithRows(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]InstanceCapability, []capsync.Subagent, tenantCapabilityRows, error) {
	items, rows, err := loadTenantItems(ctx, q, inst.TenantID)
	if err != nil {
		return nil, nil, tenantCapabilityRows{}, err
	}
	modes, err := loadModes(ctx, q, inst.TenantID, inst.ProjectID)
	if err != nil {
		return nil, nil, tenantCapabilityRows{}, err
	}
	overrides, err := q.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, nil, tenantCapabilityRows{}, err
	}
	out, subagents, rows := assembleInstanceCapabilities(inst, items, rows, modes, overrides)
	return out, subagents, rows, nil
}

type InstanceCapabilityList struct {
	Items       []InstanceCapability
	ManagedOnly bool
}

func instanceCapabilityList(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (InstanceCapabilityList, error) {
	items, err := instanceCapabilities(ctx, q, inst)
	if err != nil {
		return InstanceCapabilityList{}, err
	}
	managedOnly, err := instanceManagedOnly(ctx, q, inst)
	if err != nil {
		return InstanceCapabilityList{}, err
	}
	return InstanceCapabilityList{Items: items, ManagedOnly: managedOnly}, nil
}

func (s *CapabilityService) ListInstance(ctx context.Context, instanceID string) (InstanceCapabilityList, error) {
	a, readScope, err := capabilityReadAccess(ctx)
	if err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("list instance capabilities: %w", err)
	}

	var inst sqlc.AgentInstance
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		r, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: a.tenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		inst = r
		return nil
	}); err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("list instance capabilities: %w", err)
	}

	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		role, err := projectRole(ctx, q, a.tenantID, inst.ProjectID, a.p.UserID)
		if err != nil {
			return err
		}
		return checkOwnerOfInstance(a.p, inst, role)
	}); err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("list instance capabilities: %w", err)
	}

	var (
		skills            []sqlc.Skill
		skillVersionRows  []sqlc.SkillVersionNumbersRow
		mcps              []sqlc.McpServer
		plugins           []sqlc.AgentPlugin
		pluginVersionRows []sqlc.PluginVersionNumbersRow
		instructions      []sqlc.Instruction
		subagents         []sqlc.Subagent
		assignRows        []sqlc.CapabilityAssignment
		overrides         []sqlc.InstanceCapability
		rawPolicy         []byte
	)
	stage3Scope := readScope
	stage3Scope.RepeatableRead = true
	if err := withScopeReadBatch(ctx, s.store, stage3Scope,
		func(q *sqlc.Queries) error {
			r, err := q.ListSkills(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			skills = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.SkillVersionNumbers(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			skillVersionRows = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListMcpServers(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			mcps = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListAgentPlugins(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			plugins = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.PluginVersionNumbers(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			pluginVersionRows = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListInstructions(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			instructions = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListSubagents(ctx, inst.TenantID)
			if err != nil {
				return err
			}
			subagents = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListCapabilityAssignments(ctx, sqlc.ListCapabilityAssignmentsParams{
				TenantID: inst.TenantID, ProjectID: inst.ProjectID,
			})
			if err != nil {
				return err
			}
			assignRows = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{
				TenantID: inst.TenantID, InstanceID: inst.ID,
			})
			if err != nil {
				return err
			}
			overrides = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
			if err != nil {
				return fmt.Errorf("load security policy: %w", err)
			}
			rawPolicy = r
			return nil
		},
	); err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("list instance capabilities: %w", err)
	}

	skillVersions, _ := versionMap(skillVersionRows, nil)
	pluginVersions, _ := pluginVersionMap(pluginVersionRows, nil)
	items, rows := assembleTenantItems(skills, skillVersions, mcps, plugins, pluginVersions, instructions, subagents)
	modes := buildDisplayModes(assignRows, inst.ProjectID)
	capItems, _, _ := assembleInstanceCapabilities(inst, items, rows, modes, overrides)
	policy, err := domain.ParseSecurityPolicy(rawPolicy)
	if err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("list instance capabilities: %w", err)
	}
	return InstanceCapabilityList{Items: capItems, ManagedOnly: policy.CapabilitiesManagedOnly()}, nil
}

type InstanceToggle struct {
	Type, ID string
	Enabled  *bool
}

func (s *CapabilityService) SetInstance(ctx context.Context, instanceID string, toggles []InstanceToggle) (InstanceCapabilityList, error) {
	var out InstanceCapabilityList
	err := s.withChange(ctx, instanceID, func(q *sqlc.Queries, a capAccess) error {
		inst, err := ownerOfInstance(ctx, q, a.tenantID, instanceID, a.p)
		if err != nil {
			return err
		}
		if err := lockCapabilityAssignments(ctx, q, a.tenantID, toggles); err != nil {
			return err
		}
		current, err := instanceCapabilities(ctx, q, inst)
		if err != nil {
			return err
		}
		type capabilityRef struct{ typ, id string }
		previous := make(map[capabilityRef]bool, len(current))
		for _, item := range current {
			previous[capabilityRef{item.Type, item.ID}] = item.Enabled
		}
		params := make([]map[string]any, len(toggles))
		for i, t := range toggles {
			if _, ok := previous[capabilityRef{t.Type, t.ID}]; !ok {
				return invalidArgument("items", fmt.Errorf("%s %s is not available to this instance", t.Type, t.ID))
			}
			params[i] = map[string]any{"type": t.Type, "id": t.ID, "enabled": t.Enabled}
		}
		if err := applyInstanceToggles(ctx, a.tx, q, a.tenantID, inst.ID, toggles); err != nil {
			return err
		}
		if out, err = instanceCapabilityList(ctx, q, inst); err != nil {
			return err
		}
		var removed []string
		for _, item := range out.Items {
			if item.Enabled || (item.Type != domain.CapabilityMCP && item.Type != domain.CapabilityPlugin) {
				continue
			}
			if previous[capabilityRef{item.Type, item.ID}] {
				removed = append(removed, capKey(item.Type, item.ID))
			}
		}
		if len(removed) > 0 {
			if err := revokeCapabilityGrants(ctx, q, sqlc.RevokeCapabilityGrantsParams{
				TenantID: a.tenantID, InstanceID: instanceID, Keys: removed,
			}); err != nil {
				return err
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setInstanceCapabilities", ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"items": params},
		})
	})
	if err != nil {
		return InstanceCapabilityList{}, fmt.Errorf("set instance capabilities: %w", err)
	}
	return out, nil
}

func applyInstanceToggle(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, t InstanceToggle) error {
	if t.Enabled == nil {
		return q.DeleteInstanceCapability(ctx, sqlc.DeleteInstanceCapabilityParams{
			TenantID: tenantID, InstanceID: instanceID, CapabilityType: t.Type, CapabilityID: t.ID,
		})
	}
	return q.UpsertInstanceCapability(ctx, sqlc.UpsertInstanceCapabilityParams{
		TenantID: tenantID, InstanceID: instanceID, CapabilityType: t.Type, CapabilityID: t.ID, Enabled: *t.Enabled,
	})
}

func applyInstanceToggles(ctx context.Context, tx pgx.Tx, q *sqlc.Queries, tenantID, instanceID string, toggles []InstanceToggle) error {
	switch len(toggles) {
	case 0:
		return nil
	case 1:
		return applyInstanceToggle(ctx, q, tenantID, instanceID, toggles[0])
	default:
		steps := make([]func(q *sqlc.Queries) error, len(toggles))
		for i, t := range toggles {
			if t.Enabled == nil {
				arg := sqlc.DeleteInstanceCapabilityParams{
					TenantID: tenantID, InstanceID: instanceID, CapabilityType: t.Type, CapabilityID: t.ID,
				}
				steps[i] = func(bq *sqlc.Queries) error {
					return bq.DeleteInstanceCapability(ctx, arg)
				}
			} else {
				arg := sqlc.UpsertInstanceCapabilityParams{
					TenantID: tenantID, InstanceID: instanceID, CapabilityType: t.Type, CapabilityID: t.ID, Enabled: *t.Enabled,
				}
				steps[i] = func(bq *sqlc.Queries) error {
					return bq.UpsertInstanceCapability(ctx, arg)
				}
			}
		}
		return store.Batch(ctx, tx, q, steps...)
	}
}
