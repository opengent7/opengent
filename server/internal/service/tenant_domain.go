package service

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

type TenantDomainService struct {
	store    Store
	audit    *audit.Recorder
	clock    clock.Clock
	mu       sync.RWMutex
	resolver TXTResolver
}

func NewTenantDomainService(s Store, rec *audit.Recorder, c clock.Clock) *TenantDomainService {
	return &TenantDomainService{store: s, audit: rec, clock: c, resolver: net.DefaultResolver}
}

func (s *TenantDomainService) SetTXTResolver(r TXTResolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r == nil {
		r = net.DefaultResolver
	}
	s.resolver = r
}

func mapTenantDomainError(err error) error {
	var pe *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return errs.NotFound("tenant_domain")
	case errors.As(err, &pe) && pe.Code == "23505":
		return errs.New(errs.CodeConflict, "domain already registered or verified")
	default:
		return err
	}
}

func (s *TenantDomainService) withAdminSession(ctx context.Context, fn func(*sqlc.Queries, string, string) error) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	return s.withAdmin(ctx, fn)
}

func (s *TenantDomainService) withAdmin(ctx context.Context, fn func(*sqlc.Queries, string, string) error) error {
	sc, p, err := tenantAuth(ctx, authz.SSOManage)
	if err != nil {
		return err
	}
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p.UserID)
	})
	return mapTenantDomainError(err)
}

func (s *TenantDomainService) withAdminSessionReadBatch(ctx context.Context, build func(tenantID, userID string) (func(*sqlc.Queries) error, error)) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	return s.withAdminReadBatch(ctx, build)
}

func (s *TenantDomainService) withAdminReadBatch(ctx context.Context, build func(tenantID, userID string) (func(*sqlc.Queries) error, error)) error {
	sc, p, err := tenantAuth(ctx, authz.SSOManage)
	if err != nil {
		return err
	}
	step, err := build(sc.TenantID, p.UserID)
	if err != nil {
		return err
	}
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: sc.UserID, ReadOnly: true}, step)
	return mapTenantDomainError(err)
}

func (s *TenantDomainService) record(ctx context.Context, q *sqlc.Queries, action string, d sqlc.TenantDomain) error {
	return s.audit.Record(ctx, q, audit.Entry{
		Action: action, ResourceType: "tenant_domain", ResourceID: d.ID,
		Params: map[string]any{"domain": d.Domain, "auto_join": d.AutoJoin, "require_sso": d.RequireSso},
	})
}

type TenantDomainPage = Page[TenantDomainView]

func (s *TenantDomainService) List(ctx context.Context, pageSize int, pageToken string) (*TenantDomainPage, error) {
	var (
		out  TenantDomainPage
		rows []sqlc.TenantDomain
	)
	size := pagination.PageSize(pageSize)
	err := s.withAdminReadBatch(ctx, func(tenantID, _ string) (func(*sqlc.Queries) error, error) {
		cur, err := pagination.Decode(pageToken)
		if err != nil {
			return nil, invalidArgument("page_token", err)
		}
		at, id, err := cursorArgs(cur)
		if err != nil {
			return nil, err
		}
		params := sqlc.ListTenantDomainsParams{
			TenantID: tenantID, AfterCreatedAt: at, AfterID: id, PageLimit: pageLimit(size),
		}
		return func(q *sqlc.Queries) error {
			got, err := q.ListTenantDomains(ctx, params)
			if err != nil {
				return err
			}
			rows = got
			return nil
		}, nil
	})
	if err != nil {
		return &out, err
	}
	out = buildPage(rows, size,
		func(r sqlc.TenantDomain) (time.Time, string) { return r.CreatedAt.Time, r.ID },
		newTenantDomainView,
	)
	return &out, nil
}

func (s *TenantDomainService) Create(ctx context.Context, name string) (TenantDomainView, error) {
	var out sqlc.TenantDomain
	err := s.withAdminSession(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		normalized, err := normalizeTenantDomain(name)
		if err != nil {
			return invalidArgument("domain", err)
		}
		token, _, err := auth.NewOpaqueToken("")
		if err != nil {
			return err
		}
		out, err = q.CreateTenantDomain(ctx, sqlc.CreateTenantDomainParams{
			ID:       ids.New(ids.TenantDomain),
			TenantID: tenantID, Domain: normalized, VerificationToken: token, CreatedBy: userID,
		})
		if err != nil {
			return err
		}
		return s.record(ctx, q, "createTenantDomain", out)
	})
	return newTenantDomainView(out), err
}

