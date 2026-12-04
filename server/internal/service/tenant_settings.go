package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SecurityPolicyOptions 是安全策略中可以省略（保持当前值）的项。
type SecurityPolicyOptions struct {
	AllowMCP, InstanceGateway, AllowModelVirtualKeys *bool
	ModelVirtualKeyMaxTTLDays                        *int
	// Switches 是实例与 Runtime 的可选行为（产品负责人 2026-10-24），nil 的项保持当前值。
	Switches RuntimeSwitchOptions
	// SandboxUpgradeApply 是沙箱目标上 :upgrade 的生效方式（D-084，第 145 项），nil 保持当前值。
	SandboxUpgradeApply *string
	// ModelKeyIssuers 与 ModelKeyMemberLimit 是模型 API Key 的签发人范围与每人上限（D-084 第 151 项），nil 保持当前值。
	ModelKeyIssuers     *string
	ModelKeyMemberLimit *int
	// ModelKeyProjectAdminsLoosen 允许项目管理员放宽本项目的签发人范围（第 157 项），nil 保持当前值。
	ModelKeyProjectAdminsLoosen *bool
	// ContinuationModelMismatch 是 continuation 的模型名与绑定不同时的处理（reject / ignore，第 191 项），nil 保持当前值。
	ContinuationModelMismatch *string
	// ModelGatewayRestartChanges 是模型变更需要重启时的处理（on_next_start / warn / idle_restart，第 219、220、239 项），nil 保持当前值。
	ModelGatewayRestartChanges *string
	// HideTenantEgressRules 与 TargetsRequireProjectMembership 是可见范围的开关（第 197、198 项），nil 保持当前值。
	HideTenantEgressRules, TargetsRequireProjectMembership *bool
	// RecordBackendCost 允许记录外部后端上报的实际费用（第 202 项），nil 保持当前值。
	RecordBackendCost *bool
	// ModelGatewayLoopGuard 开启模型网关回复死循环检测（D-122），nil 保持当前值。
	ModelGatewayLoopGuard *bool
	// ModelGatewayStreamContinuation 开启模型网关跨协议流中断有界续写（D-122），nil 保持当前值。
	ModelGatewayStreamContinuation *bool
	// ModelGatewayPIIMasking 开启模型网关纯内存规则 PII 脱敏回填（D-122），nil 保持当前值。
	ModelGatewayPIIMasking *bool
	// ModelGatewayContentRouting 开启模型网关内容路由与决策模型（D-122），nil 保持当前值。
	ModelGatewayContentRouting *bool
}

// applyVisibilitySwitches 把设置了的可见范围开关覆盖到当前值上（第 197、198 项），参数写入审计。
func (o SecurityPolicyOptions) applyVisibilitySwitches(cur domain.VisibilitySwitches, params map[string]any) domain.VisibilitySwitches {
	out := cur
	if o.HideTenantEgressRules != nil {
		out.HideTenantEgressRules = *o.HideTenantEgressRules
	}
	if o.TargetsRequireProjectMembership != nil {
		out.TargetsRequireProjectMembership = *o.TargetsRequireProjectMembership
	}
	params["hide_tenant_egress_rules"] = out.HideTenantEgressRules
	params["targets_require_project_membership"] = out.TargetsRequireProjectMembership
	return out
}

