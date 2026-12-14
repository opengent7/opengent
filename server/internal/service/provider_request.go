package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ProviderEnableRequestView struct {
	ID                   string
	ProjectID            string
	RequestedBy          string
	Driver               string
	ACPKey               string
	RequestedMode        string
	Reason               string
	Status               string
	DecidedBy            string
	DecidedAt            *time.Time
	DecisionReason       string
	AppliedEgressRuleIDs []string
	EgressPresetDomains  []string
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

type CreateProviderRequestInput struct {
	ProjectID     string
	Driver        string
	ACPKey        string
	RequestedMode string
	Reason        string
}

type ProviderRequestListInput struct {
	ProjectID    string
	Status       string
	PageSize     int
	PageToken    string
	IncludeTotal bool
}

type ProviderRequestPage struct {
	Items         []ProviderEnableRequestView
	NextPageToken string
	Total         *int64
}

type ApproveProviderRequestInput struct {
	ApplyEgressPreset *bool
	EgressToTenant    *bool
	DecisionReason    string
}

func newProviderEnableRequestView(r sqlc.ProviderEnableRequest) ProviderEnableRequestView {
	ruleIDs := slices.Clone(r.AppliedEgressRuleIds)
	if ruleIDs == nil {
		ruleIDs = []string{}
	}
	var presetDomains []string
	if r.RequestedMode == domain.ProviderRequestModePersonalLogin {
		presetDomains = domain.ProviderPersonalLoginEgressDomains(r.Driver)
	}
	v := ProviderEnableRequestView{
		ID:                   r.ID,
		ProjectID:            r.ProjectID,
		RequestedBy:          r.RequestedBy,
		Driver:               r.Driver,
		ACPKey:               r.AcpKey,
		RequestedMode:        r.RequestedMode,
		Reason:               r.Reason,
		Status:               r.Status,
		DecidedBy:            r.DecidedBy.String,
		DecisionReason:       r.DecisionReason,
		AppliedEgressRuleIDs: ruleIDs,
		EgressPresetDomains:  presetDomains,
		CreatedAt:            r.CreatedAt.Time.UTC(),
		UpdatedAt:            r.UpdatedAt.Time.UTC(),
	}
	if r.DecidedAt.Valid {
		t := r.DecidedAt.Time.UTC()
		v.DecidedAt = &t
	}
	return v
}

func providerDisplayLabel(driver, acpKey string) string {
	if driver == domain.ProviderDriverACPRegistry && acpKey != "" {
		return acpKey
	}
	if def, ok := domain.LookupProviderDefinition(driver); ok {
		return def.DisplayName
	}
	return driver
}

func (s *ProviderPolicyService) CreateProviderRequest(ctx context.Context, in CreateProviderRequestInput) (ProviderEnableRequestView, error) {
	projectID := strings.TrimSpace(in.ProjectID)
	if projectID == "" {
		return ProviderEnableRequestView{}, invalidArgument("project_id", errors.New("project_id is required"))
	}
	driver := strings.TrimSpace(in.Driver)
	acpKey := strings.TrimSpace(in.ACPKey)
	def, err := domain.ValidateTenantProviderKey(driver, acpKey)
	if err != nil {
		field := "driver"
		if errors.Is(err, domain.ErrProviderACPKeyRequired) || errors.Is(err, domain.ErrProviderACPKeyNotAllowed) || errors.Is(err, domain.ErrInvalidProviderACPKey) {
			field = "acp_key"
		}
		return ProviderEnableRequestView{}, invalidArgument(field, err)
	}
	mode, err := domain.ValidateProviderRequestMode(in.RequestedMode)
	if err != nil {
		return ProviderEnableRequestView{}, invalidArgument("requested_mode", err)
	}
	reason, err := domain.ValidateProviderRequestReason(in.Reason)
	if err != nil {
		return ProviderEnableRequestView{}, invalidArgument("reason", err)
	}
	if mode == domain.ProviderRequestModeGateway && len(def.SupportedProtocols) == 0 {
		return ProviderEnableRequestView{}, invalidArgument("requested_mode", domain.ErrProviderGatewayNotSupported)
	}
	if mode == domain.ProviderRequestModePersonalLogin && !def.SupportsPersonalLogin {
		return ProviderEnableRequestView{}, invalidArgument("requested_mode", domain.ErrInvalidPersonalLoginDriver)
	}

	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return ProviderEnableRequestView{}, err
	}
	var (
		out   sqlc.ProviderEnableRequest
		mails []pendingMail
	)
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if authz.CanTenant(p, authz.AgentManage) == nil {
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
		} else {
			role, err := projectRole(ctx, q, sc.TenantID, projectID, p.UserID)
			if err != nil {
				return err
			}
			if role == "" {
				return errs.NotFound("project")
			}
		}

		plat, sec, effPersonal, err := loadTenantEffectivePersonalLogin(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		if !sec.AllowMemberProviderRequests {
			return errs.New(errs.CodePermissionDenied, domain.ErrMemberProviderRequestsOff.Error())
		}
		if def.Driver == domain.ProviderDriverACPRegistry {
			a, err := q.GetAgentDefinition(ctx, acpKey)
			if err != nil {
				return notFoundOr(err, "provider")
			}
			if a.Kind != domain.AgentKindACP || a.Key != acpKey {
				return invalidArgument("acp_key", fmt.Errorf("agent %q is not an ACP registry entry", acpKey))
			}
		}
		if mode == domain.ProviderRequestModePersonalLogin {
			if !plat.AllowPersonalProviderLogin {
				return errs.New(errs.CodeInvalidState, domain.ErrPersonalLoginPlatformDisabled.Error())
			}
			if !slices.Contains(plat.AllowedPersonalLoginDrivers, def.Driver) {
				return errs.New(errs.CodeInvalidState, fmt.Errorf("%w: %q", domain.ErrPersonalLoginDriverNotAllowed, def.Driver).Error())
			}
		}

		state, err := loadTenantProviderState(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		enabled := false
		if def.Driver == domain.ProviderDriverACPRegistry {
			for _, a := range state.acpAgents {
				if a.agent.Key == acpKey {
					enabled = a.enabled
					break
				}
			}
		} else if row, ok := state.byKey[providerKey(def.Driver, "")]; ok {
			enabled = row.Enabled
		} else {
			enabled = def.DefaultEnabled
		}
		if mode == domain.ProviderRequestModeGateway && enabled {
			return errs.New(errs.CodeConflict, "provider is already enabled for this tenant")
		}
		if mode == domain.ProviderRequestModePersonalLogin && enabled && slices.Contains(effPersonal, def.Driver) {
			return errs.New(errs.CodeConflict, "personal login is already enabled for this provider")
		}

		created, err := q.CreateProviderEnableRequest(ctx, sqlc.CreateProviderEnableRequestParams{
			ID:            ids.New(ids.ProviderRequest),
			TenantID:      sc.TenantID,
			ProjectID:     projectID,
			RequestedBy:   p.UserID,
			Driver:        def.Driver,
			AcpKey:        acpKey,
			RequestedMode: mode,
			Reason:        reason,
		})
		if err != nil {
			if isUniqueViolation(err) {
				return errs.New(errs.CodeConflict, "a pending request for this provider and mode already exists")
			}
			return err
		}
		out = created
		if mails, err = s.notifyAdminsProviderRequest(ctx, q, out); err != nil {
			return err
		}
		params := map[string]any{
			"project_id":     projectID,
			"driver":         def.Driver,
			"requested_mode": mode,
		}
		if acpKey != "" {
			params["acp_key"] = acpKey
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createProviderRequest", ResourceType: "provider_enable_request", ResourceID: out.ID, Params: params,
		})
	})
	if err != nil {
		return ProviderEnableRequestView{}, fmt.Errorf("create provider request: %w", err)
	}
	s.sendProviderRequestMails(ctx, mails)
	return newProviderEnableRequestView(out), nil
}