func tenantDomainTXT(d sqlc.TenantDomain) (name, value string) {
	return "_opengent-verification." + d.Domain, "opengent-verification=" + d.VerificationToken
}

func (s *TenantDomainService) Verify(ctx context.Context, id string) (TenantDomainView, error) {
	var out sqlc.TenantDomain
	err := s.withAdminSessionReadBatch(ctx, func(tenantID, _ string) (func(*sqlc.Queries) error, error) {
		params := sqlc.GetTenantDomainParams{TenantID: tenantID, ID: id}
		return func(q *sqlc.Queries) error {
			got, err := q.GetTenantDomain(ctx, params)
			if err != nil {
				return err
			}
			out = got
			return nil
		}, nil
	})
	if err != nil {
		return TenantDomainView{}, err
	}
	if out.Status != "verified" {
		name, value := tenantDomainTXT(out)
		s.mu.RLock()
		resolver := s.resolver
		s.mu.RUnlock()
		lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		records, lookupErr := resolver.LookupTXT(lookupCtx, name)
		cancel()
		matched := false
		for _, record := range records {
			if record == value {
				matched = true
				break
			}
		}
		if lookupErr != nil || !matched {
			return TenantDomainView{}, errs.New(errs.CodeInvalidState, "DNS TXT proof was not found").WithDetails(map[string]any{
				"expected_name": name, "expected_value": value,
			})
		}
	}
	err = s.withAdminSession(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		out, err = q.VerifyTenantDomain(ctx, sqlc.VerifyTenantDomainParams{TenantID: tenantID, ID: id, VerifiedAt: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		return s.record(ctx, q, "verifyTenantDomain", out)
	})
	return newTenantDomainView(out), err
}

func (s *TenantDomainService) Update(ctx context.Context, id string, autoJoin, requireSSO *bool) (TenantDomainView, error) {
	var out sqlc.TenantDomain
	err := s.withAdminSession(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		d, err := q.GetTenantDomain(ctx, sqlc.GetTenantDomainParams{TenantID: tenantID, ID: id})
		if err != nil {
			return err
		}
		if d.Status != "verified" {
			return errs.New(errs.CodeInvalidState, "domain is not verified")
		}
		if requireSSO != nil && *requireSSO {
			provider, err := q.GetTenantSSOProvider(ctx, tenantID)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && !provider.Enabled {
				return errs.New(errs.CodeInvalidState, "tenant SSO is not enabled")
			}
			if err != nil {
				return err
			}
		}
		arg := sqlc.UpdateTenantDomainParams{TenantID: tenantID, ID: id}
		if autoJoin != nil {
			arg.AutoJoin = pgtype.Bool{Bool: *autoJoin, Valid: true}
		}
		if requireSSO != nil {
			arg.RequireSso = pgtype.Bool{Bool: *requireSSO, Valid: true}
		}
		out, err = q.UpdateTenantDomain(ctx, arg)
		if err != nil {
			return err
		}
		return s.record(ctx, q, "updateTenantDomain", out)
	})
	return newTenantDomainView(out), err
}

func (s *TenantDomainService) Delete(ctx context.Context, id string) error {
	return s.withAdminSession(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		d, err := q.DeleteTenantDomain(ctx, sqlc.DeleteTenantDomainParams{TenantID: tenantID, ID: id})
		if err != nil {
			return err
		}
		return s.record(ctx, q, "deleteTenantDomain", d)
	})
}

func lookupSSORoute(ctx context.Context, db Store, email string, requiredOnly bool) (sqlc.GetSSORouteRow, error) {
	var route sqlc.GetSSORouteRow
	name := emailDomain(email)
	if !validEmail(domain.NormalizeEmail(email)) || name == "" {
		return route, pgx.ErrNoRows
	}
	params := sqlc.GetSSORouteParams{Domain: name, RequiredOnly: requiredOnly}
	err := withScopeReadBatch(ctx, db, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		row, err := q.GetSSORoute(ctx, params)
		if err != nil {
			return err
		}
		route = row
		return nil
	})
	return route, err
}

func (s *AuthService) SSORoute(ctx context.Context, email string) (SSORouteView, error) {
	if ok, retry := s.limiter.Allow("sso-route:ip:" + clientinfo.From(ctx).IP); !ok {
		return SSORouteView{}, rateLimited(retry)
	}
	route, err := lookupSSORoute(ctx, s.store, email, false)
	if err != nil {
		return SSORouteView{}, notFoundOr(err, "sso_route")
	}
	return SSORouteView{TenantSlug: route.TenantSlug, RequireSSO: route.RequireSso}, nil
}
