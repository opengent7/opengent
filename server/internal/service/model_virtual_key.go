package service

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ModelVirtualKeyService struct {
	store          Store
	audit          *audit.Recorder
	clock          clock.Clock
	publicURL      string
	gatewayEnabled bool
}

func NewModelVirtualKeyService(s Store, rec *audit.Recorder, c clock.Clock, gatewayEnabled bool, publicURL string) *ModelVirtualKeyService {
	return &ModelVirtualKeyService{store: s, audit: rec, clock: c, gatewayEnabled: gatewayEnabled, publicURL: publicURL}
}

type ModelVirtualKeyPolicy struct {
	Enabled          bool
	MaxTTLDays       int
	DefaultTTLDays   int
	MemberLimit      int
	Issuers          string
	GatewayAvailable bool
	Endpoints        *ModelGatewayEndpoints
}

type ModelGatewayEndpoints struct {
	Anthropic, Chat, Responses, Gemini string
}

type ModelVirtualKeyPage struct {
	Items         []ModelVirtualKeyView
	NextPageToken string
	Policy        ModelVirtualKeyPolicy
}

type IssuedModelVirtualKey struct {
	ModelVirtualKeyView
	Token     string
	Endpoints *ModelGatewayEndpoints
}

type CreateModelVirtualKeyInput struct {
	ProjectID         string
	Name              string
	TTLDays           *int
	InstanceID        string
	RouteGroupIDs     []string
	ModelPatterns     []string
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
}

type ModelVirtualKeyFilter struct {
	ProjectID string
	UserID    string
}

func (s *ModelVirtualKeyService) endpoints() *ModelGatewayEndpoints {
	if !s.gatewayEnabled || s.publicURL == "" {
		return nil
	}
	return &ModelGatewayEndpoints{
		Anthropic: config.ModelGatewayEndpoint(s.publicURL, "/m/anthropic"),
		Chat:      config.ModelGatewayEndpoint(s.publicURL, "/m/chat/v1"),
		Responses: config.ModelGatewayEndpoint(s.publicURL, "/m/responses/v1"),
		Gemini:    config.ModelGatewayEndpoint(s.publicURL, "/m/gemini"),
	}
}

func (s *ModelVirtualKeyService) policyView(p domain.SecurityPolicy) ModelVirtualKeyPolicy {
	def, _ := domain.VirtualKeyTTLDays(nil, p.ModelVirtualKeyMaxTTLDays)
	ep := s.endpoints()
	return ModelVirtualKeyPolicy{
		Enabled: p.AllowModelVirtualKeys, MaxTTLDays: p.ModelVirtualKeyMaxTTLDays, DefaultTTLDays: def,
		MemberLimit: p.ModelVirtualKeyMemberLimit, Issuers: p.ModelVirtualKeyIssuers,
		GatewayAvailable: ep != nil, Endpoints: ep,
	}
}

func (s *ModelVirtualKeyService) checkPersonalTokenWrite(ctx context.Context, tenantID, userID string) error {
	if id, _ := auth.FromContext(ctx); id.TokenID != "" && !id.IsServiceAccount() {
		var settings domain.ModelGatewaySettings
		var loadErr error
		if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, func(q *sqlc.Queries) error {
			settings, loadErr = modelGatewaySettings(ctx, q)
			return loadErr
		}); err != nil {
			return fmt.Errorf("load model gateway settings: %w", err)
		}
		if !settings.PersonalTokensManageModelKeys {
			return errs.New(errs.CodePermissionDenied, "personal API tokens cannot manage model API keys").
				WithDetails(map[string]any{"reason": "personal_token"})
		}
	}
	return nil
}

func (s *ModelVirtualKeyService) caller(ctx context.Context, write bool) (string, string, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return "", "", err
	}
	if write {
		if err := s.checkPersonalTokenWrite(ctx, sc.TenantID, p.UserID); err != nil {
			return "", "", err
		}
	}
	return sc.TenantID, p.UserID, nil
}

func loadSecurityPolicy(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.SecurityPolicy, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return domain.SecurityPolicy{}, fmt.Errorf("load security policy of %s: %w", tenantID, err)
	}
	policy, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return policy, fmt.Errorf("decode security policy of %s: %w", tenantID, err)
	}
	return policy, nil
}

func (s *ModelVirtualKeyService) ListMine(ctx context.Context, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	tenantID, userID, err := s.caller(ctx, false)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, tenantID, userID, ModelVirtualKeyFilter{UserID: userID}, pageSize, pageToken)
}

type ModelKeyModel struct {
	Protocol     string
	Slug         string
	Name         string
	RouteGroupID string
}

func (s *ModelVirtualKeyService) ListMineModels(ctx context.Context, projectID string) ([]ModelKeyModel, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	tenantID, userID := sc.TenantID, p.UserID
	if projectID == "" {
		return nil, invalidArgument("project_id", errors.New("project_id is required"))
	}

	readScope := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
	preAuthorized := authz.CanProject(p, "", authz.ProjectRead) == nil

	if preAuthorized {
		err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID}); err != nil {
				return notFoundOr(err, "project")
			}
			return nil
		})
	} else {
		err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
			role, err := projectRole(ctx, q, tenantID, projectID, userID)
			if err != nil {
				return err
			}
			return authz.CanProject(p, role, authz.ProjectRead)
		})
	}
	if err != nil {
		return nil, err
	}

	var groups []sqlc.ListInstanceModelRoutesRow
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		got, err := q.ListInstanceModelRoutes(ctx, tenantID)
		if err != nil {
			return err
		}
		groups = got
		return nil
	}); err != nil {
		return nil, err
	}

	allowed, providerIDs, err := parseProjectRouteGroups(groups, projectID)
	if err != nil {
		return nil, err
	}
	if len(providerIDs) == 0 {
		return nil, nil
	}

	repeatableScope := readScope
	repeatableScope.RepeatableRead = true

	var (
		providers []sqlc.ListModelRouteProvidersRow
		entries   []sqlc.ListModelRouteCatalogEntriesRow
		accounts  []sqlc.ListModelRouteAccountsRow
	)
	if err := withScopeReadBatch(ctx, s.store, repeatableScope,
		func(q *sqlc.Queries) error {
			got, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: providerIDs})
			if err != nil {
				return err
			}
			providers = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, err := q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: tenantID, ProviderIds: providerIDs})
			if err != nil {
				return err
			}
			entries = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, err := q.ListModelRouteAccounts(ctx, sqlc.ListModelRouteAccountsParams{TenantID: tenantID, ProviderIds: providerIDs})
			if err != nil {
				return err
			}
			accounts = got
			return nil
		},
	); err != nil {
		return nil, err
	}

	routes := assembleProjectGatewayRoutes(
		allowed,
		projectID,
		virtualKeyGatewayProtocols,
		providers,
		entries,
		accounts,
		domain.ModelGatewayDefaultModels{},
		domain.ModelGatewayDefaultModels{},
	)
	if len(routes.Models) == 0 {
		return nil, nil
	}

	var (
		rawPolicy       []byte
		rawProjDefaults []byte
		hasProjDefaults bool
	)
	if err := withScopeReadBatch(ctx, s.store, repeatableScope,
		func(q *sqlc.Queries) error {
			got, err := q.GetTenantSecurityPolicy(ctx, tenantID)
			if err != nil {
				return err
			}
			rawPolicy = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, err := q.GetProjectModelGatewayDefaults(ctx, sqlc.GetProjectModelGatewayDefaultsParams{
				TenantID: tenantID, ID: projectID,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			}
			rawProjDefaults = got
			hasProjDefaults = true
			return nil
		},
	); err != nil {
		return nil, err
	}

	var tenantDef, projDef domain.ModelGatewayDefaultModels
	if pol, perr := domain.ParseSecurityPolicy(rawPolicy); perr == nil {
		tenantDef = pol.ModelGatewayDefaultModels
	}
	if hasProjDefaults {
		if parsed, derr := domain.ParseModelGatewayDefaultModels(rawProjDefaults); derr == nil {
			projDef = parsed
		}
	}
	reorderModelsByDefaults(routes.Models, tenantDef, projDef)

	var out []ModelKeyModel
	for _, proto := range virtualKeyGatewayProtocols {
		for _, m := range routes.Models[proto] {
			out = append(out, ModelKeyModel{
				Protocol: proto, Slug: m.Slug, Name: m.Name,
				RouteGroupID: routes.RouteGroupBySlug[m.Slug],
			})
		}
	}
	return out, nil
}

