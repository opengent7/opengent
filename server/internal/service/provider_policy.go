package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type capabilitySyncBatcher interface {
	EnqueueCapabilitySyncManyTx(ctx context.Context, tx pgx.Tx, items []lifecycle.CapabilitySyncArgs) error
}

func enqueueTenantCapabilitySyncBatch(ctx context.Context, syncer CapabilitySyncer, tx pgx.Tx, tenantIDs []string) error {
	if syncer == nil || len(tenantIDs) == 0 {
		return nil
	}
	if batcher, ok := syncer.(capabilitySyncBatcher); ok {
		items := make([]lifecycle.CapabilitySyncArgs, len(tenantIDs))
		for i, tid := range tenantIDs {
			items[i] = lifecycle.CapabilitySyncArgs{TenantID: tid}
		}
		return batcher.EnqueueCapabilitySyncManyTx(ctx, tx, items)
	}
	for _, tid := range tenantIDs {
		if err := syncer.EnqueueCapabilitySync(ctx, tx, tid, ""); err != nil {
			return err
		}
	}
	return nil
}

type ProviderPolicyService struct {
	store          Store
	audit          *audit.Recorder
	instanceSync   CapabilitySyncer
	egressQueue    *lifecycle.Queue
	notifier       *notify.Notifier
	clock          clock.Clock
	logger         *slog.Logger
	gatewayEnabled bool
	publicURL      string
}

func NewProviderPolicyService(s Store, rec *audit.Recorder, gatewayEnabled bool, publicURL string) *ProviderPolicyService {
	return &ProviderPolicyService{
		store:          s,
		audit:          rec,
		clock:          clock.Real{},
		gatewayEnabled: gatewayEnabled,
		publicURL:      publicURL,
	}
}

func (s *ProviderPolicyService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }
func (s *ProviderPolicyService) SetEgressQueue(q *lifecycle.Queue)         { s.egressQueue = q }
func (s *ProviderPolicyService) SetNotifier(n *notify.Notifier)            { s.notifier = n }
func (s *ProviderPolicyService) SetLogger(l *slog.Logger)                  { s.logger = l }
func (s *ProviderPolicyService) SetClock(c clock.Clock)                    { s.clock = c }

func (s *ProviderPolicyService) now() time.Time {
	if s.clock != nil {
		return s.clock.Now().UTC()
	}
	return time.Now().UTC()
}

type TenantProviderView struct {
	Driver                     string
	ACPKey                     string
	AgentKey                   string
	DisplayName                string
	Category                   string
	PreinstalledByDefault      bool
	DefaultEnabled             bool
	Enabled                    bool
	Configured                 bool
	SupportedProtocols         []string
	DefaultProtocol            string
	RouteProtocolOverride      string
	EffectiveProtocol          string
	DefaultModel               string
	AvailableProtocols         []string
	ProviderAvailable          bool
	SupportsPersonalLogin      bool
	PersonalLoginAllowed       bool
	PersonalLoginEgressDomains []string
	LockFields                 []string
	UpdatedAt                  *time.Time
}

type TenantProviderListView struct {
	Items                               []TenantProviderView
	PlatformPersonalLoginEnabled        bool
	PlatformAllowedPersonalLoginDrivers []string
}

type UpdatePlatformProviderPolicyInput struct {
	AllowPersonalProviderLogin  *bool
	AllowedPersonalLoginDrivers *[]string
}

type UpdateTenantProviderInput struct {
	ACPKey                string
	Enabled               *bool
	RouteProtocolOverride *string
	DefaultModel          *string
}

type MyProviderConfigsView struct {
	ProjectID                    string
	GatewayAvailable             bool
	Endpoints                    *ModelGatewayEndpoints
	AllProvidersDisabled         bool
	DisabledDrivers              []string
	PersonalLoginAllowedDrivers  []string
	PlatformPersonalLoginDrivers []string
	AllowMemberProviderRequests  bool
	Items                        []domain.ProviderRewriteSpec
}

func (s *ProviderPolicyService) GetPlatformProviderPolicy(ctx context.Context) (domain.PlatformProviderPolicy, error) {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return domain.PlatformProviderPolicy{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog); err != nil {
		return domain.PlatformProviderPolicy{}, err
	}
	var out domain.PlatformProviderPolicy
	err := s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		var err error
		out, err = loadPlatformProviderPolicy(ctx, q)
		return err
	})
	if err != nil {
		return domain.PlatformProviderPolicy{}, fmt.Errorf("get platform provider policy: %w", err)
	}
	return out, nil
}