func (s *ProviderPolicyService) ListProviderRequests(ctx context.Context, in ProviderRequestListInput) (*ProviderRequestPage, error) {
	status, err := domain.ValidateProviderRequestStatus(in.Status)
	if err != nil {
		return nil, invalidArgument("status", err)
	}
	beforeAt, beforeID, size, err := pageArgs(in.PageToken, in.PageSize)
	if err != nil {
		return nil, err
	}
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	projectID := strings.TrimSpace(in.ProjectID)
	requestedByFilter := ""
	if authz.CanTenant(p, authz.AgentManage) != nil {
		requestedByFilter = p.UserID
	}
	var rows []sqlc.ProviderEnableRequest
	page := &ProviderRequestPage{Items: []ProviderEnableRequestView{}}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
		}
		rows, err = q.ListProviderEnableRequests(ctx, sqlc.ListProviderEnableRequestsParams{
			TenantID:        sc.TenantID,
			ProjectID:       optText(projectID),
			RequestedBy:     optText(requestedByFilter),
			Status:          optText(status),
			BeforeCreatedAt: beforeAt,
			BeforeID:        beforeID,
			PageLimit:       pageLimit(size),
		})
		if err != nil {
			return err
		}
		rows, page.NextPageToken = paginate(rows, size, func(r sqlc.ProviderEnableRequest) (time.Time, string) {
			return r.CreatedAt.Time, r.ID
		})
		if in.IncludeTotal {
			total, err := q.CountProviderEnableRequests(ctx, sqlc.CountProviderEnableRequestsParams{
				TenantID:    sc.TenantID,
				ProjectID:   optText(projectID),
				RequestedBy: optText(requestedByFilter),
				Status:      optText(status),
			})
			if err != nil {
				return err
			}
			page.Total = &total
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list provider requests: %w", err)
	}
	page.Items = make([]ProviderEnableRequestView, len(rows))
	for i, r := range rows {
		page.Items[i] = newProviderEnableRequestView(r)
	}
	return page, nil
}