func (s *ModelVirtualKeyService) ListTenant(ctx context.Context, f ModelVirtualKeyFilter, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	sc, _, err := tenantAuth(ctx, authz.ModelVirtualKeyManage)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, sc.TenantID, sc.UserID, f, pageSize, pageToken)
}

func (s *ModelVirtualKeyService) list(ctx context.Context, tenantID, userID string, f ModelVirtualKeyFilter, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	at, before, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	limit := pageLimit(size)
	now := s.clock.Now()
	dayStart, monthStart := utcBudgetWindowStarts(now)
	sc := store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}
	listParams := sqlc.ListModelVirtualKeysParams{
		TenantID: tenantID, UserID: optText(f.UserID), ProjectID: optText(f.ProjectID),
		BeforeCreatedAt: at, BeforeID: before, PageLimit: limit,
	}
	var (
		policy domain.SecurityPolicy
		rows   []sqlc.ListModelVirtualKeysRow
	)
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			got, err := loadSecurityPolicy(ctx, q, tenantID)
			if err != nil {
				return err
			}
			policy = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, err := q.ListModelVirtualKeys(ctx, listParams)
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
	); err != nil {
		return nil, fmt.Errorf("list model virtual keys: %w", err)
	}
	p := buildPage(rows, size,
		func(r sqlc.ListModelVirtualKeysRow) (time.Time, string) { return r.CreatedAt.Time, r.ID },
		func(r sqlc.ListModelVirtualKeysRow) ModelVirtualKeyView { return keyView(r, now) },
	)
	out := &ModelVirtualKeyPage{
		Items:         p.Items,
		NextPageToken: p.NextPageToken,
		Policy:        s.policyView(policy),
	}
	if len(out.Items) == 0 {
		return out, nil
	}
	keyIDs := make([]string, len(out.Items))
	for i, it := range out.Items {
		keyIDs[i] = it.ID
	}
	usageParams := sqlc.ListVirtualKeysLLMUsageBudgetWindowsParams{
		DayStart:      dayStart,
		MonthStart:    monthStart,
		TenantID:      tenantID,
		VirtualKeyIds: keyIDs,
	}
	var usageRows []sqlc.ListVirtualKeysLLMUsageBudgetWindowsRow
	if err := withScopeReadBatch(ctx, s.store, sc, func(q *sqlc.Queries) error {
		got, err := q.ListVirtualKeysLLMUsageBudgetWindows(ctx, usageParams)
		if err != nil {
			return err
		}
		usageRows = got
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list model virtual keys: %w", err)
	}
	byID := make(map[string]sqlc.ListVirtualKeysLLMUsageBudgetWindowsRow, len(usageRows))
	for _, u := range usageRows {
		byID[u.VirtualKeyID] = u
	}
	for i := range out.Items {
		u := byID[out.Items[i].ID]
		usdDaily := u.UsdDaily
		usdMonthly := u.UsdMonthly
		tokDaily := u.TokensDaily
		out.Items[i].UsageUSDDaily = &usdDaily
		out.Items[i].UsageUSDMonthly = &usdMonthly
		out.Items[i].UsageTokensDaily = &tokDaily
	}
	return out, nil
}