func (s *ProviderPolicyService) UpdatePlatformProviderPolicy(ctx context.Context, in UpdatePlatformProviderPolicyInput) (domain.PlatformProviderPolicy, error) {
	if err := requireHumanSession(ctx); err != nil {
		return domain.PlatformProviderPolicy{}, err
	}
	id, ok := auth.FromContext(ctx)
	if !ok {
		return domain.PlatformProviderPolicy{}, errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog); err != nil {
		return domain.PlatformProviderPolicy{}, err
	}
	var out domain.PlatformProviderPolicy
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		raw, err := q.LockPlatformProviderPolicy(ctx)
		if err != nil {
			return err
		}
		cur, err := domain.ParsePlatformProviderPolicy(raw)
		if err != nil {
			return err
		}
		next := cur
		if in.AllowPersonalProviderLogin != nil {
			next.AllowPersonalProviderLogin = *in.AllowPersonalProviderLogin
		}
		if in.AllowedPersonalLoginDrivers != nil {
			next.AllowedPersonalLoginDrivers = slices.Clone(*in.AllowedPersonalLoginDrivers)
		}
		norm, err := next.NormalizeAndValidate()
		if err != nil {
			return invalidArgument("allowed_personal_login_drivers", err)
		}
		saved, err := q.UpdatePlatformProviderPolicy(ctx, norm.JSON())
		if err != nil {
			return err
		}
		out, err = domain.ParsePlatformProviderPolicy(saved)
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updatePlatformProviderPolicy", ResourceType: "platform_settings", ResourceID: "default",
			Params: map[string]any{
				"allow_personal_provider_login":  out.AllowPersonalProviderLogin,
				"allowed_personal_login_drivers": out.AllowedPersonalLoginDrivers,
			},
		}); err != nil {
			return err
		}
		tightened := (cur.AllowPersonalProviderLogin && !out.AllowPersonalProviderLogin) ||
			(cur.AllowPersonalProviderLogin && domain.PersonalLoginDriversShrank(cur.AllowedPersonalLoginDrivers, out.AllowedPersonalLoginDrivers))
		if tightened && s.instanceSync != nil {
			tenantIDs, err := q.ListActiveTenantIDs(ctx)
			if err != nil {
				return err
			}
			if err := enqueueTenantCapabilitySyncBatch(ctx, s.instanceSync, tx, tenantIDs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return domain.PlatformProviderPolicy{}, fmt.Errorf("update platform provider policy: %w", err)
	}
	return out, nil
}

func loadPlatformProviderPolicy(ctx context.Context, q *sqlc.Queries) (domain.PlatformProviderPolicy, error) {
	raw, err := q.GetPlatformProviderPolicy(ctx)
	if err != nil {
		return domain.PlatformProviderPolicy{}, err
	}
	return domain.ParsePlatformProviderPolicy(raw)
}

func loadTenantEffectivePersonalLogin(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.PlatformProviderPolicy, domain.SecurityPolicy, []string, error) {
	plat, err := loadPlatformProviderPolicy(ctx, q)
	if err != nil {
		return domain.PlatformProviderPolicy{}, domain.SecurityPolicy{}, nil, err
	}
	rawSec, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return domain.PlatformProviderPolicy{}, domain.SecurityPolicy{}, nil, err
	}
	sec, err := domain.ParseSecurityPolicy(rawSec)
	if err != nil {
		return domain.PlatformProviderPolicy{}, domain.SecurityPolicy{}, nil, err
	}
	return plat, sec, domain.EffectivePersonalLoginDrivers(plat, sec.ProviderPolicySwitches), nil
}

func loadTenantEffectivePersonalLoginWithPolicy(ctx context.Context, q *sqlc.Queries, sec domain.SecurityPolicy) (domain.PlatformProviderPolicy, []string, error) {
	plat, err := loadPlatformProviderPolicy(ctx, q)
	if err != nil {
		return domain.PlatformProviderPolicy{}, nil, err
	}
	return plat, domain.EffectivePersonalLoginDrivers(plat, sec.ProviderPolicySwitches), nil
}

func (s *ProviderPolicyService) ListDefinitions(_ context.Context) []domain.ProviderDefinition {
	return domain.ProviderCatalog()
}