func (s *ProviderPolicyService) ApproveProviderRequest(ctx context.Context, requestID string, in ApproveProviderRequestInput) (ProviderEnableRequestView, error) {
	decisionReason := strings.TrimSpace(in.DecisionReason)
	if utf8.RuneCountInString(decisionReason) > domain.MaxProviderRequestReasonLength {
		return ProviderEnableRequestView{}, invalidArgument("decision_reason", fmt.Errorf("decision_reason must be at most %d characters", domain.MaxProviderRequestReasonLength))
	}
	applyEgressPreset := true
	if in.ApplyEgressPreset != nil {
		applyEgressPreset = *in.ApplyEgressPreset
	}
	egressToTenant := true
	if in.EgressToTenant != nil {
		egressToTenant = *in.EgressToTenant
	}

	sc, p, err := tenantAuth(ctx, authz.AgentManage)
	if err != nil {
		return ProviderEnableRequestView{}, err
	}
	var (
		out   sqlc.ProviderEnableRequest
		mails []pendingMail
	)
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		r, err := q.LockProviderEnableRequest(ctx, sqlc.LockProviderEnableRequestParams{TenantID: sc.TenantID, ID: requestID})
		if err != nil {
			return notFoundOr(err, "provider_enable_request")
		}
		if r.Status != domain.ProviderRequestStatusPending {
			return errs.New(errs.CodeInvalidState, "the request has already been decided").WithDetails(map[string]any{"status": r.Status})
		}
		if err := q.LockTenantSettings(ctx, sc.TenantID); err != nil {
			return err
		}
		def, err := domain.ValidateTenantProviderKey(r.Driver, r.AcpKey)
		if err != nil {
			return invalidArgument("driver", err)
		}

		// 1. 若申请个人订阅登录，先校验平台 D-129 总闸门并把驱动加入租户个人登录白名单。
		if r.RequestedMode == domain.ProviderRequestModePersonalLogin {
			plat, err := loadPlatformProviderPolicy(ctx, q)
			if err != nil {
				return err
			}
			if !plat.AllowPersonalProviderLogin {
				return errs.New(errs.CodeInvalidState, domain.ErrPersonalLoginPlatformDisabled.Error())
			}
			if !slices.Contains(plat.AllowedPersonalLoginDrivers, def.Driver) {
				return errs.New(errs.CodeInvalidState, fmt.Errorf("%w: %q", domain.ErrPersonalLoginDriverNotAllowed, def.Driver).Error())
			}
			rawSec, err := q.GetTenantSecurityPolicy(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			sec, err := domain.ParseSecurityPolicy(rawSec)
			if err != nil {
				return err
			}
			// 若租户个人登录此前关闭，仅放行本次获批的驱动，严禁连带复活历史残留列表（D-131 H1）；
			// 若此前已开启，仅保留当前仍处于平台白名单内的既有驱动并追加本次驱动。
			var baseDrivers []string
			if sec.AllowPersonalProviderLogin {
				for _, existing := range sec.PersonalLoginDrivers {
					if slices.Contains(plat.AllowedPersonalLoginDrivers, existing) {
						baseDrivers = append(baseDrivers, existing)
					}
				}
			}
			sec.AllowPersonalProviderLogin = true
			nextDrivers, err := domain.ValidatePersonalLoginDrivers(append(baseDrivers, def.Driver))
			if err != nil {
				return err
			}
			sec.PersonalLoginDrivers = nextDrivers
			if err := q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{
				ID: sc.TenantID, SecurityPolicy: sec.JSON(),
			}); err != nil {
				return err
			}
		}

		// 2. 原子启用 tenant_providers（保留已有协议覆盖与默认模型；ACP 条目同步写入 tenant_agents）。
		if err := enableTenantProviderInTx(ctx, q, sc.TenantID, p.UserID, def, r.AcpKey); err != nil {
			return err
		}

		// 3. 若为个人订阅登录且勾选同步官方域名预设，写入尚未被覆盖的 provider_preset 出站规则并触发出站同步。
		appliedRuleIDs := []string{}
		if r.RequestedMode == domain.ProviderRequestModePersonalLogin && applyEgressPreset {
			presetRules := domain.ProviderPersonalLoginEgressRules(def.Driver)
			if len(presetRules) > 0 {
				targetProjectID := ""
				if !egressToTenant {
					targetProjectID = r.ProjectID
				}
				existingRows, err := q.ListEgressRules(ctx, sqlc.ListEgressRulesParams{
					TenantID:  sc.TenantID,
					ProjectID: optText(targetProjectID),
				})
				if err != nil {
					return err
				}
				existing := make([]domain.EgressRule, 0, len(existingRows))
				for _, er := range existingRows {
					existing = append(existing, ruleFromRow(er))
				}
				now := s.now()
				desc := fmt.Sprintf("D-129 personal login preset for %s (%s)", def.DisplayName, r.ID)
				for _, rule := range presetRules {
					if rule.CoveredBy(existing, now) {
						continue
					}
					created, err := insertEgressRule(ctx, q, sc.TenantID, targetProjectID, rule, desc, "provider_preset", p.UserID)
					if err != nil {
						return err
					}
					appliedRuleIDs = append(appliedRuleIDs, created.ID)
					existing = append(existing, rule)
				}
				if len(appliedRuleIDs) > 0 && s.egressQueue != nil {
					if err := s.egressQueue.EnqueueEgressSync(ctx, tx); err != nil {
						return err
					}
				}
			}
		}

		// 4. 更新审批单状态、发站内通知、记审计并触发租户在线实例配置同步。
		decided, err := q.DecideProviderEnableRequest(ctx, sqlc.DecideProviderEnableRequestParams{
			TenantID:             sc.TenantID,
			ID:                   r.ID,
			Status:               domain.ProviderRequestStatusApproved,
			DecidedBy:            text(p.UserID),
			DecidedAt:            ts(s.now()),
			DecisionReason:       decisionReason,
			AppliedEgressRuleIds: appliedRuleIDs,
		})
		if err != nil {
			return err
		}
		out = decided
		if mails, err = s.notifyRequesterProviderRequest(ctx, q, out, true); err != nil {
			return err
		}
		auditParams := map[string]any{
			"project_id":              r.ProjectID,
			"driver":                  r.Driver,
			"requested_mode":          r.RequestedMode,
			"apply_egress_preset":     applyEgressPreset,
			"egress_to_tenant":        egressToTenant,
			"applied_egress_rule_ids": appliedRuleIDs,
		}
		if r.AcpKey != "" {
			auditParams["acp_key"] = r.AcpKey
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "approveProviderRequest", ResourceType: "provider_enable_request", ResourceID: r.ID, Params: auditParams,
		}); err != nil {
			return err
		}
		if s.instanceSync != nil {
			return s.instanceSync.EnqueueCapabilitySync(ctx, tx, sc.TenantID, "")
		}
		return nil
	})
	if err != nil {
		return ProviderEnableRequestView{}, fmt.Errorf("approve provider request %s: %w", requestID, err)
	}
	s.sendProviderRequestMails(ctx, mails)
	return newProviderEnableRequestView(out), nil
}

