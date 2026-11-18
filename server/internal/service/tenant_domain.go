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

// TXTResolver resolves the domain ownership proof; tests can inject DNS responses.
type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// TenantDomainService manages DNS ownership and tenant SSO policy.
type TenantDomainService struct {
	store    Store
	audit    *audit.Recorder
	clock    clock.Clock
	mu       sync.RWMutex
	resolver TXTResolver
}

// NewTenantDomainService creates a domain service using the system DNS resolver.
func NewTenantDomainService(s Store, rec *audit.Recorder, c clock.Clock) *TenantDomainService {
	return &TenantDomainService{store: s, audit: rec, clock: c, resolver: net.DefaultResolver}
}

// SetTXTResolver replaces DNS lookup, for example with a deterministic test resolver.
func (s *TenantDomainService) SetTXTResolver(r TXTResolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r == nil {
		r = net.DefaultResolver
	}
	s.resolver = r
}

func (s *TenantDomainService) withAdmin(ctx context.Context, fn func(*sqlc.Queries, string, string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err = authz.CanTenant(p, authz.SSOManage); err != nil {
		return err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p.UserID)
	})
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

func (s *TenantDomainService) record(ctx context.Context, q *sqlc.Queries, action string, d sqlc.TenantDomain) error {
	return s.audit.Record(ctx, q, audit.Entry{
		Action: action, ResourceType: "tenant_domain", ResourceID: d.ID,
		Params: map[string]any{"domain": d.Domain, "auto_join": d.AutoJoin, "require_sso": d.RequireSso},
	})
}

// TenantDomainPage is a cursor page of tenant domains.
type TenantDomainPage struct {
	Items         []TenantDomainView
	NextPageToken string
}

// List returns domains administered in the current tenant.
func (s *TenantDomainService) List(ctx context.Context, pageSize int, pageToken string) (*TenantDomainPage, error) {
	var out TenantDomainPage
	err := s.withAdmin(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := pagination.Decode(pageToken)
		if err != nil {
			return invalidArgument("page_token", err)
		}
		at, id, err := cursorArgs(cur)
		if err != nil {
			return err
		}
		size := pagination.PageSize(pageSize)
		rows, err := q.ListTenantDomains(ctx, sqlc.ListTenantDomainsParams{
			TenantID:       tenantID,
			AfterCreatedAt: at, AfterID: id, PageLimit: int32(size + 1), //nolint:gosec // bounded by pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			out.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: last.CreatedAt.Time.Format(time.RFC3339Nano), ID: last.ID})
		}
		out.Items = make([]TenantDomainView, 0, len(rows))
		for _, r := range rows {
			out.Items = append(out.Items, newTenantDomainView(r))
		}
		return nil
	})
	return &out, err
}

// Create registers a pending domain and a random TXT proof.
func (s *TenantDomainService) Create(ctx context.Context, name string) (TenantDomainView, error) {
	var out sqlc.TenantDomain
	err := s.withAdmin(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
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

// tenantDomainTXT returns the exact ownership proof instructions.
func tenantDomainTXT(d sqlc.TenantDomain) (name, value string) {
	return "_opengent-verification." + d.Domain, "opengent-verification=" + d.VerificationToken
}

// Verify checks TXT ownership before atomically claiming the globally unique domain.
func (s *TenantDomainService) Verify(ctx context.Context, id string) (TenantDomainView, error) {
	var out sqlc.TenantDomain
	err := s.withAdmin(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		out, err = q.GetTenantDomain(ctx, sqlc.GetTenantDomainParams{TenantID: tenantID, ID: id})
		return err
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
	err = s.withAdmin(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		out, err = q.VerifyTenantDomain(ctx, sqlc.VerifyTenantDomainParams{TenantID: tenantID, ID: id, VerifiedAt: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		return s.record(ctx, q, "verifyTenantDomain", out)
	})
	return newTenantDomainView(out), err
}

// Update sets policy only on a verified domain; SSO enforcement needs an enabled provider.
func (s *TenantDomainService) Update(ctx context.Context, id string, autoJoin, requireSSO *bool) (TenantDomainView, error) {
	var out sqlc.TenantDomain
	err := s.withAdmin(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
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

// Delete removes the domain and its login policies immediately.
func (s *TenantDomainService) Delete(ctx context.Context, id string) error {
	return s.withAdmin(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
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
	err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		route, err = q.GetSSORoute(ctx, sqlc.GetSSORouteParams{Domain: name, RequiredOnly: requiredOnly})
		return err
	})
	return route, err
}

// SSORoute discovers an enabled tenant SSO provider with the same IP rate policy as login.
func (s *AuthService) SSORoute(ctx context.Context, email string) (SSORouteView, error) {
	if ok, retry := s.limiter.Allow("sso-route:ip:" + clientinfo.From(ctx).IP); !ok {
		return SSORouteView{}, rateLimited(retry)
	}
	route, err := lookupSSORoute(ctx, s.store, email, false)
	if errors.Is(err, pgx.ErrNoRows) {
		return SSORouteView{}, errs.NotFound("sso_route")
	}
	if err != nil {
		return SSORouteView{}, err
	}
	return SSORouteView{TenantSlug: route.TenantSlug, RequireSSO: route.RequireSso}, nil
}