func (s *ProviderPolicyService) ListTenantProviders(ctx context.Context) ([]TenantProviderView, error) {
	res, err := s.ListTenantProvidersView(ctx)
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (s *ProviderPolicyService) ListTenantProvidersView(ctx context.Context) (TenantProviderListView, error) {
	sc, _, err := tenantAuth(ctx, authz.AgentManage)
	if err != nil {
		return TenantProviderListView{}, err
	}
	var out TenantProviderListView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		views, plat, err := buildTenantProviderViews(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		out = TenantProviderListView{
			Items:                               views,
			PlatformPersonalLoginEnabled:        plat.AllowPersonalProviderLogin,
			PlatformAllowedPersonalLoginDrivers: slices.Clone(plat.AllowedPersonalLoginDrivers),
		}
		if out.PlatformAllowedPersonalLoginDrivers == nil {
			out.PlatformAllowedPersonalLoginDrivers = []string{}
		}
		return nil
	})
	if err != nil {
		return TenantProviderListView{}, fmt.Errorf("list tenant providers: %w", err)
	}
	return out, nil
}

func (s *ProviderPolicyService) UpdateTenantProvider(ctx context.Context, driver string, in UpdateTenantProviderInput) (TenantProviderView, error) {
	if _, _, err := tenantAuth(ctx, authz.AgentManage); err != nil {
		return TenantProviderView{}, err
	}
	driver = strings.TrimSpace(driver)
	acpKey := strings.TrimSpace(in.ACPKey)
	def, err := domain.ValidateTenantProviderKey(driver, acpKey)
	if err != nil {
		field := "driver"
		if errors.Is(err, domain.ErrProviderACPKeyRequired) || errors.Is(err, domain.ErrProviderACPKeyNotAllowed) || errors.Is(err, domain.ErrInvalidProviderACPKey) {
			field = "acp_key"
		}
		return TenantProviderView{}, invalidArgument(field, err)
	}
	var out TenantProviderView
	err = withGatewayChange(ctx, s.store, s.instanceSync, authz.AgentManage, func(q *sqlc.Queries, tenantID, userID string) error {
		if err := q.LockTenantSettings(ctx, tenantID); err != nil {
			return err
		}
		var acpAgent *sqlc.AgentDefinition
		if def.Driver == domain.ProviderDriverACPRegistry {
			a, err := q.GetAgentDefinition(ctx, acpKey)
			if err != nil {
				return notFoundOr(err, "provider")
			}
			if a.Kind != domain.AgentKindACP || a.Key != acpKey {
				return invalidArgument("acp_key", fmt.Errorf("agent %q is not an ACP registry entry", acpKey))
			}
			acpAgent = &a
		}

		cur, err := q.GetTenantProvider(ctx, sqlc.GetTenantProviderParams{
			TenantID: tenantID, Driver: def.Driver, AcpKey: acpKey,
		})
		configured := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		enabled := def.DefaultEnabled
		protocolOverride := ""
		defaultModel := ""
		overrides := []byte("{}")
		if configured {
			enabled = cur.Enabled
			protocolOverride = cur.RouteProtocolOverride
			defaultModel = cur.DefaultModel
			if len(cur.ConfigOverrides) > 0 {
				overrides = cur.ConfigOverrides
			}
		} else if acpAgent != nil {
			ta, taErr := q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: acpAgent.ID})
			if taErr == nil {
				enabled = ta.Enabled
			} else if !errors.Is(taErr, pgx.ErrNoRows) {
				return taErr
			}
		}

		wasEnabled := enabled
		params := map[string]any{"driver": def.Driver}
		if acpKey != "" {
			params["acp_key"] = acpKey
		}
		if in.Enabled != nil {
			enabled = *in.Enabled
			params["enabled"] = enabled
		}
		if in.RouteProtocolOverride != nil {
			protocolOverride = strings.TrimSpace(*in.RouteProtocolOverride)
			params["route_protocol_override"] = protocolOverride
		}
		if in.DefaultModel != nil {
			defaultModel = strings.TrimSpace(*in.DefaultModel)
			params["default_model"] = defaultModel
		}

		_, _, effPersonal, err := loadTenantEffectivePersonalLogin(ctx, q, tenantID)
		if err != nil {
			return err
		}
		personalAllowed := slices.Contains(effPersonal, def.Driver)
		if err := domain.ValidateTenantProviderChange(def, acpKey, wasEnabled, enabled, protocolOverride, defaultModel, personalAllowed); err != nil {
			field := "driver"
			switch {
			case errors.Is(err, domain.ErrUnsupportedProviderProtocol):
				field = "route_protocol_override"
			case errors.Is(err, domain.ErrInvalidProviderDefaultModel):
				field = "default_model"
			case errors.Is(err, domain.ErrProviderGatewayNotSupported):
				field = "enabled"
			}
			return invalidArgument(field, err)
		}
		if acpAgent != nil && protocolOverride != "" {
			spec, specErr := ACPSpecOf(*acpAgent)
			if specErr != nil {
				return specErr
			}
			if spec != nil && !slices.Contains(spec.SupportedProtocols(), protocolOverride) {
				return invalidArgument("route_protocol_override", fmt.Errorf("%w: %q", domain.ErrUnsupportedProviderProtocol, protocolOverride))
			}
		}

		if _, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{
			TenantID:              tenantID,
			Driver:                def.Driver,
			AcpKey:                acpKey,
			Enabled:               enabled,
			RouteProtocolOverride: protocolOverride,
			DefaultModel:          defaultModel,
			ConfigOverrides:       overrides,
			UpdatedBy:             text(userID),
		}); err != nil {
			return err
		}

		if acpAgent != nil && in.Enabled != nil {
			if err := mirrorACPEnablementToTenantAgent(ctx, q, tenantID, acpAgent.ID, enabled, userID); err != nil {
				return err
			}
		}

		resID := def.Driver
		if acpKey != "" {
			resID = def.Driver + ":" + acpKey
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateTenantProvider", ResourceType: "tenant_provider", ResourceID: resID, Params: params,
		}); err != nil {
			return err
		}

		views, _, err := buildTenantProviderViews(ctx, q, tenantID)
		if err != nil {
			return err
		}
		for _, v := range views {
			if v.Driver == def.Driver && v.ACPKey == acpKey {
				out = v
				return nil
			}
		}
		return errs.NotFound("provider")
	})
	if err != nil {
		return TenantProviderView{}, fmt.Errorf("update tenant provider: %w", err)
	}
	return out, nil
}