func getKeyView(ctx context.Context, q *sqlc.Queries, tenantID, id string, now time.Time) (ModelVirtualKeyView, error) {
	r, err := q.GetModelVirtualKeyView(ctx, sqlc.GetModelVirtualKeyViewParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	v := keyView(sqlc.ListModelVirtualKeysRow(r), now)
	dayStart, monthStart := utcBudgetWindowStarts(now)
	u, uerr := q.GetVirtualKeyLLMUsageBudgetWindow(ctx, sqlc.GetVirtualKeyLLMUsageBudgetWindowParams{
		DayStart:     dayStart,
		MonthStart:   monthStart,
		TenantID:     tenantID,
		VirtualKeyID: optText(id),
	})
	if uerr != nil {
		return ModelVirtualKeyView{}, uerr
	}
	usdDaily := u.UsdDaily
	usdMonthly := u.UsdMonthly
	tokDaily := u.TokensDaily
	v.UsageUSDDaily = &usdDaily
	v.UsageUSDMonthly = &usdMonthly
	v.UsageTokensDaily = &tokDaily
	return v, nil
}

func (s *ModelVirtualKeyService) requireIssuable(policy domain.SecurityPolicy) error {
	if s.endpoints() == nil {
		return errs.New(errs.CodeUnavailable, "the model gateway entry for model API keys is not enabled on this deployment")
	}
	if !policy.AllowModelVirtualKeys {
		return errs.New(errs.CodePermissionDenied, "model API keys are disabled for this tenant").
			WithDetails(map[string]any{"reason": "model_virtual_keys_disabled"})
	}
	return nil
}

func lockIssuer(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID, tenantIssuers string) error {
	row, err := q.LockModelKeyIssuer(ctx, sqlc.LockModelKeyIssuerParams{TenantID: tenantID, ProjectID: projectID, UserID: userID})
	if err != nil {
		return notFoundOr(err, "project")
	}
	if row.MembershipStatus != "active" || row.UserStatus != "active" {
		return errs.New(errs.CodePermissionDenied, "the account is disabled")
	}
	role, err := q.LockModelKeyProjectMember(ctx, sqlc.LockModelKeyProjectMemberParams{
		TenantID: tenantID, ProjectID: projectID, UserID: userID,
	})
	if err != nil {
		return notFoundOr(err, "project")
	}
	if row.ProjectStatus != domain.ProjectActive {
		return errs.New(errs.CodeInvalidState, "project is "+row.ProjectStatus).WithDetails(map[string]any{"status": row.ProjectStatus})
	}
	issuers := domain.EffectiveModelKeyIssuers(tenantIssuers, row.ModelKeyIssuers)
	if !domain.CanIssueModelKey(issuers, domain.ModelKeyIssuer{
		ProjectRole: role, TenantAdmin: row.TenantRole == authz.TenantAdmin, ServiceAccount: ids.IsServiceAccount(userID),
	}) {
		return errs.New(errs.CodePermissionDenied, "only project admins can issue model API keys in this project").
			WithDetails(map[string]any{"reason": "project_admins_only"})
	}
	if ids.IsServiceAccount(userID) {
		sa, err := q.LockModelKeyServiceAccount(ctx, sqlc.LockModelKeyServiceAccountParams{TenantID: tenantID, ID: userID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (sa.Status != "active" || !slices.Contains(sa.Scopes, ScopeWrite))) {
			return errs.New(errs.CodePermissionDenied, "the service account is disabled or lacks the write scope")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *ModelVirtualKeyService) event(ctx context.Context, q *sqlc.Queries, tenantID, keyID, action, actorID, reason string) error {
	return q.InsertModelVirtualKeyEvent(ctx, sqlc.InsertModelVirtualKeyEventParams{
		ID: ids.New(ids.ModelVirtualKeyEvent), TenantID: tenantID, VirtualKeyID: keyID, Action: action,
		ActorID: optText(actorID), Reason: reason, CreatedAt: ts(s.clock.Now()),
	})
}

func checkModelVirtualKeyQuota(ctx context.Context, q *sqlc.Queries, tenantID, userID string, now time.Time, limit int) error {
	n, err := q.CountActiveModelVirtualKeys(ctx, sqlc.CountActiveModelVirtualKeysParams{TenantID: tenantID, UserID: userID, Now: ts(now)})
	if err != nil {
		return err
	}
	if n >= int64(limit) {
		return errs.New(errs.CodeQuotaExceeded, "too many model API keys").
			WithDetails(map[string]any{"limit": limit, "quota": "model_virtual_keys", "scope": "user"})
	}
	return nil
}

func (s *ModelVirtualKeyService) CreateMine(ctx context.Context, in CreateModelVirtualKeyInput) (*IssuedModelVirtualKey, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return nil, err
	}
	name, err := domain.NormalizeVirtualKeyName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	patterns, err := domain.NormalizeModelPatterns(in.ModelPatterns)
	if err != nil {
		return nil, invalidArgument("model_patterns", err)
	}
	groups, err := domain.NormalizeRouteGroupIDs(in.RouteGroupIDs)
	if err != nil {
		return nil, invalidArgument("route_group_ids", err)
	}
	if in.ProjectID == "" {
		return nil, invalidArgument("project_id", errors.New("project_id is required"))
	}
	if err := validateBudgetUSDBounded("budget_usd_daily", in.BudgetUSDDaily, maxBudgetUSDDaily); err != nil {
		return nil, err
	}
	if err := validateBudgetUSDBounded("budget_usd_monthly", in.BudgetUSDMonthly, maxBudgetUSDMonthly); err != nil {
		return nil, err
	}
	if err := validateBudgetTokens("budget_tokens_daily", in.BudgetTokensDaily); err != nil {
		return nil, err
	}
	if err := validateMaxConcurrency("max_concurrency", in.MaxConcurrency); err != nil {
		return nil, err
	}
	budgetDailyNum, err := float64OptNumeric(in.BudgetUSDDaily)
	if err != nil {
		return nil, invalidArgument("budget_usd_daily", err)
	}
	budgetMonthlyNum, err := float64OptNumeric(in.BudgetUSDMonthly)
	if err != nil {
		return nil, invalidArgument("budget_usd_monthly", err)
	}
	budgetTokensDaily := optInt8Positive(in.BudgetTokensDaily)
	maxConc := optInt4Positive(in.MaxConcurrency)
	keyID := ids.New(ids.ModelVirtualKey)
	token, hash, last4, err := auth.NewVirtualKeyToken(keyID)
	if err != nil {
		return nil, err
	}
	out := &IssuedModelVirtualKey{Token: token, Endpoints: s.endpoints()}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockModelVirtualKeyQuota(ctx, sqlc.LockModelVirtualKeyQuotaParams{TenantID: tenantID, UserID: userID}); err != nil {
			return err
		}
		now := s.clock.Now()
		policy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		if err := s.requireIssuable(policy); err != nil {
			return err
		}
		days, err := domain.VirtualKeyTTLDays(in.TTLDays, policy.ModelVirtualKeyMaxTTLDays)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "ttl_days", "max": policy.ModelVirtualKeyMaxTTLDays})
		}
		if err := lockIssuer(ctx, q, tenantID, in.ProjectID, userID, policy.ModelVirtualKeyIssuers); err != nil {
			return err
		}
		if in.InstanceID != "" {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: in.InstanceID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (inst.OwnerID != userID || inst.ProjectID != in.ProjectID)) {
				return errs.NotFound("instance")
			}
			if err != nil {
				return err
			}
		}
		if len(groups) > 0 {
			n, err := q.CountTenantRouteGroups(ctx, sqlc.CountTenantRouteGroupsParams{TenantID: tenantID, Ids: groups})
			if err != nil {
				return err
			}
			if int(n) != len(groups) {
				return invalidArgument("route_group_ids", errors.New("unknown route group"))
			}
		}
		if err := checkModelVirtualKeyQuota(ctx, q, tenantID, userID, now, policy.ModelVirtualKeyMemberLimit); err != nil {
			return err
		}
		rec, err := q.CreateModelVirtualKey(ctx, sqlc.CreateModelVirtualKeyParams{
			ID: keyID, TenantID: tenantID, UserID: userID, ProjectID: in.ProjectID, InstanceID: optText(in.InstanceID),
			Name: name, RouteGroupIds: groups, ModelPatterns: patterns, SecretHash: hash, Last4: last4,
			ExpiresAt: ts(now.Add(time.Duration(days) * 24 * time.Hour)), CreatedBy: optText(userID), Now: ts(now),
			BudgetUsdDaily: budgetDailyNum, BudgetUsdMonthly: budgetMonthlyNum, BudgetTokensDaily: budgetTokensDaily, MaxConcurrency: maxConc,
		})
		if err != nil {
			return err
		}
		if err := s.event(ctx, q, tenantID, rec.ID, "issue", userID, ""); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createMyModelKey", ResourceType: "model_virtual_key", ResourceID: rec.ID,
			Params: map[string]any{
				"project_id": in.ProjectID, "instance_id": in.InstanceID, "name": name, "ttl_days": days,
				"route_group_ids": groups, "model_patterns": patterns, "expires_at": rec.ExpiresAt.Time,
				"budget_usd_daily": numericOptFloat64(budgetDailyNum), "budget_usd_monthly": numericOptFloat64(budgetMonthlyNum),
				"budget_tokens_daily": int8OptPtr(budgetTokensDaily), "max_concurrency": int4OptPtr(maxConc),
			},
		}); err != nil {
			return err
		}
		out.ModelVirtualKeyView, err = getKeyView(ctx, q, tenantID, rec.ID, now)
		if err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err != nil {
		return nil, fmt.Errorf("create model virtual key: %w", err)
	}
	invalidateModelGatewayCache(tenantID)
	return out, nil
}

func (s *ModelVirtualKeyService) RotateMine(ctx context.Context, keyID string, ttlDays *int) (*IssuedModelVirtualKey, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return nil, err
	}
	if !ids.Valid(ids.ModelVirtualKey, keyID) {
		return nil, errs.NotFound("model virtual key")
	}
	token, hash, last4, err := auth.NewVirtualKeyToken(keyID)
	if err != nil {
		return nil, err
	}
	out := &IssuedModelVirtualKey{Token: token, Endpoints: s.endpoints()}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := q.LockModelVirtualKeyQuota(ctx, sqlc.LockModelVirtualKeyQuotaParams{TenantID: tenantID, UserID: userID}); err != nil {
			return err
		}
		now := s.clock.Now()
		k, err := q.GetModelVirtualKeyForUpdate(ctx, sqlc.GetModelVirtualKeyForUpdateParams{TenantID: tenantID, ID: keyID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && k.UserID != userID) {
			return errs.NotFound("model virtual key")
		}
		if err != nil {
			return err
		}
		if k.RevokedAt.Valid {
			return errs.New(errs.CodeInvalidState, "the model API key is revoked").WithDetails(map[string]any{"status": domain.VirtualKeyRevoked})
		}
		policy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		if err := s.requireIssuable(policy); err != nil {
			return err
		}
		days, err := domain.VirtualKeyTTLDays(ttlDays, policy.ModelVirtualKeyMaxTTLDays)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "ttl_days", "max": policy.ModelVirtualKeyMaxTTLDays})
		}
		if err := lockIssuer(ctx, q, tenantID, k.ProjectID, userID, policy.ModelVirtualKeyIssuers); err != nil {
			return err
		}
		if !k.ExpiresAt.Time.After(now) {
			if err := checkModelVirtualKeyQuota(ctx, q, tenantID, userID, now, policy.ModelVirtualKeyMemberLimit); err != nil {
				return err
			}
		}
		rec, err := q.RotateModelVirtualKey(ctx, sqlc.RotateModelVirtualKeyParams{
			TenantID: tenantID, ID: keyID, SecretHash: hash, Last4: last4,
			ExpiresAt: ts(now.Add(time.Duration(days) * 24 * time.Hour)), Now: ts(now),
		})
		if err != nil {
			return err
		}
		if err := s.event(ctx, q, tenantID, keyID, "rotate", userID, ""); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "rotateMyModelKey", ResourceType: "model_virtual_key", ResourceID: keyID,
			Params: map[string]any{"ttl_days": days, "expires_at": rec.ExpiresAt.Time},
		}); err != nil {
			return err
		}
		out.ModelVirtualKeyView, err = getKeyView(ctx, q, tenantID, keyID, now)
		if err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err != nil {
		return nil, fmt.Errorf("rotate model virtual key %s: %w", keyID, err)
	}
	invalidateModelGatewayCache(tenantID)
	return out, nil
}