func (s *ProviderPolicyService) RejectProviderRequest(ctx context.Context, requestID, reason string) (ProviderEnableRequestView, error) {
	cleanReason, err := domain.ValidateProviderRequestReason(reason)
	if err != nil {
		return ProviderEnableRequestView{}, invalidArgument("reason", err)
	}
	sc, p, err := tenantAuth(ctx, authz.AgentManage)
	if err != nil {
		return ProviderEnableRequestView{}, err
	}
	var (
		out   sqlc.ProviderEnableRequest
		mails []pendingMail
	)
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		r, err := q.LockProviderEnableRequest(ctx, sqlc.LockProviderEnableRequestParams{TenantID: sc.TenantID, ID: requestID})
		if err != nil {
			return notFoundOr(err, "provider_enable_request")
		}
		if r.Status != domain.ProviderRequestStatusPending {
			return errs.New(errs.CodeInvalidState, "the request has already been decided").WithDetails(map[string]any{"status": r.Status})
		}
		decided, err := q.DecideProviderEnableRequest(ctx, sqlc.DecideProviderEnableRequestParams{
			TenantID:             sc.TenantID,
			ID:                   r.ID,
			Status:               domain.ProviderRequestStatusRejected,
			DecidedBy:            text(p.UserID),
			DecidedAt:            ts(s.now()),
			DecisionReason:       cleanReason,
			AppliedEgressRuleIds: []string{},
		})
		if err != nil {
			return err
		}
		out = decided
		if mails, err = s.notifyRequesterProviderRequest(ctx, q, out, false); err != nil {
			return err
		}
		params := map[string]any{
			"project_id":     r.ProjectID,
			"driver":         r.Driver,
			"requested_mode": r.RequestedMode,
			"reason":         cleanReason,
		}
		if r.AcpKey != "" {
			params["acp_key"] = r.AcpKey
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "rejectProviderRequest", ResourceType: "provider_enable_request", ResourceID: r.ID, Params: params,
		})
	})
	if err != nil {
		return ProviderEnableRequestView{}, fmt.Errorf("reject provider request %s: %w", requestID, err)
	}
	s.sendProviderRequestMails(ctx, mails)
	return newProviderEnableRequestView(out), nil
}