func (s *ProviderPolicyService) GetMyProviderConfigs(ctx context.Context, projectID string) (MyProviderConfigsView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return MyProviderConfigsView{}, err
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return MyProviderConfigsView{}, invalidArgument("project_id", errors.New("project_id is required"))
	}
	out := MyProviderConfigsView{
		ProjectID:                    projectID,
		DisabledDrivers:              []string{},
		PersonalLoginAllowedDrivers:  []string{},
		PlatformPersonalLoginDrivers: []string{},
		AllowMemberProviderRequests:  true,
		Items:                        []domain.ProviderRewriteSpec{},
	}
	if s.gatewayEnabled && s.publicURL != "" {
		out.GatewayAvailable = true
		out.Endpoints = &ModelGatewayEndpoints{
			Anthropic: config.ModelGatewayEndpoint(s.publicURL, "/m/anthropic"),
			Chat:      config.ModelGatewayEndpoint(s.publicURL, "/m/chat/v1"),
			Responses: config.ModelGatewayEndpoint(s.publicURL, "/m/responses/v1"),
		}
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		role, err := projectRole(ctx, q, sc.TenantID, projectID, p.UserID)
		if err != nil {
			return err
		}
		if role == "" {
			return errs.NotFound("project")
		}
		routes, err := listProjectGatewayRoutes(ctx, q, sc.TenantID, projectID)
		if err != nil {
			return err
		}
		availableProtocols := make([]string, 0, len(instanceGatewayProtocols))
		for _, proto := range instanceGatewayProtocols {
			if len(routes.Models[proto]) > 0 {
				availableProtocols = append(availableProtocols, proto)
			}
		}
		state, err := loadTenantProviderState(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		platPolicy, secPolicy, effPersonal, err := loadTenantEffectivePersonalLogin(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		out.AllowMemberProviderRequests = secPolicy.AllowMemberProviderRequests
		if platPolicy.AllowPersonalProviderLogin {
			out.PlatformPersonalLoginDrivers = slices.Clone(platPolicy.AllowedPersonalLoginDrivers)
		}
		if out.PlatformPersonalLoginDrivers == nil {
			out.PlatformPersonalLoginDrivers = []string{}
		}
		anyEnabled := false
		anyACPEnabled := false
		for _, def := range domain.ProviderCatalog() {
			if def.Driver == domain.ProviderDriverACPRegistry {
				continue
			}
			row, hasRow := state.byKey[providerKey(def.Driver, "")]
			enabled := def.DefaultEnabled
			protoOverride := ""
			defaultModel := ""
			if hasRow {
				enabled = row.Enabled
				protoOverride = row.RouteProtocolOverride
				defaultModel = row.DefaultModel
			}
			if !enabled {
				out.DisabledDrivers = append(out.DisabledDrivers, def.Driver)
				continue
			}
			anyEnabled = true
			if slices.Contains(effPersonal, def.Driver) {
				out.PersonalLoginAllowedDrivers = append(out.PersonalLoginAllowedDrivers, def.Driver)
			}
			if len(def.SupportedProtocols) == 0 {
				continue
			}
			proto := domain.ResolveProviderProtocol(def, protoOverride, availableProtocols)
			models := adapterModelsToRewrite(routes.Models[proto])
			if len(models) == 0 {
				continue
			}
			if spec, ok := domain.BuildProviderRewriteSpec(domain.ProviderRewriteInput{
				Driver:       def.Driver,
				DisplayName:  def.DisplayName,
				Protocol:     proto,
				DefaultModel: defaultModel,
				Models:       models,
			}); ok {
				spec.PersonalLoginAllowed = slices.Contains(effPersonal, def.Driver)
				out.Items = append(out.Items, spec)
			}
		}
		for _, a := range state.acpAgents {
			if !a.enabled {
				continue
			}
			anyEnabled = true
			anyACPEnabled = true
			proto := a.spec.DefaultProtocol()
			if a.protocolOverride != "" {
				proto = a.protocolOverride
			}
			models := adapterModelsToRewrite(routes.Models[proto])
			if len(models) == 0 {
				continue
			}
			if spec, ok := domain.BuildProviderRewriteSpec(domain.ProviderRewriteInput{
				Driver:       domain.ProviderDriverACPRegistry,
				ACPKey:       a.agent.Key,
				DisplayName:  a.agent.DisplayName,
				Protocol:     proto,
				DefaultModel: a.defaultModel,
				Models:       models,
				CommandPath:  a.spec.Wrapper,
				CommandArgs:  a.spec.Args,
				AuthMethodID: a.spec.AuthMethodID,
			}); ok {
				out.Items = append(out.Items, spec)
			}
		}
		if !anyACPEnabled {
			out.DisabledDrivers = append(out.DisabledDrivers, domain.ProviderDriverACPRegistry)
		}
		out.AllProvidersDisabled = !anyEnabled
		return nil
	})
	if err != nil {
		return MyProviderConfigsView{}, fmt.Errorf("my provider configs: %w", err)
	}
	return out, nil
}