type UpdateModelVirtualKeyInput struct {
	Name              *string
	InstanceID        *string
	RouteGroupIDs     *[]string
	ModelPatterns     *[]string
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
}

func (s *ModelVirtualKeyService) UpdateMine(ctx context.Context, keyID string, in UpdateModelVirtualKeyInput) (ModelVirtualKeyView, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.update(ctx, tenantID, userID, keyID, true, "updateMyModelKey", in)
}

func (s *ModelVirtualKeyService) UpdateTenant(ctx context.Context, keyID string, in UpdateModelVirtualKeyInput) (ModelVirtualKeyView, error) {
	sc, p, err := tenantAuth(ctx, authz.ModelVirtualKeyManage)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	if err := s.checkPersonalTokenWrite(ctx, sc.TenantID, p.UserID); err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.update(ctx, sc.TenantID, p.UserID, keyID, false, "updateModelVirtualKey", in)
}

func (s *ModelVirtualKeyService) update(ctx context.Context, tenantID, actorID, keyID string, own bool, action string, in UpdateModelVirtualKeyInput) (ModelVirtualKeyView, error) {
	if !ids.Valid(ids.ModelVirtualKey, keyID) {
		return ModelVirtualKeyView{}, errs.NotFound("model virtual key")
	}
	var newName *string
	if in.Name != nil {
		n, err := domain.NormalizeVirtualKeyName(*in.Name)
		if err != nil {
			return ModelVirtualKeyView{}, invalidArgument("name", err)
		}
		newName = &n
	}
	var newPatterns *[]string
	if in.ModelPatterns != nil {
		p, err := domain.NormalizeModelPatterns(*in.ModelPatterns)
		if err != nil {
			return ModelVirtualKeyView{}, invalidArgument("model_patterns", err)
		}
		newPatterns = &p
	}
	var newGroups *[]string
	if in.RouteGroupIDs != nil {
		g, err := domain.NormalizeRouteGroupIDs(*in.RouteGroupIDs)
		if err != nil {
			return ModelVirtualKeyView{}, invalidArgument("route_group_ids", err)
		}
		newGroups = &g
	}
	if in.BudgetUSDDaily != nil && *in.BudgetUSDDaily != 0 {
		if err := validateBudgetUSDBounded("budget_usd_daily", in.BudgetUSDDaily, maxBudgetUSDDaily); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}
	if in.BudgetUSDMonthly != nil && *in.BudgetUSDMonthly != 0 {
		if err := validateBudgetUSDBounded("budget_usd_monthly", in.BudgetUSDMonthly, maxBudgetUSDMonthly); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}
	if in.BudgetTokensDaily != nil && *in.BudgetTokensDaily != 0 {
		if err := validateBudgetTokens("budget_tokens_daily", in.BudgetTokensDaily); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}
	if in.MaxConcurrency != nil && *in.MaxConcurrency != 0 {
		if err := validateMaxConcurrency("max_concurrency", in.MaxConcurrency); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}

	now := s.clock.Now()
	var out ModelVirtualKeyView
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: actorID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		k, err := q.GetModelVirtualKeyForUpdate(ctx, sqlc.GetModelVirtualKeyForUpdateParams{TenantID: tenantID, ID: keyID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && own && k.UserID != actorID) {
			return errs.NotFound("model virtual key")
		}
		if err != nil {
			return err
		}
		if k.RevokedAt.Valid {
			return errs.New(errs.CodeInvalidState, "revoked model virtual key cannot be updated")
		}
		if own {
			policy, err := loadSecurityPolicy(ctx, q, tenantID)
			if err != nil {
				return err
			}
			if err := s.requireIssuable(policy); err != nil {
				return err
			}
			if err := lockIssuer(ctx, q, tenantID, k.ProjectID, actorID, policy.ModelVirtualKeyIssuers); err != nil {
				return err
			}
		}
		nameVal := k.Name
		if newName != nil {
			nameVal = *newName
		}
		instanceVal := k.InstanceID
		if in.InstanceID != nil {
			instID := strings.TrimSpace(*in.InstanceID)
			if instID == "" {
				instanceVal = pgtype.Text{}
			} else {
				inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
				if errors.Is(err, pgx.ErrNoRows) || (err == nil && (inst.OwnerID != k.UserID || inst.ProjectID != k.ProjectID)) {
					return errs.NotFound("instance")
				}
				if err != nil {
					return err
				}
				instanceVal = optText(instID)
			}
		}
		groupsVal := k.RouteGroupIds
		if newGroups != nil {
			if len(*newGroups) > 0 {
				n, err := q.CountTenantRouteGroups(ctx, sqlc.CountTenantRouteGroupsParams{TenantID: tenantID, Ids: *newGroups})
				if err != nil {
					return err
				}
				if int(n) != len(*newGroups) {
					return invalidArgument("route_group_ids", errors.New("unknown route group"))
				}
			}
			groupsVal = *newGroups
		}
		patternsVal := k.ModelPatterns
		if newPatterns != nil {
			patternsVal = *newPatterns
		}
		budgetDailyVal := k.BudgetUsdDaily
		if in.BudgetUSDDaily != nil {
			if *in.BudgetUSDDaily == 0 {
				budgetDailyVal = pgtype.Numeric{}
			} else {
				budgetDailyVal, err = float64OptNumeric(in.BudgetUSDDaily)
				if err != nil {
					return invalidArgument("budget_usd_daily", err)
				}
			}
		}
		budgetMonthlyVal := k.BudgetUsdMonthly
		if in.BudgetUSDMonthly != nil {
			if *in.BudgetUSDMonthly == 0 {
				budgetMonthlyVal = pgtype.Numeric{}
			} else {
				budgetMonthlyVal, err = float64OptNumeric(in.BudgetUSDMonthly)
				if err != nil {
					return invalidArgument("budget_usd_monthly", err)
				}
			}
		}
		budgetTokensVal := k.BudgetTokensDaily
		if in.BudgetTokensDaily != nil {
			if *in.BudgetTokensDaily == 0 {
				budgetTokensVal = pgtype.Int8{}
			} else {
				budgetTokensVal = optInt8Positive(in.BudgetTokensDaily)
			}
		}
		maxConcVal := k.MaxConcurrency
		if in.MaxConcurrency != nil {
			if *in.MaxConcurrency == 0 {
				maxConcVal = pgtype.Int4{}
			} else {
				maxConcVal = optInt4Positive(in.MaxConcurrency)
			}
		}
		if _, err := q.UpdateModelVirtualKey(ctx, sqlc.UpdateModelVirtualKeyParams{
			TenantID: tenantID, ID: keyID, Name: nameVal, InstanceID: instanceVal,
			RouteGroupIds: groupsVal, ModelPatterns: patternsVal,
			BudgetUsdDaily: budgetDailyVal, BudgetUsdMonthly: budgetMonthlyVal,
			BudgetTokensDaily: budgetTokensVal, MaxConcurrency: maxConcVal, Now: ts(now),
		}); err != nil {
			return err
		}
		if err := s.event(ctx, q, tenantID, keyID, "update", actorID, ""); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "model_virtual_key", ResourceID: keyID,
			Params: map[string]any{
				"user_id": k.UserID, "project_id": k.ProjectID,
				"name": nameVal, "route_group_ids": groupsVal, "model_patterns": patternsVal,
			},
		}); err != nil {
			return err
		}
		out, err = getKeyView(ctx, q, tenantID, keyID, now)
		if err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err != nil {
		return ModelVirtualKeyView{}, fmt.Errorf("update model virtual key %s: %w", keyID, err)
	}
	invalidateModelGatewayCache(tenantID)
	return out, nil
}