func enableTenantProviderInTx(ctx context.Context, q *sqlc.Queries, tenantID, userID string, def domain.ProviderDefinition, acpKey string) error {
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
	protocolOverride := ""
	defaultModel := ""
	overrides := []byte("{}")
	if err == nil {
		protocolOverride = cur.RouteProtocolOverride
		defaultModel = cur.DefaultModel
		if len(cur.ConfigOverrides) > 0 {
			overrides = cur.ConfigOverrides
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if _, err := q.UpsertTenantProvider(ctx, sqlc.UpsertTenantProviderParams{
		TenantID:              tenantID,
		Driver:                def.Driver,
		AcpKey:                acpKey,
		Enabled:               true,
		RouteProtocolOverride: protocolOverride,
		DefaultModel:          defaultModel,
		ConfigOverrides:       overrides,
		UpdatedBy:             text(userID),
	}); err != nil {
		return err
	}
	if acpAgent != nil {
		curTA, taErr := q.GetTenantAgent(ctx, sqlc.GetTenantAgentParams{TenantID: tenantID, AgentID: acpAgent.ID})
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
		if _, err := q.UpsertTenantAgent(ctx, sqlc.UpsertTenantAgentParams{
			TenantID:        tenantID,
			AgentID:         acpAgent.ID,
			Enabled:         true,
			PinnedVersionID: pinned,
			UpdatedBy:       text(userID),
			Channel:         channel,
			VersionRange:    versionRange,
			UpgradePolicy:   upgradePolicy,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *ProviderPolicyService) notifyAdminsProviderRequest(ctx context.Context, q *sqlc.Queries, r sqlc.ProviderEnableRequest) ([]pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	admins, err := q.ListActiveTenantAdmins(ctx, r.TenantID)
	if err != nil {
		return nil, err
	}
	requester, err := q.GetUser(ctx, r.RequestedBy)
	if err != nil {
		return nil, err
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: r.TenantID, ID: r.ProjectID})
	if err != nil {
		return nil, err
	}
	data := map[string]any{
		"Requester": requester.Name,
		"Project":   project.Name,
		"Provider":  providerDisplayLabel(r.Driver, r.AcpKey),
		"Mode":      r.RequestedMode,
		"Reason":    r.Reason,
		"URL":       s.notifier.Link("/admin/"),
	}
	var mails []pendingMail
	for _, a := range admins {
		locale := i18n.Resolve(a.Locale)
		if err := s.notifyProviderInApp(ctx, q, r.TenantID, a.ID, locale, "provider_request_created", data, map[string]string{"request_id": r.ID, "driver": r.Driver}); err != nil {
			return nil, err
		}
		mails = append(mails, pendingMail{to: a.Email, locale: locale, key: "provider_request_created", data: data})
	}
	return mails, nil
}

func (s *ProviderPolicyService) notifyRequesterProviderRequest(ctx context.Context, q *sqlc.Queries, r sqlc.ProviderEnableRequest, approved bool) ([]pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	u, err := q.GetUser(ctx, r.RequestedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: r.TenantID, ID: r.ProjectID})
	if err != nil {
		return nil, err
	}
	locale := i18n.Resolve(u.Locale.String)
	data := map[string]any{
		"Project":  project.Name,
		"Provider": providerDisplayLabel(r.Driver, r.AcpKey),
		"Mode":     r.RequestedMode,
		"Approved": approved,
		"Reason":   r.DecisionReason,
	}
	if err := s.notifyProviderInApp(ctx, q, r.TenantID, u.ID, locale, "provider_request_decided", data, map[string]string{"request_id": r.ID, "driver": r.Driver}); err != nil {
		return nil, err
	}
	return []pendingMail{{to: u.Email, locale: locale, key: "provider_request_decided", data: data}}, nil
}

func (s *ProviderPolicyService) notifyProviderInApp(ctx context.Context, q *sqlc.Queries, tenantID, userID, locale, key string, data map[string]any, ref map[string]string) error {
	title, body, err := s.notifier.Render(key, locale, data)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(ref)
	if err != nil {
		return err
	}
	return q.CreateNotification(ctx, sqlc.CreateNotificationParams{
		ID:        ids.New(ids.Notification),
		UserID:    userID,
		TenantID:  text(tenantID),
		Type:      strings.ReplaceAll(key, "_", "."),
		Title:     title,
		Body:      body,
		Data:      raw,
		CreatedAt: ts(s.now()),
	})
}

func (s *ProviderPolicyService) sendProviderRequestMails(ctx context.Context, mails []pendingMail) {
	if s.notifier == nil || !s.notifier.MailEnabled() {
		return
	}
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil && s.logger != nil {
			s.logger.DebugContext(ctx, "provider request notification mail not sent", "template", m.key, "error", err)
		}
	}
}