func adapterModelsToRewrite(models []adapter.Model) []domain.ProviderRewriteModel {
	if len(models) == 0 {
		return nil
	}
	out := make([]domain.ProviderRewriteModel, len(models))
	for i, m := range models {
		out[i] = domain.ProviderRewriteModel{Slug: m.Slug, Name: m.Name}
	}
	return out
}

func providerKey(driver, acpKey string) string {
	return driver + "\x00" + acpKey
}

type tenantACPState struct {
	agent            sqlc.AgentDefinition
	spec             domain.ACPSpec
	enabled          bool
	configured       bool
	protocolOverride string
	defaultModel     string
	updatedAt        *time.Time
}

type tenantProviderState struct {
	hasRows   bool
	byKey     map[string]sqlc.TenantProvider
	acpAgents []tenantACPState
}

type preloadedAgentCatalogRows struct {
	agents       []sqlc.AgentDefinition
	tenantAgents []sqlc.TenantAgent
}

func loadTenantProviderState(ctx context.Context, q *sqlc.Queries, tenantID string) (tenantProviderState, error) {
	state, _, err := loadTenantProviderStateWithRows(ctx, q, tenantID)
	return state, err
}

func loadTenantProviderStateWithRows(ctx context.Context, q *sqlc.Queries, tenantID string) (tenantProviderState, preloadedAgentCatalogRows, error) {
	rows, err := q.ListTenantProviders(ctx, tenantID)
	if err != nil {
		return tenantProviderState{}, preloadedAgentCatalogRows{}, err
	}
	byKey := make(map[string]sqlc.TenantProvider, len(rows))
	for _, r := range rows {
		byKey[providerKey(r.Driver, r.AcpKey)] = r
	}
	agents, err := q.ListAgentDefinitions(ctx)
	if err != nil {
		return tenantProviderState{}, preloadedAgentCatalogRows{}, err
	}
	taRows, err := q.ListTenantAgents(ctx, tenantID)
	if err != nil {
		return tenantProviderState{}, preloadedAgentCatalogRows{}, err
	}
	taByAgent := make(map[string]sqlc.TenantAgent, len(taRows))
	for _, ta := range taRows {
		taByAgent[ta.AgentID] = ta
	}
	var acpList []tenantACPState
	for _, a := range agents {
		if a.Kind != domain.AgentKindACP {
			continue
		}
		spec, err := ACPSpecOf(a)
		if err != nil {
			return tenantProviderState{}, preloadedAgentCatalogRows{}, err
		}
		if spec == nil {
			continue
		}
		st := tenantACPState{agent: a, spec: *spec}
		tp, hasTP := byKey[providerKey(domain.ProviderDriverACPRegistry, a.Key)]
		ta, hasTA := taByAgent[a.ID]
		st.enabled, st.configured, st.updatedAt = resolveTenantACPEnablement(tp, hasTP, ta, hasTA)
		if hasTP {
			st.protocolOverride = tp.RouteProtocolOverride
			st.defaultModel = tp.DefaultModel
		}
		acpList = append(acpList, st)
	}
	return tenantProviderState{
		hasRows:   len(rows) > 0,
		byKey:     byKey,
		acpAgents: acpList,
	}, preloadedAgentCatalogRows{
		agents:       agents,
		tenantAgents: taRows,
	}, nil
}