func (s *ModelVirtualKeyService) RevokeMine(ctx context.Context, keyID string) (ModelVirtualKeyView, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.revoke(ctx, tenantID, userID, keyID, true, domain.VirtualKeyRevokedByOwner, "revokeMyModelKey")
}

func (s *ModelVirtualKeyService) RevokeTenant(ctx context.Context, keyID string) (ModelVirtualKeyView, error) {
	sc, p, err := tenantAuth(ctx, authz.ModelVirtualKeyManage)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	if err := s.checkPersonalTokenWrite(ctx, sc.TenantID, p.UserID); err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.revoke(ctx, sc.TenantID, p.UserID, keyID, false, domain.VirtualKeyRevokedByTenantAdmin, "revokeModelVirtualKey")
}

func (s *ModelVirtualKeyService) revoke(ctx context.Context, tenantID, userID, keyID string, own bool, reason, action string) (ModelVirtualKeyView, error) {
	if !ids.Valid(ids.ModelVirtualKey, keyID) {
		return ModelVirtualKeyView{}, errs.NotFound("model virtual key")
	}
	now := s.clock.Now()
	var out ModelVirtualKeyView
	changedAny := false
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		k, err := q.GetModelVirtualKeyForUpdate(ctx, sqlc.GetModelVirtualKeyForUpdateParams{TenantID: tenantID, ID: keyID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && own && k.UserID != userID) {
			return errs.NotFound("model virtual key")
		}
		if err != nil {
			return err
		}
		changed := !k.RevokedAt.Valid
		if changed {
			if _, err := q.RevokeModelVirtualKey(ctx, sqlc.RevokeModelVirtualKeyParams{
				TenantID: tenantID, ID: keyID, Now: ts(now), Reason: text(reason), RevokedBy: optText(userID),
			}); err != nil {
				return err
			}
			if err := s.event(ctx, q, tenantID, keyID, "revoke", userID, reason); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "model_virtual_key", ResourceID: keyID,
			Params: map[string]any{"user_id": k.UserID, "project_id": k.ProjectID, "changed": changed},
		}); err != nil {
			return err
		}
		out, err = getKeyView(ctx, q, tenantID, keyID, now)
		if err != nil {
			return err
		}
		if changed {
			changedAny = true
			return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
		}
		return nil
	})
	if err != nil {
		return ModelVirtualKeyView{}, fmt.Errorf("revoke model virtual key %s: %w", keyID, err)
	}
	if changedAny {
		invalidateModelGatewayCache(tenantID)
	}
	return out, nil
}

func RevokeModelVirtualKeysFor(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID, reason, actorID string) (int, error) {
	revoked, err := q.RevokeModelVirtualKeysFor(ctx, sqlc.RevokeModelVirtualKeysForParams{
		TenantID: tenantID, ProjectID: optText(projectID), UserID: optText(userID), Reason: text(reason), RevokedBy: optText(actorID),
	})
	if err != nil {
		return 0, fmt.Errorf("revoke model virtual keys: %w", err)
	}
	if len(revoked) == 0 {
		return 0, nil
	}
	eventIDs := make([]string, len(revoked))
	for i := range revoked {
		eventIDs[i] = ids.New(ids.ModelVirtualKeyEvent)
	}
	if err := q.InsertModelVirtualKeyEventsBatch(ctx, sqlc.InsertModelVirtualKeyEventsBatchParams{
		Ids:           eventIDs,
		TenantID:      tenantID,
		VirtualKeyIds: revoked,
		Action:        "revoke",
		ActorID:       optText(actorID),
		Reason:        reason,
	}); err != nil {
		return 0, fmt.Errorf("record model virtual key event: %w", err)
	}
	return len(revoked), nil
}

type virtualKeyAuthCacheEntry struct {
	keyID                   string
	tenantID                string
	secretHash              string
	expiresAt               time.Time
	cacheExpiresAt          time.Time
	auditVirtualKeyRequests bool
	caller                  gateway.ModelCaller
	cachedAtSeq             uint64
	lruElem                 *list.Element
}

type virtualKeyPubSubHealth struct {
	alive func() bool
}

type ModelVirtualKeyAuthService struct {
	store      Store
	clock      clock.Clock
	logger     *slog.Logger
	audit      *audit.Recorder
	touchEvery time.Duration

	cacheTTL           atomic.Int64
	cacheMaxEntries    atomic.Int64
	closed             atomic.Bool
	singleProcessCache atomic.Bool
	pubsubAttached     atomic.Bool
	pubsubLive         atomic.Bool
	ignoreLocalBus     atomic.Bool
	pubsubHealth       atomic.Pointer[virtualKeyPubSubHealth]

	pubsubMu               sync.Mutex
	pubsubCancel           context.CancelFunc
	pubsubDone             chan struct{}
	pubsubReadyCh          chan struct{}
	pubsubReadyClosed      bool
	testBeforeHandlePubSub func()

	invalidationSeq atomic.Uint64
	globalEpoch     atomic.Uint64
	tenantEpochs    sync.Map

	cacheMu       sync.Mutex
	cache         map[string]*virtualKeyAuthCacheEntry
	cacheByTenant map[string]map[string]*virtualKeyAuthCacheEntry
	cacheLRU      *list.List
	sfGroup       singleflight.Group

	mu      sync.Mutex
	denied  map[string]time.Time
	unknown map[string]time.Time
}

const (
	unknownKeyTTL                    = 30 * time.Second
	maxUnknownKeys                   = 10_000
	maxDeniedEntries                 = 10_000
	defaultVirtualKeyCacheTTL        = 15 * time.Second
	defaultVirtualKeyCacheMaxEntries = 16_384
	virtualKeyCacheFetchTimeout      = 15 * time.Second
)