// applyModelKeySwitches 把设置了的签发人范围与每人上限覆盖到当前值上并校验，参数写入审计。
func (o SecurityPolicyOptions) applyModelKeySwitches(cur domain.ModelKeySwitches, params map[string]any) (domain.ModelKeySwitches, error) {
	out := cur
	if o.ModelKeyIssuers != nil {
		out.ModelVirtualKeyIssuers = *o.ModelKeyIssuers
	}
	if o.ModelKeyMemberLimit != nil {
		if *o.ModelKeyMemberLimit < 1 {
			// 0 means "the default" only in stored policies; an explicit value must be in range
			return cur, invalidArgument("model_virtual_key_member_limit", fmt.Errorf("%w: model_virtual_key_member_limit must be between 1 and %d",
				domain.ErrInvalidModelKeySwitch, domain.MaxVirtualKeyMemberLimit))
		}
		out.ModelVirtualKeyMemberLimit = *o.ModelKeyMemberLimit
	}
	if o.ModelKeyProjectAdminsLoosen != nil {
		out.ModelVirtualKeyProjectAdminsLoosen = *o.ModelKeyProjectAdminsLoosen
	}
	if err := out.Validate(); err != nil {
		return cur, invalidArgument(domain.ModelKeySwitchField(err), err)
	}
	params["model_virtual_key_issuers"], params["model_virtual_key_member_limit"] = out.ModelVirtualKeyIssuers, out.ModelVirtualKeyMemberLimit
	params["model_virtual_key_project_admins_loosen"] = out.ModelVirtualKeyProjectAdminsLoosen
	return out, nil
}

// applyContinuationSwitches 把设置了的 continuation 开关覆盖到当前值上并校验（第 191 项），参数写入审计。
func (o SecurityPolicyOptions) applyContinuationSwitches(cur domain.ModelContinuationSwitches, params map[string]any) (domain.ModelContinuationSwitches, error) {
	out := cur
	if o.ContinuationModelMismatch != nil {
		out.ContinuationModelMismatch = *o.ContinuationModelMismatch
		if err := out.Validate(); err != nil || out.ContinuationModelMismatch == "" {
			return cur, invalidArgument("continuation_model_mismatch", fmt.Errorf("%w: continuation_model_mismatch must be reject or ignore",
				domain.ErrInvalidContinuationSwitch))
		}
	}
	params["continuation_model_mismatch"] = out.ContinuationModelMismatch
	return out, nil
}

// applyRestartSwitches 把设置了的模型变更重启开关覆盖到当前值上并校验（第 219、220、239 项），参数写入审计。
func (o SecurityPolicyOptions) applyRestartSwitches(cur domain.ModelRestartSwitches, params map[string]any) (domain.ModelRestartSwitches, error) {
	out := cur
	if o.ModelGatewayRestartChanges != nil {
		out.ModelGatewayRestartChanges = *o.ModelGatewayRestartChanges
		if err := out.Validate(); err != nil || out.ModelGatewayRestartChanges == "" {
			return cur, invalidArgument("model_gateway_restart_changes", fmt.Errorf("%w: model_gateway_restart_changes must be on_next_start, warn or idle_restart",
				domain.ErrInvalidModelRestartSwitch))
		}
	}
	params["model_gateway_restart_changes"] = out.ModelGatewayRestartChanges
	return out, nil
}

// RuntimeSwitchOptions 是安全策略中实例与 Runtime 开关的可选项（domain.RuntimeSwitches），nil 表示保持当前值。
type RuntimeSwitchOptions struct {
	IDETerminalEnv, IDEExtensionMarketplace, IDEExtensionGalleryURL *string
	RebuildSnapshotFallback, ModelGatewayUnroutedKeys               *string
}