func buildTenantProviderViews(ctx context.Context, q *sqlc.Queries, tenantID string) ([]TenantProviderView, domain.PlatformProviderPolicy, error) {
	state, err := loadTenantProviderState(ctx, q, tenantID)
	if err != nil {
		return nil, domain.PlatformProviderPolicy{}, err
	}
	availableProtocols, err := tenantAvailableGatewayProtocols(ctx, q, tenantID)
	if err != nil {
		return nil, domain.PlatformProviderPolicy{}, err
	}
	platPolicy, _, effPersonal, err := loadTenantEffectivePersonalLogin(ctx, q, tenantID)
	if err != nil {
		return nil, domain.PlatformProviderPolicy{}, err
	}
	out := make([]TenantProviderView, 0, len(domain.ProviderCatalog())+len(state.acpAgents))
	for _, def := range domain.ProviderCatalog() {
		if def.Driver == domain.ProviderDriverACPRegistry {
			for _, a := range state.acpAgents {
				proto := a.spec.DefaultProtocol()
				supported := a.spec.SupportedProtocols()
				eff := proto
				if a.protocolOverride != "" {
					eff = a.protocolOverride
				}
				avail := filterProtocols(availableProtocols, supported)
				out = append(out, TenantProviderView{
					Driver:                def.Driver,
					ACPKey:                a.agent.Key,
					AgentKey:              a.agent.Key,
					DisplayName:           a.agent.DisplayName,
					Category:              def.Category,
					PreinstalledByDefault: def.PreinstalledByDefault,
					DefaultEnabled:        def.DefaultEnabled,
					Enabled:               a.enabled,
					Configured:            a.configured,
					SupportedProtocols:    supported,
					DefaultProtocol:       proto,
					RouteProtocolOverride: a.protocolOverride,
					EffectiveProtocol:     eff,
					DefaultModel:          a.defaultModel,
					AvailableProtocols:    avail,
					ProviderAvailable:     slices.Contains(avail, eff),
					SupportsPersonalLogin: def.SupportsPersonalLogin,
					PersonalLoginAllowed:  false,
					LockFields:            slices.Clone(def.LockFields),
					UpdatedAt:             a.updatedAt,
				})
			}
			continue
		}
		row, configured := state.byKey[providerKey(def.Driver, "")]
		enabled := def.DefaultEnabled
		protoOverride := ""
		defaultModel := ""
		var updatedAt *time.Time
		if configured {
			enabled = row.Enabled
			protoOverride = row.RouteProtocolOverride
			defaultModel = row.DefaultModel
			updatedAt = utcTimePtr(row.UpdatedAt)
		}
		avail := filterProtocols(availableProtocols, def.SupportedProtocols)
		eff := domain.ResolveProviderProtocol(def, protoOverride, avail)
		providerAvail := eff != "" && slices.Contains(avail, eff)
		personalAllowed := slices.Contains(effPersonal, def.Driver)
		out = append(out, TenantProviderView{
			Driver:                     def.Driver,
			AgentKey:                   def.AgentKey,
			DisplayName:                def.DisplayName,
			Category:                   def.Category,
			PreinstalledByDefault:      def.PreinstalledByDefault,
			DefaultEnabled:             def.DefaultEnabled,
			Enabled:                    enabled,
			Configured:                 configured,
			SupportedProtocols:         slices.Clone(def.SupportedProtocols),
			DefaultProtocol:            def.DefaultProtocol,
			RouteProtocolOverride:      protoOverride,
			EffectiveProtocol:          eff,
			DefaultModel:               defaultModel,
			AvailableProtocols:         avail,
			ProviderAvailable:          providerAvail,
			SupportsPersonalLogin:      def.SupportsPersonalLogin,
			PersonalLoginAllowed:       personalAllowed,
			PersonalLoginEgressDomains: domain.ProviderPersonalLoginEgressDomains(def.Driver),
			LockFields:                 slices.Clone(def.LockFields),
			UpdatedAt:                  updatedAt,
		})
	}
	return out, platPolicy, nil
}