func NewModelVirtualKeyAuthService(s Store, c clock.Clock, logger *slog.Logger) *ModelVirtualKeyAuthService {
	if c == nil {
		c = clock.Real{}
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	svc := &ModelVirtualKeyAuthService{
		store:         s,
		clock:         c,
		logger:        logger,
		touchEvery:    time.Minute,
		cache:         make(map[string]*virtualKeyAuthCacheEntry),
		cacheByTenant: make(map[string]map[string]*virtualKeyAuthCacheEntry),
		cacheLRU:      list.New(),
		denied:        map[string]time.Time{},
		unknown:       map[string]time.Time{},
	}
	svc.cacheTTL.Store(int64(defaultVirtualKeyCacheTTL))
	svc.cacheMaxEntries.Store(defaultVirtualKeyCacheMaxEntries)
	gatewayCacheBus.registerVirtualKeyAuth(svc)
	return svc
}

func (s *ModelVirtualKeyAuthService) WithAudit(rec *audit.Recorder) *ModelVirtualKeyAuthService {
	s.audit = rec
	return s
}

func (s *ModelVirtualKeyAuthService) SetCacheTTL(d time.Duration) {
	if s == nil {
		return
	}
	s.cacheTTL.Store(int64(d))
}

func (s *ModelVirtualKeyAuthService) EnableSingleProcessCache() {
	if s == nil {
		return
	}
	s.singleProcessCache.Store(true)
}

func (s *ModelVirtualKeyAuthService) PubSubLive() bool {
	if s == nil || !s.pubsubLive.Load() {
		return false
	}
	if h := s.pubsubHealth.Load(); h != nil && h.alive != nil && !h.alive() {
		return false
	}
	return true
}

func (s *ModelVirtualKeyAuthService) effectiveCacheTTL() time.Duration {
	ttl := time.Duration(s.cacheTTL.Load())
	if ttl < 0 {
		return 0
	}
	if ttl == 0 {
		return defaultVirtualKeyCacheTTL
	}
	return ttl
}

func (s *ModelVirtualKeyAuthService) effectiveCacheMaxEntries() int {
	n := int(s.cacheMaxEntries.Load())
	if n <= 0 {
		return defaultVirtualKeyCacheMaxEntries
	}
	return n
}

func (s *ModelVirtualKeyAuthService) cacheActive() bool {
	if s == nil || s.closed.Load() || s.effectiveCacheTTL() <= 0 {
		return false
	}
	if s.pubsubAttached.Load() {
		return s.PubSubLive()
	}
	return s.singleProcessCache.Load()
}

func storeMaxUint64(dst *atomic.Uint64, val uint64) {
	for {
		cur := dst.Load()
		if cur >= val {
			return
		}
		if dst.CompareAndSwap(cur, val) {
			return
		}
	}
}

func (s *ModelVirtualKeyAuthService) tenantCounter(tenantID string) *atomic.Uint64 {
	if v, ok := s.tenantEpochs.Load(tenantID); ok {
		return v.(*atomic.Uint64)
	}
	c := &atomic.Uint64{}
	actual, _ := s.tenantEpochs.LoadOrStore(tenantID, c)
	return actual.(*atomic.Uint64)
}

func (s *ModelVirtualKeyAuthService) tenantSeq(tenantID string) uint64 {
	if tenantID == "" {
		return 0
	}
	if v, ok := s.tenantEpochs.Load(tenantID); ok {
		return v.(*atomic.Uint64).Load()
	}
	return 0
}

func (s *ModelVirtualKeyAuthService) AttachPubSub(bus pubsub.Bus, logger *slog.Logger) {
	if s == nil {
		return
	}
	s.stopPubSub()

	s.pubsubMu.Lock()
	if s.closed.Load() {
		s.pubsubMu.Unlock()
		return
	}
	s.pubsubAttached.Store(true)
	s.singleProcessCache.Store(false)
	s.pubsubLive.Store(false)
	s.pubsubReadyCh = make(chan struct{})
	s.pubsubReadyClosed = false
	if bus == nil {
		s.pubsubMu.Unlock()
		s.InvalidateAll()
		return
	}
	subCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.pubsubCancel = cancel
	s.pubsubDone = done
	s.pubsubMu.Unlock()

	s.InvalidateAll()
	go s.runPubSubLoop(subCtx, bus, logger, done)
}

func (s *ModelVirtualKeyAuthService) WaitPubSubReady(ctx context.Context) error {
	if s == nil {
		return errors.New("model virtual key auth service is nil")
	}
	s.pubsubMu.Lock()
	if s.pubsubLive.Load() {
		s.pubsubMu.Unlock()
		return nil
	}
	ch := s.pubsubReadyCh
	s.pubsubMu.Unlock()
	if ch == nil {
		return errors.New("pubsub is not attached")
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *ModelVirtualKeyAuthService) stopPubSub() {
	s.pubsubMu.Lock()
	cancel := s.pubsubCancel
	done := s.pubsubDone
	s.pubsubCancel = nil
	s.pubsubDone = nil
	s.pubsubMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *ModelVirtualKeyAuthService) markPubSubUp() {
	s.InvalidateAll()
	s.pubsubMu.Lock()
	if s.closed.Load() {
		s.pubsubMu.Unlock()
		return
	}
	s.pubsubLive.Store(true)
	if s.pubsubReadyCh != nil && !s.pubsubReadyClosed {
		close(s.pubsubReadyCh)
		s.pubsubReadyClosed = true
	}
	s.pubsubMu.Unlock()
}

func (s *ModelVirtualKeyAuthService) markPubSubDown() {
	s.pubsubLive.Store(false)
	s.pubsubHealth.Store(nil)
	s.InvalidateAll()
	s.pubsubMu.Lock()
	if s.pubsubReadyClosed {
		s.pubsubReadyCh = make(chan struct{})
		s.pubsubReadyClosed = false
	}
	s.pubsubMu.Unlock()
}

func (s *ModelVirtualKeyAuthService) handlePubSubNotification(payload []byte) {
	if fn := s.testBeforeHandlePubSub; fn != nil {
		fn()
	}
	scope, tenantID := parseModelGatewayCachePayload(payload)
	if scope == modelGatewayCacheScopeRoute {
		return
	}
	if tenantID == "" {
		s.InvalidateAll()
		return
	}
	s.InvalidateTenant(tenantID)
}

func (s *ModelVirtualKeyAuthService) runPubSubLoop(ctx context.Context, bus pubsub.Bus, logger *slog.Logger, done chan struct{}) {
	defer close(done)
	backoff := 200 * time.Millisecond
	for ctx.Err() == nil && !s.closed.Load() {
		established, permanentClose := s.runPubSubSession(ctx, bus, logger, backoff)
		if permanentClose || ctx.Err() != nil || s.closed.Load() {
			return
		}
		if established {
			backoff = 200 * time.Millisecond
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return
			}
			continue
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

func (s *ModelVirtualKeyAuthService) runPubSubSession(ctx context.Context, bus pubsub.Bus, logger *slog.Logger, retryIn time.Duration) (established bool, permanentClose bool) {
	subCtx, cancelSub := context.WithCancel(ctx)
	defer cancelSub()

	var (
		ch  <-chan []byte
		err error
	)
	if lb, ok := bus.(pubsub.LiveBus); ok {
		var sub pubsub.Subscription
		sub, err = lb.SubscribeLive(subCtx, ModelGatewayCacheChannel)
		if err == nil {
			s.pubsubHealth.Store(&virtualKeyPubSubHealth{alive: sub.Alive})
			ch = sub.Events()
		}
	} else {
		ch, err = bus.Subscribe(subCtx, ModelGatewayCacheChannel)
	}
	if err != nil {
		s.markPubSubDown()
		if errors.Is(err, pubsub.ErrBusClosed) {
			return false, true
		}
		if logger != nil && ctx.Err() == nil && !s.closed.Load() {
			logger.Warn("model virtual key cache pubsub subscribe failed; bypassing cache",
				"channel", ModelGatewayCacheChannel, "error", err, "retry_in", retryIn)
		}
		return false, false
	}
	s.markPubSubUp()
	defer s.markPubSubDown()

	for {
		select {
		case <-ctx.Done():
			return true, false
		case payload, ok := <-ch:
			if !ok {
				s.markPubSubDown()
				if logger != nil && ctx.Err() == nil && !s.closed.Load() {
					logger.Warn("model virtual key cache pubsub disconnected; purged cache and bypassing until reconnect",
						"channel", ModelGatewayCacheChannel)
				}
				return true, false
			}
			s.handlePubSubNotification(payload)
		}
	}
}

func (s *ModelVirtualKeyAuthService) InvalidateAll() {
	if s == nil {
		return
	}
	seq := s.invalidationSeq.Add(1)
	storeMaxUint64(&s.globalEpoch, seq)

	s.cacheMu.Lock()
	clear(s.cache)
	clear(s.cacheByTenant)
	if s.cacheLRU != nil {
		s.cacheLRU.Init()
	}
	s.cacheMu.Unlock()

	s.mu.Lock()
	clear(s.unknown)
	s.mu.Unlock()
}

func (s *ModelVirtualKeyAuthService) InvalidateTenant(tenantID string) {
	if s == nil {
		return
	}
	if tenantID == "" {
		s.InvalidateAll()
		return
	}
	seq := s.invalidationSeq.Add(1)
	storeMaxUint64(s.tenantCounter(tenantID), seq)

	s.cacheMu.Lock()
	if byKey := s.cacheByTenant[tenantID]; len(byKey) > 0 {
		for keyID, e := range byKey {
			if e.lruElem != nil && s.cacheLRU != nil {
				s.cacheLRU.Remove(e.lruElem)
				e.lruElem = nil
			}
			delete(s.cache, keyID)
		}
		delete(s.cacheByTenant, tenantID)
	}
	s.cacheMu.Unlock()

	s.mu.Lock()
	clear(s.unknown)
	s.mu.Unlock()
}

func (s *ModelVirtualKeyAuthService) Close() error {
	if s == nil {
		return nil
	}
	s.closed.Store(true)
	s.pubsubLive.Store(false)
	s.stopPubSub()
	s.InvalidateAll()
	return nil
}

func (s *ModelVirtualKeyAuthService) removeEntryLocked(e *virtualKeyAuthCacheEntry) {
	if e == nil {
		return
	}
	if e.lruElem != nil && s.cacheLRU != nil {
		s.cacheLRU.Remove(e.lruElem)
		e.lruElem = nil
	}
	delete(s.cache, e.keyID)
	if byKey := s.cacheByTenant[e.tenantID]; byKey != nil {
		delete(byKey, e.keyID)
		if len(byKey) == 0 {
			delete(s.cacheByTenant, e.tenantID)
		}
	}
}

func (s *ModelVirtualKeyAuthService) evictKey(keyID string) {
	s.cacheMu.Lock()
	if e, ok := s.cache[keyID]; ok {
		s.removeEntryLocked(e)
	}
	s.cacheMu.Unlock()
}

func cloneModelCaller(in gateway.ModelCaller) gateway.ModelCaller {
	out := in
	out.RouteGroupIDs = slices.Clone(in.RouteGroupIDs)
	out.ModelPatterns = slices.Clone(in.ModelPatterns)
	out.BudgetUSDDaily = clonePtr(in.BudgetUSDDaily)
	out.BudgetUSDMonthly = clonePtr(in.BudgetUSDMonthly)
	out.BudgetTokensDaily = clonePtr(in.BudgetTokensDaily)
	out.MaxConcurrency = clonePtr(in.MaxConcurrency)
	return out
}

func (s *ModelVirtualKeyAuthService) getCachedAuth(keyID string, now time.Time) (virtualKeyAuthCacheEntry, bool) {
	if !s.cacheActive() {
		return virtualKeyAuthCacheEntry{}, false
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if !s.cacheActive() {
		return virtualKeyAuthCacheEntry{}, false
	}
	e, ok := s.cache[keyID]
	if !ok {
		return virtualKeyAuthCacheEntry{}, false
	}
	if !now.Before(e.cacheExpiresAt) || e.cachedAtSeq < s.globalEpoch.Load() || e.cachedAtSeq < s.tenantSeq(e.tenantID) {
		s.removeEntryLocked(e)
		return virtualKeyAuthCacheEntry{}, false
	}
	if e.lruElem != nil && s.cacheLRU != nil {
		s.cacheLRU.MoveToFront(e.lruElem)
	}
	out := *e
	out.lruElem = nil
	out.caller = cloneModelCaller(e.caller)
	return out, true
}

func (s *ModelVirtualKeyAuthService) putCachedAuth(entry virtualKeyAuthCacheEntry, now time.Time, startSeq uint64) {
	if !s.cacheActive() || !now.Before(entry.cacheExpiresAt) {
		return
	}
	if s.globalEpoch.Load() > startSeq || s.tenantSeq(entry.tenantID) > startSeq {
		return
	}
	maxEntries := s.effectiveCacheMaxEntries()
	copied := entry
	copied.caller = cloneModelCaller(entry.caller)
	copied.cachedAtSeq = startSeq

	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.closed.Load() || !s.cacheActive() || !now.Before(copied.cacheExpiresAt) {
		return
	}
	if s.globalEpoch.Load() > startSeq || s.tenantSeq(copied.tenantID) > startSeq {
		return
	}
	if s.cache == nil {
		s.cache = make(map[string]*virtualKeyAuthCacheEntry)
	}
	if s.cacheByTenant == nil {
		s.cacheByTenant = make(map[string]map[string]*virtualKeyAuthCacheEntry)
	}
	if s.cacheLRU == nil {
		s.cacheLRU = list.New()
	}
	if existing, ok := s.cache[copied.keyID]; ok {
		s.removeEntryLocked(existing)
	}
	for len(s.cache) >= maxEntries {
		back := s.cacheLRU.Back()
		if back == nil {
			break
		}
		s.removeEntryLocked(back.Value.(*virtualKeyAuthCacheEntry))
	}
	stored := &copied
	stored.lruElem = s.cacheLRU.PushFront(stored)
	s.cache[stored.keyID] = stored
	byKey := s.cacheByTenant[stored.tenantID]
	if byKey == nil {
		byKey = make(map[string]*virtualKeyAuthCacheEntry)
		s.cacheByTenant[stored.tenantID] = byKey
	}
	byKey[stored.keyID] = stored
}

var _ gateway.VirtualKeyAuthenticator = (*ModelVirtualKeyAuthService)(nil)

const denyEventEvery = time.Minute

func (s *ModelVirtualKeyAuthService) AuthenticateVirtualKey(ctx context.Context, token string) (gateway.ModelCaller, error) {
	keyID, ok := auth.ParseVirtualKeyToken(token)
	if !ok {
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	if err := ctx.Err(); err != nil {
		return gateway.ModelCaller{}, err
	}
	now := s.clock.Now()
	if s.cacheActive() {
		if s.knownAbsent(keyID) {
			return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
		}
		if entry, hit := s.getCachedAuth(keyID, now); hit {
			if !auth.VirtualKeyMatches(token, entry.secretHash) {
				s.recordDeny(ctx, entry.tenantID, entry.keyID, domain.VirtualKeyDenySecret)
				return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
			}
			if !now.Before(entry.expiresAt) {
				s.evictKey(keyID)
			} else {
				if s.audit != nil && entry.auditVirtualKeyRequests {
					if err := s.auditRequest(ctx, entry.caller); err != nil {
						return gateway.ModelCaller{}, err
					}
				}
				return entry.caller, nil
			}
		}
	}

	useCache := s.cacheActive()
	startSeq := s.invalidationSeq.Load()
	startedAt := s.clock.Now()

	fetchRow := func(loadCtx context.Context) (sqlc.GetModelVirtualKeyAuthByIDRow, error) {
		var row sqlc.GetModelVirtualKeyAuthByIDRow
		err := withScopeReadBatch(loadCtx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			row, err = q.GetModelVirtualKeyAuthByID(loadCtx, keyID)
			return err
		})
		return row, err
	}

	var (
		row sqlc.GetModelVirtualKeyAuthByIDRow
		err error
	)
	if useCache {
		sfKey := keyID + "\x00" + strconv.FormatUint(startSeq, 10)
		res, sfErr, _ := s.sfGroup.Do(sfKey, func() (any, error) {
			loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), virtualKeyCacheFetchTimeout)
			defer cancel()
			return fetchRow(loadCtx)
		})
		if ctxErr := ctx.Err(); ctxErr != nil {
			return gateway.ModelCaller{}, ctxErr
		}
		err = sfErr
		if err == nil {
			row = res.(sqlc.GetModelVirtualKeyAuthByIDRow)
		}
	} else {
		row, err = fetchRow(ctx)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if useCache {
			s.rememberAbsent(keyID, startSeq)
		}
		s.logger.DebugContext(ctx, "model virtual key denied", "reason", domain.VirtualKeyDenyMalformedOrAbsent)
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	if err != nil {
		return gateway.ModelCaller{}, fmt.Errorf("load model virtual key: %w", err)
	}
	policy, err := domain.ParseSecurityPolicy(row.SecurityPolicy)
	if err != nil {
		s.logger.ErrorContext(ctx, "parse tenant security policy for a model virtual key", "tenant_id", row.TenantID,
			"virtual_key_id", row.ID, "error", err)
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	var settings domain.ModelGatewaySettings
	if s.audit != nil {
		var parseErr error
		settings, parseErr = domain.ParseModelGatewaySettings(row.ModelGatewaySettings)
		if parseErr != nil {
			s.logger.WarnContext(ctx, "decode model gateway settings for virtual key auth; using defaults",
				"tenant_id", row.TenantID, "virtual_key_id", row.ID, "error", parseErr)
		}
	}
	verifyNow := s.clock.Now()
	state := domain.VirtualKeyAuthState{
		SecretMatches: auth.VirtualKeyMatches(token, row.SecretHash), Revoked: row.RevokedAt.Valid, ExpiresAt: row.ExpiresAt.Time,
		PolicyEnabled: policy.AllowModelVirtualKeys, TenantStatus: row.TenantStatus, ProjectStatus: row.ProjectStatus,
		UserStatus: row.UserStatus, MembershipStatus: row.MembershipStatus, InProject: row.InProject,
		InstanceID: row.InstanceID, InstanceFound: row.InstanceFound, InstanceState: row.InstanceState,
		InstanceOwnerID: row.InstanceOwnerID, InstanceProjectID: row.InstanceProjectID, UserID: row.UserID, ProjectID: row.ProjectID,
	}
	if reason := state.DenyReason(verifyNow); reason != "" {
		s.recordDeny(ctx, row.TenantID, row.ID, reason)
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	caller := gateway.ModelCaller{
		Upstream: gateway.Upstream{
			TenantID: row.TenantID, ProjectID: row.ProjectID, UserID: row.UserID, TargetScope: domain.LLMTargetTenant,
		},
		InstanceID: row.InstanceID, VirtualKeyID: row.ID,
		RouteGroupIDs:     slices.Clone(row.RouteGroupIds),
		ModelPatterns:     slices.Clone(row.ModelPatterns),
		BudgetUSDDaily:    numericOptFloat64(row.BudgetUsdDaily),
		BudgetUSDMonthly:  numericOptFloat64(row.BudgetUsdMonthly),
		BudgetTokensDaily: int8OptPtr(row.BudgetTokensDaily),
		MaxConcurrency:    int4OptPtr(row.MaxConcurrency),
	}
	if useCache && s.cacheActive() {
		cacheExp := startedAt.Add(s.effectiveCacheTTL())
		if row.ExpiresAt.Time.Before(cacheExp) {
			cacheExp = row.ExpiresAt.Time
		}
		s.putCachedAuth(virtualKeyAuthCacheEntry{
			keyID:                   row.ID,
			tenantID:                row.TenantID,
			secretHash:              row.SecretHash,
			expiresAt:               row.ExpiresAt.Time,
			cacheExpiresAt:          cacheExp,
			auditVirtualKeyRequests: settings.AuditVirtualKeyRequests,
			caller:                  caller,
		}, verifyNow, startSeq)
	}
	if s.audit != nil && settings.AuditVirtualKeyRequests {
		if err := s.auditRequest(ctx, caller); err != nil {
			return gateway.ModelCaller{}, err
		}
	}
	return caller, nil
}

func (s *ModelVirtualKeyAuthService) auditRequest(ctx context.Context, caller gateway.ModelCaller) error {
	actor := audit.ActorUser
	if ids.IsServiceAccount(caller.UserID) {
		actor = audit.ActorServiceAccount
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.audit.Record(ctx, s.store.Queries(), audit.Entry{
		TenantID: caller.TenantID, ActorType: actor, ActorID: caller.UserID, Action: "modelVirtualKeyRequest",
		ResourceType: "model_virtual_key", ResourceID: caller.VirtualKeyID,
		Params: map[string]any{"project_id": caller.ProjectID, "instance_id": caller.InstanceID},
	})
	if err != nil {
		return fmt.Errorf("audit model virtual key request: %w", err)
	}
	return nil
}

func (s *ModelVirtualKeyAuthService) knownAbsent(keyID string) bool {
	now := s.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.unknown[keyID]
	if ok && now.After(until) {
		delete(s.unknown, keyID)
		return false
	}
	return ok
}

func (s *ModelVirtualKeyAuthService) rememberAbsent(keyID string, startSeq uint64) {
	if !s.cacheActive() || s.invalidationSeq.Load() != startSeq {
		return
	}
	ownedKeyID := strings.Clone(keyID)
	now := s.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() || !s.cacheActive() || s.invalidationSeq.Load() != startSeq {
		return
	}
	if len(s.unknown) >= maxUnknownKeys {
		for k, until := range s.unknown {
			if now.After(until) {
				delete(s.unknown, k)
			}
		}
		if len(s.unknown) >= maxUnknownKeys {
			s.unknown = map[string]time.Time{}
		}
	}
	s.unknown[ownedKeyID] = now.Add(unknownKeyTTL)
}

func (s *ModelVirtualKeyAuthService) recordDeny(ctx context.Context, tenantID, keyID, reason string) {
	now := s.clock.Now()
	k := keyID + "|" + reason
	s.mu.Lock()
	if len(s.denied) >= maxDeniedEntries {
		for dk, last := range s.denied {
			if now.Sub(last) >= denyEventEvery {
				delete(s.denied, dk)
			}
		}
		if len(s.denied) >= maxDeniedEntries {
			s.denied = map[string]time.Time{}
		}
	}
	if last, ok := s.denied[k]; ok && now.Sub(last) < denyEventEvery {
		s.mu.Unlock()
		return
	}
	s.denied[k] = now
	s.mu.Unlock()
	s.logger.InfoContext(ctx, "model virtual key denied", "tenant_id", tenantID, "virtual_key_id", keyID, "reason", reason)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.InsertModelVirtualKeyEvent(ctx, sqlc.InsertModelVirtualKeyEventParams{
			ID: ids.New(ids.ModelVirtualKeyEvent), TenantID: tenantID, VirtualKeyID: keyID, Action: "deny", Reason: reason,
			CreatedAt: ts(now),
		})
	})
	if err != nil {
		s.logger.WarnContext(ctx, "record model virtual key denial", "tenant_id", tenantID, "virtual_key_id", keyID, "error", err)
	}
}

func (s *ModelVirtualKeyAuthService) TouchVirtualKey(ctx context.Context, tenantID, keyID string, at time.Time) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.TouchModelVirtualKey(ctx, sqlc.TouchModelVirtualKeyParams{
			TenantID: tenantID, ID: keyID, At: pgtype.Timestamptz{Time: at, Valid: true},
			IntervalSeconds: int32(s.touchEvery / time.Second), //nolint:gosec // one minute
		})
	})
}