// apply 把设置了的项覆盖到当前值上，校验合并后的结果并规范化市场地址；参数写入审计。
func (o RuntimeSwitchOptions) apply(cur domain.RuntimeSwitches, params map[string]any) (domain.RuntimeSwitches, error) {
	out := cur
	for _, f := range []struct {
		in  *string
		dst *string
	}{
		{o.IDETerminalEnv, &out.IDETerminalEnv},
		{o.IDEExtensionMarketplace, &out.IDEExtensionMarketplace},
		{o.IDEExtensionGalleryURL, &out.IDEExtensionGalleryURL},
		{o.RebuildSnapshotFallback, &out.RebuildSnapshotFallback},
		{o.ModelGatewayUnroutedKeys, &out.ModelGatewayUnroutedKeys},
	} {
		if f.in != nil {
			*f.dst = *f.in
		}
	}
	if err := out.Validate(); err != nil {
		return cur, invalidArgument(domain.RuntimeSwitchField(err), err)
	}
	if out.IDEExtensionGalleryURL != "" {
		out.IDEExtensionGalleryURL, _ = domain.NormalizeGalleryURL(out.IDEExtensionGalleryURL) // Validate 已校验
	}
	params["ide_terminal_env"], params["ide_extension_marketplace"] = out.IDETerminalEnv, out.IDEExtensionMarketplace
	params["ide_extension_gallery_url"], params["rebuild_snapshot_fallback"] = out.IDEExtensionGalleryURL, out.RebuildSnapshotFallback
	params["model_gateway_unrouted_keys"] = out.ModelGatewayUnroutedKeys
	return out, nil
}

// SetBranding 整体替换当前租户的品牌（租户管理员，需求文档 §6.8.5）。Logo 必须是本租户上传的素材。
func (s *TenantService) SetBranding(ctx context.Context, b domain.Branding) (*TenantView, error) {
	b, err := b.Normalize()
	if err != nil {
		return nil, invalidArgument("branding", err)
	}
	return s.updateSettings(ctx, "setTenantBranding", brandingParams(b), func(q *sqlc.Queries, _ pgx.Tx, tenantID string) error {
		for _, id := range b.AssetIDs() {
			_, err := q.GetTenantBrandAssetMeta(ctx, sqlc.GetTenantBrandAssetMetaParams{TenantID: text(tenantID), ID: id})
			if errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("logo_asset_id", fmt.Errorf("unknown brand asset %s", id))
			}
			if err != nil {
				return err
			}
		}
		return q.SetTenantBranding(ctx, sqlc.SetTenantBrandingParams{ID: tenantID, Branding: b.JSON()})
	})
}