func filterProtocols(available, supported []string) []string {
	out := []string{}
	for _, p := range supported {
		if slices.Contains(available, p) {
			out = append(out, p)
		}
	}
	return out
}

type instanceProviderPolicy struct {
	enforced             bool
	driverPolicies       []adapter.DriverPolicy
	personalLoginDrivers []string
	poolDisabledDrivers  []string
	neededProtocols      map[string]bool
	warnTargets          []driverWarnTarget
}

type driverWarnTarget struct {
	agentKey string
	protocol string
}

func resolveInstanceProviderPolicy(ctx context.Context, q *sqlc.Queries, tenantID string, availableProtocols []string, onPool bool) (instanceProviderPolicy, error) {
	state, err := loadTenantProviderState(ctx, q, tenantID)
	if err != nil {
		return instanceProviderPolicy{}, err
	}
	_, _, effPersonal, err := loadTenantEffectivePersonalLogin(ctx, q, tenantID)
	if err != nil {
		return instanceProviderPolicy{}, err
	}
	return buildInstanceProviderPolicy(state, effPersonal, availableProtocols, onPool), nil
}

func resolveInstanceProviderPolicyWithPolicy(ctx context.Context, q *sqlc.Queries, tenantID string, sec domain.SecurityPolicy, availableProtocols []string, onPool bool) (instanceProviderPolicy, preloadedAgentCatalogRows, error) {
	state, agentRows, err := loadTenantProviderStateWithRows(ctx, q, tenantID)
	if err != nil {
		return instanceProviderPolicy{}, preloadedAgentCatalogRows{}, err
	}
	_, effPersonal, err := loadTenantEffectivePersonalLoginWithPolicy(ctx, q, sec)
	if err != nil {
		return instanceProviderPolicy{}, preloadedAgentCatalogRows{}, err
	}
	return buildInstanceProviderPolicy(state, effPersonal, availableProtocols, onPool), agentRows, nil
}