// SetSecurityPolicy 替换当前租户的安全策略（租户管理员）。提高最低沙箱等级时，本租户不能存在低于该等级的实例规格。
// BreakGlassApproval 为空时保持当前值；它变化时通知租户全体成员（站内信与邮件，需求文档 §7.3）。allowMCP 为 nil 时保持
// 当前值（旧客户端不知道这一项）；它变化时同样通知全体成员（M6 M，D-073）。instanceGateway 为 nil 时同样保持当前值（M6 L）。
// opt 中为 nil 的字段保持当前值（旧客户端不知道这些项）：模型网关虚拟 Key 的开关与有效期上限（P1）同样如此。
func (s *TenantService) SetSecurityPolicy(ctx context.Context, p domain.SecurityPolicy, opt SecurityPolicyOptions) (*TenantView, error) {
	allowMCP, instanceGateway := opt.AllowMCP, opt.InstanceGateway
	if opt.ModelVirtualKeyMaxTTLDays != nil {
		p.ModelVirtualKeyMaxTTLDays = *opt.ModelVirtualKeyMaxTTLDays
		if p.ModelVirtualKeyMaxTTLDays < 1 || p.ModelVirtualKeyMaxTTLDays > domain.VirtualKeyTTLLimitDays {
			return nil, invalidArgument("model_virtual_key_max_ttl_days", domain.ErrVirtualKeyMaxTTL)
		}
	}
	if p.BreakGlassApproval != "" {
		if err := p.Validate(); err != nil {
			field := "min_sandbox_level"
			if errors.Is(err, domain.ErrInvalidBreakGlassApproval) {
				field = "break_glass_approval"
			}
			return nil, invalidArgument(field, err)
		}
	} else if err := domain.ValidateSandboxLevel(p.MinSandboxLevel); err != nil {
		return nil, invalidArgument("min_sandbox_level", err)
	}
	params := map[string]any{
		"min_sandbox_level": p.MinSandboxLevel, "allow_member_capabilities": p.AllowMemberCapabilities,
		"allow_direct_model_keys": p.AllowDirectModelKeys, "break_glass_approval": p.BreakGlassApproval,
	}
	if allowMCP != nil {
		p.AllowMCPEndpoint = *allowMCP
	}
	params["allow_mcp_endpoint"] = p.AllowMCPEndpoint
	if instanceGateway != nil {
		p.InstanceModelGateway = *instanceGateway
	}
	params["instance_model_gateway"] = p.InstanceModelGateway
	if opt.AllowModelVirtualKeys != nil {
		p.AllowModelVirtualKeys = *opt.AllowModelVirtualKeys
	}
	var mails []pendingNotice
	v, err := s.updateSettings(ctx, "setTenantSecurityPolicy", params, func(q *sqlc.Queries, tx pgx.Tx, tenantID string) error {
		// 省略的开关保持当前值：加行锁后读取，并发修改不同开关时不互相覆盖（第 330 项）。
		if err := q.LockTenantSettings(ctx, tenantID); err != nil {
			return err
		}
		raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
		if err != nil {
			return err
		}
		cur, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		if p.BreakGlassApproval == "" {
			p.BreakGlassApproval = cur.BreakGlassApproval
			params["break_glass_approval"] = p.BreakGlassApproval
		}
		if allowMCP == nil {
			p.AllowMCPEndpoint = cur.AllowMCPEndpoint
			params["allow_mcp_endpoint"] = p.AllowMCPEndpoint
		}
		if instanceGateway == nil {
			p.InstanceModelGateway = cur.InstanceModelGateway
			params["instance_model_gateway"] = p.InstanceModelGateway
		}
		if opt.AllowModelVirtualKeys == nil {
			p.AllowModelVirtualKeys = cur.AllowModelVirtualKeys
		}
		if opt.ModelVirtualKeyMaxTTLDays == nil {
			p.ModelVirtualKeyMaxTTLDays = cur.ModelVirtualKeyMaxTTLDays
		}
		params["allow_model_virtual_keys"] = p.AllowModelVirtualKeys
		params["model_virtual_key_max_ttl_days"] = p.ModelVirtualKeyMaxTTLDays
		if p.RuntimeSwitches, err = opt.Switches.apply(cur.RuntimeSwitches, params); err != nil {
			return err
		}
		if p.SandboxSwitches, err = applySandboxSwitches(opt.SandboxUpgradeApply, cur.SandboxSwitches, params); err != nil {
			return err
		}
		if p.ModelKeySwitches, err = opt.applyModelKeySwitches(cur.ModelKeySwitches, params); err != nil {
			return err
		}
		if p.ModelContinuationSwitches, err = opt.applyContinuationSwitches(cur.ModelContinuationSwitches, params); err != nil {
			return err
		}
		if p.ModelRestartSwitches, err = opt.applyRestartSwitches(cur.ModelRestartSwitches, params); err != nil {
			return err
		}
		p.VisibilitySwitches = opt.applyVisibilitySwitches(cur.VisibilitySwitches, params)
		p.BackendCostSwitches = cur.BackendCostSwitches
		if opt.RecordBackendCost != nil {
			p.RecordBackendCost = *opt.RecordBackendCost
		}
		params["record_backend_cost"] = p.RecordBackendCost
		p.ModelGatewayLoopGuard = cur.ModelGatewayLoopGuard
		if opt.ModelGatewayLoopGuard != nil {
			p.ModelGatewayLoopGuard = *opt.ModelGatewayLoopGuard
		}
		params["model_gateway_loop_guard"] = p.ModelGatewayLoopGuard
		p.ModelGatewayStreamContinuation = cur.ModelGatewayStreamContinuation
		if opt.ModelGatewayStreamContinuation != nil {
			p.ModelGatewayStreamContinuation = *opt.ModelGatewayStreamContinuation
		}
		params["model_gateway_stream_continuation"] = p.ModelGatewayStreamContinuation
		p.ModelGatewayPIIMasking = cur.ModelGatewayPIIMasking
		if opt.ModelGatewayPIIMasking != nil {
			p.ModelGatewayPIIMasking = *opt.ModelGatewayPIIMasking
		}
		params["model_gateway_pii_masking"] = p.ModelGatewayPIIMasking
		p.ModelGatewayContentRouting = cur.ModelGatewayContentRouting
		if opt.ModelGatewayContentRouting != nil {
			p.ModelGatewayContentRouting = *opt.ModelGatewayContentRouting
		}
		params["model_gateway_content_routing"] = p.ModelGatewayContentRouting
		if p.BreakGlassApproval != cur.BreakGlassApproval {
			if mails, err = s.notifyPolicy(ctx, q, tenantID, "break_glass_policy_changed", "break_glass.policy_changed",
				map[string]any{"OwnerApproval": p.BreakGlassApproval == domain.BreakGlassOwnerApproval}); err != nil {
				return err
			}
		}
		if p.AllowMCPEndpoint != cur.AllowMCPEndpoint {
			more, err := s.notifyPolicy(ctx, q, tenantID, "mcp_endpoint_policy_changed", "mcp_endpoint.policy_changed",
				map[string]any{"Enabled": p.AllowMCPEndpoint})
			if err != nil {
				return err
			}
			mails = append(mails, more...)
		}
		if !p.AllowDirectModelKeys {
			direct, err := q.ListDirectModelProviderIDs(ctx, tenantID)
			if err != nil {
				return err
			}
			if len(direct) > 0 {
				return errs.New(errs.CodeInvalidState, "model providers that inject keys into instances exist").
					WithDetails(map[string]any{"model_provider_ids": direct})
			}
		}
		if err := seedInstanceClasses(ctx, q, tenantID); err != nil {
			return err
		}
		classes, err := q.ListInstanceClasses(ctx, tenantID)
		if err != nil {
			return err
		}
		var weaker []string
		for _, c := range classes {
			if domain.SandboxRank(c.SandboxLevel) < domain.SandboxRank(p.MinSandboxLevel) {
				weaker = append(weaker, c.Key)
			}
		}
		if len(weaker) > 0 {
			return errs.New(errs.CodeInvalidState, "instance classes below the minimum sandbox level exist").
				WithDetails(map[string]any{"instance_classes": weaker})
		}
		if err := q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{ID: tenantID, SecurityPolicy: p.JSON()}); err != nil {
			return err
		}
		// 每次策略写入都对账，避免并发 PUT 的旧值比较漏掉变更；离线实例在启动时读取新策略。
		if s.capSync != nil {
			return s.capSync.EnqueueCapabilitySync(ctx, tx, tenantID, "")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.notifier.MailEnabled() {
		for _, m := range mails {
			if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil {
				s.logger.WarnContext(ctx, "tenant policy notification mail not sent", "tenant_id", v.ID, "error", err)
			}
		}
	}
	return v, nil
}

// notifyPolicy 在安全策略的某项变化时给租户全体有效成员写站内信（模板 key，通知类型 typ），返回提交后要发送的邮件。
// extra 之外模板还能用 Tenant 与 URL。
func (s *TenantService) notifyPolicy(ctx context.Context, q *sqlc.Queries, tenantID, key, typ string, extra map[string]any) ([]pendingNotice, error) {
	if s.notifier == nil {
		return nil, nil
	}
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	members, err := q.ListActiveTenantMemberContacts(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	data := map[string]any{"Tenant": t.Name, "URL": s.notifier.Link("/")}
	for k, v := range extra {
		data[k] = v
	}
	out := make([]pendingNotice, 0, len(members))
	for _, m := range members {
		locale := i18n.Resolve(m.Locale.String)
		title, body, err := s.notifier.Render(key, locale, data)
		if err != nil {
			return nil, err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: m.ID, TenantID: text(tenantID), Type: typ,
			Title: title, Body: body, Data: []byte(`{}`), CreatedAt: ts(now),
		}); err != nil {
			return nil, err
		}
		out = append(out, pendingNotice{to: m.Email, locale: locale, key: key, data: data})
	}
	return out, nil
}

// updateSettings 在租户管理员的作用域内执行 fn、写审计并返回修改后的租户。
func (s *TenantService) updateSettings(ctx context.Context, action string, params map[string]any, fn func(q *sqlc.Queries, tx pgx.Tx, tenantID string) error) (*TenantView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	var v *TenantView
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := fn(q, tx, sc.TenantID); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "tenant", ResourceID: sc.TenantID, Params: params,
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", action, sc.TenantID, err)
	}
	return v, nil
}

func brandingParams(b domain.Branding) map[string]any {
	return map[string]any{
		"display_name": b.DisplayName, "primary_color": b.PrimaryColor,
		"logo_light_asset_id": b.LogoLightAssetID, "logo_dark_asset_id": b.LogoDarkAssetID,
	}
}

// BrandAsset 是品牌素材的元数据。
type BrandAsset struct {
	ID          string
	ContentType string
	SizeBytes   int64
	SHA256      string
	CreatedAt   time.Time
}

// CreateBrandAsset 为当前租户上传品牌图片（租户管理员）。
func (s *TenantService) CreateBrandAsset(ctx context.Context, contentType string, data []byte) (*BrandAsset, error) {
	if err := validateBrandImage(contentType, data); err != nil {
		return nil, invalidArgument("data", err)
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return nil, err
	}
	var out *BrandAsset
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		out, err = insertBrandAsset(ctx, q, s.audit, text(sc.TenantID), p.UserID, contentType, data, "createTenantBrandAsset")
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create brand asset in %s: %w", sc.TenantID, err)
	}
	return out, nil
}