func buildInstanceProviderPolicy(state tenantProviderState, effPersonal, availableProtocols []string, onPool bool) instanceProviderPolicy {
	pol := instanceProviderPolicy{
		enforced:        state.hasRows,
		neededProtocols: map[string]bool{},
	}
	for _, def := range domain.ProviderCatalog() {
		if def.Driver == domain.ProviderDriverACPRegistry {
			continue
		}
		row, configured := state.byKey[providerKey(def.Driver, "")]
		enabled := def.DefaultEnabled
		protoOverride := ""
		defaultModel := ""
		if configured {
			enabled = row.Enabled
			protoOverride = row.RouteProtocolOverride
			defaultModel = row.DefaultModel
		}
		if !enabled {
			continue
		}
		if onPool && !def.GVisorSupported {
			pol.enforced = true
			pol.poolDisabledDrivers = append(pol.poolDisabledDrivers, def.Driver)
			continue
		}
		if slices.Contains(effPersonal, def.Driver) {
			pol.personalLoginDrivers = append(pol.personalLoginDrivers, def.Driver)
		}
		if def.Category != domain.ProviderCategoryGateway {
			continue
		}
		proto := domain.ResolveProviderProtocol(def, protoOverride, availableProtocols)
		pol.driverPolicies = append(pol.driverPolicies, adapter.DriverPolicy{
			Driver:       def.Driver,
			Protocol:     proto,
			DefaultModel: defaultModel,
		})
		if proto != "" {
			pol.neededProtocols[proto] = true
			agentKey := def.AgentKey
			if agentKey == "" {
				agentKey = def.Driver
			}
			pol.warnTargets = append(pol.warnTargets, driverWarnTarget{agentKey: agentKey, protocol: proto})
		}
	}
	for _, a := range state.acpAgents {
		if !a.enabled {
			continue
		}
		proto := a.spec.DefaultProtocol()
		if a.protocolOverride != "" {
			proto = a.protocolOverride
		}
		if proto != "" {
			pol.neededProtocols[proto] = true
		}
	}
	return pol
}

func resolveTenantACPEnablement(tp sqlc.TenantProvider, hasTP bool, ta sqlc.TenantAgent, hasTA bool) (enabled, configured bool, updatedAt *time.Time) {
	if hasTP {
		return tp.Enabled, true, utcTimePtr(tp.UpdatedAt)
	}
	if hasTA {
		return ta.Enabled, true, utcTimePtr(ta.UpdatedAt)
	}
	return false, false, nil
}

func mirrorACPEnablementToTenantAgent(ctx context.Context, q *sqlc.Queries, tenantID, agentID string, enabled bool, userID string) error {
	curTA, taErr := q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: agentID})
	channel := "stable"
	pinned := curTA.PinnedVersionID
	versionRange := ""
	upgradePolicy := domain.TenantAgentUpgradeKeep
	if taErr == nil {
		if curTA.Channel != "" {
			channel = curTA.Channel
		}
		versionRange = curTA.VersionRange
		upgradePolicy = domain.NormalizeTenantAgentUpgradePolicy(curTA.UpgradePolicy)
	} else if !errors.Is(taErr, pgx.ErrNoRows) {
		return taErr
	}
	_, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
		TenantID:        tenantID,
		AgentID:         agentID,
		Enabled:         enabled,
		PinnedVersionID: pinned,
		UpdatedBy:       text(userID),
		Channel:         channel,
		VersionRange:    versionRange,
		UpgradePolicy:   upgradePolicy,
	})
	return err
}

func poolGVisorIncompatibleWarning(drivers []string) map[string]any {
	return map[string]any{
		"code":    "pool_gvisor_incompatible_agents",
		"kind":    "pool_gvisor_incompatible_agents",
		"drivers": slices.Clone(drivers),
		"message": fmt.Sprintf("platform pool enforces gVisor; incompatible agents (%s) are disabled on this instance — use a tenant-owned target if you need them", strings.Join(drivers, ", ")),
	}
}

func syncTenantProviderPreservingOverrides(ctx context.Context, q *sqlc.Queries, tenantID, driver, acpKey string, enabled bool, userID string) error {
	cur, err := q.GetTenantProvider(ctx, sqlc.GetTenantProviderParams{
		TenantID: tenantID, Driver: driver, AcpKey: acpKey,
	})
	protoOverride := ""
	defaultModel := ""
	overrides := json.RawMessage("{}")
	if err == nil {
		protoOverride = cur.RouteProtocolOverride
		defaultModel = cur.DefaultModel
		if len(cur.ConfigOverrides) > 0 {
			overrides = cur.ConfigOverrides
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	_, err = q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{
		TenantID:              tenantID,
		Driver:                driver,
		AcpKey:                acpKey,
		Enabled:               enabled,
		RouteProtocolOverride: protoOverride,
		DefaultModel:          defaultModel,
		ConfigOverrides:       overrides,
		UpdatedBy:             text(userID),
	})
	return err
}

func syncTenantProviderForACP(ctx context.Context, q *sqlc.Queries, tenantID, acpKey string, enabled bool, userID string) error {
	return syncTenantProviderPreservingOverrides(ctx, q, tenantID, domain.ProviderDriverACPRegistry, acpKey, enabled, userID)
}