func insertBrandAsset(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, tenantID pgtype.Text, userID, contentType string, data []byte, action string) (*BrandAsset, error) {
	sum := sha256.Sum256(data)
	row, err := q.CreateBrandAsset(ctx, sqlc.CreateBrandAssetParams{
		ID: ids.New(ids.BrandAsset), TenantID: tenantID, ContentType: contentType, Data: data,
		SizeBytes: int64(len(data)), Sha256: hex.EncodeToString(sum[:]), CreatedBy: userID,
	})
	if err != nil {
		return nil, err
	}
	if err := rec.Record(ctx, q, audit.Entry{
		TenantID: tenantID.String, Action: action, ResourceType: "brand_asset", ResourceID: row.ID,
		Params: map[string]any{"content_type": contentType, "size_bytes": row.SizeBytes, "sha256": row.Sha256},
	}); err != nil {
		return nil, err
	}
	return &BrandAsset{ID: row.ID, ContentType: row.ContentType, SizeBytes: row.SizeBytes, SHA256: row.Sha256, CreatedAt: row.CreatedAt.Time.UTC()}, nil
}

// BrandAssetService 公开读取品牌素材。
type BrandAssetService struct {
	store Store
}

// NewBrandAssetService 创建 BrandAssetService。
func NewBrandAssetService(s Store) *BrandAssetService { return &BrandAssetService{store: s} }

// Get 返回素材内容。素材公开（RLS 对读取不限制），不需要认证。
func (s *BrandAssetService) Get(ctx context.Context, id string) (BrandAssetContent, error) {
	a, err := s.store.Queries().GetBrandAsset(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return BrandAssetContent{}, errs.NotFound("brand_asset")
	}
	if err != nil {
		return BrandAssetContent{}, fmt.Errorf("get brand asset %s: %w", id, err)
	}
	return BrandAssetContent{ContentType: a.ContentType, Data: a.Data}, nil
}
