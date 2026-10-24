package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ModelGatewayPluginService 是模型网关的插件目录（plan-model-gateway-plugins.md §6.1、§8）：平台注册的插件（manifest 与摘要来自
// modelgateway/catalog，启动时已校验）合并数据库中的平台允许 / 禁止（超级管理员）与租户启用状态（租户管理员）。
type ModelGatewayPluginService struct {
	store Store
	audit *audit.Recorder
	byKey map[string]catalog.Entry
	// failed 是本进程启动时摘要不一致的插件（model_gateway.plugin_digest_mismatch=disable_plugin，D-084 第 92 项）：
	// 对所有租户不可用（原因 digest_mismatch），不能启用。
	failed []string
}

// NewModelGatewayPluginService 创建 ModelGatewayPluginService；entries 是 catalog.LoadWithPolicy 的结果（已校验摘要，
// disable_plugin 时可以含摘要不一致的插件）。
func NewModelGatewayPluginService(s Store, rec *audit.Recorder, entries []catalog.Entry) *ModelGatewayPluginService {
	byKey := make(map[string]catalog.Entry, len(entries))
	for _, e := range entries {
		byKey[e.Manifest.PluginKey] = e
	}
	return &ModelGatewayPluginService{store: s, audit: rec, byKey: byKey, failed: catalog.IntegrityFailures(entries)}
}

// TenantGatewayPlugin 是插件的租户视图。
type TenantGatewayPlugin struct {
	ID    string
	Entry catalog.Entry
	// DefaultStatus 是平台给出的租户默认值（租户没有设置过时的状态，D-084 第 91 项）。
	DefaultStatus   string
	PlatformStatus  string
	Status          string
	StatusSource    string
	Available       bool
	Reason          string
	Capabilities    []domain.GatewayCapability
	ConnectionCount int64
	UpdatedAt       *time.Time
	// AllowDedicatedManagement 是平台是否允许该插件的连接使用专属后端级别的管理（PR E.5，默认否）。
	AllowDedicatedManagement bool
}

// PlatformGatewayPlugin 是插件的平台视图（超级管理员）。
type PlatformGatewayPlugin struct {
	ID                     string
	Entry                  catalog.Entry
	PlatformStatus         string
	TenantDefaultStatus    string
	TenantsWithConnections int64
	// TenantsUsingDefault 是没有为该插件写过设置的租户数（修改租户默认值会影响它们）。
	TenantsUsingDefault int64
	UpdatedAt           time.Time
	// AllowDedicatedManagement 与 DedicatedConnections：平台是否允许专属后端级别的管理，以及申请了该级别的连接数（PR E.5）。
	AllowDedicatedManagement bool
	DedicatedConnections     int64
}

// 租户状态的来源：default 表示租户没有设置过（取 domain.GatewayPluginDefaultStatus）。
const (
	gatewayPluginSourceDefault = "default"
	gatewayPluginSourceTenant  = "tenant"
)

// ListTenantPlugins 返回本租户的插件目录（租户管理员）。
func (s *ModelGatewayPluginService) ListTenantPlugins(ctx context.Context) ([]TenantGatewayPlugin, error) {
	var out []TenantGatewayPlugin
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tenantID, _ string) error {
		rows, err := q.ListTenantModelGatewayPlugins(ctx, tenantID)
		if err != nil {
			return err
		}
		out = make([]TenantGatewayPlugin, 0, len(rows))
		for _, r := range rows {
			if v, ok := s.tenantView(r); ok {
				out = append(out, v)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("model gateway plugins: %w", err)
	}
	return out, nil
}

// EnableTenantPlugin 为本租户启用插件（租户管理员）：只有平台允许的插件可以启用（否则 MODEL_GATEWAY_PLUGIN_NOT_ALLOWED）。
// 幂等：已启用时不改变状态，仍写审计 enableModelGatewayPlugin（参数 changed=false）。
func (s *ModelGatewayPluginService) EnableTenantPlugin(ctx context.Context, id string) (TenantGatewayPlugin, error) {
	return s.setTenantStatus(ctx, id, domain.GatewayPluginEnabled, "enableModelGatewayPlugin")
}

// DisableTenantPlugin 为本租户停用插件（租户管理员）：新请求不再经过该插件的连接，也不能新建 / 修改它的连接；连接、目录、
// 路由组与历史保留。幂等，写审计 disableModelGatewayPlugin。
func (s *ModelGatewayPluginService) DisableTenantPlugin(ctx context.Context, id string) (TenantGatewayPlugin, error) {
	return s.setTenantStatus(ctx, id, domain.GatewayPluginDisabled, "disableModelGatewayPlugin")
}

func (s *ModelGatewayPluginService) setTenantStatus(ctx context.Context, id, status, action string) (TenantGatewayPlugin, error) {
	var out TenantGatewayPlugin
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tenantID, userID string) error {
		// FOR SHARE: serialized with the platform's allow / deny, so no tenant enables a plugin after it was denied
		plugin, err := q.LockModelGatewayPlugin(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model gateway plugin")
		}
		if err != nil {
			return err
		}
		entry, ok := s.byKey[plugin.PluginKey]
		if !ok {
			return errs.NotFound("model gateway plugin")
		}
		cur, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantID, PluginKey: plugin.PluginKey})
		if err != nil {
			return err
		}
		state := domain.GatewayPluginState{
			Kind: string(entry.Manifest.Kind), PlatformStatus: plugin.PlatformStatus, TenantDefault: plugin.TenantDefaultStatus,
			TenantStatus: cur.TenantStatus.String, IntegrityFailed: !entry.Verified(),
		}
		if status == domain.GatewayPluginEnabled {
			if err := state.CanEnable(); err != nil {
				return gatewayPluginError(plugin.PluginKey, err)
			}
		}
		previous := state.TenantStatusOrDefault()
		if !cur.TenantStatus.Valid || cur.TenantStatus.String != status {
			if _, err := q.UpsertTenantModelGatewayPlugin(ctx, sqlc.UpsertTenantModelGatewayPluginParams{
				TenantID: tenantID, PluginID: plugin.ID, Status: status, UpdatedBy: text(userID),
			}); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "model_gateway_plugin", ResourceID: plugin.ID,
			Params: map[string]any{"plugin_key": plugin.PluginKey, "status": status, "previous_status": previous, "changed": previous != status},
		}); err != nil {
			return err
		}
		rows, err := q.ListTenantModelGatewayPlugins(ctx, tenantID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ID == plugin.ID {
				out, _ = s.tenantView(r)
			}
		}
		return nil
	})
	if err != nil {
		return TenantGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	return out, nil
}

func (s *ModelGatewayPluginService) tenantView(r sqlc.ListTenantModelGatewayPluginsRow) (TenantGatewayPlugin, bool) {
	entry, ok := s.byKey[r.PluginKey]
	if !ok {
		return TenantGatewayPlugin{}, false
	}
	state := domain.GatewayPluginState{
		Kind: string(entry.Manifest.Kind), PlatformStatus: r.PlatformStatus, TenantDefault: r.TenantDefaultStatus,
		TenantStatus: r.TenantStatus.String, IntegrityFailed: !entry.Verified(),
	}
	available, reason := state.Available()
	v := TenantGatewayPlugin{
		ID: r.ID, Entry: entry, PlatformStatus: r.PlatformStatus, Status: state.TenantStatusOrDefault(), DefaultStatus: state.DefaultStatus(),
		StatusSource: gatewayPluginSourceDefault, Available: available, Reason: reason,
		Capabilities:    domain.EffectiveGatewayCapabilities(entry.Declared(), entry.Compatibility.VerifiedCapabilities, state),
		ConnectionCount: r.ConnectionCount, UpdatedAt: timePtr(r.TenantUpdatedAt), AllowDedicatedManagement: r.AllowDedicatedManagement,
	}
	if r.TenantStatus.Valid {
		v.StatusSource = gatewayPluginSourceTenant
	}
	return v, true
}

// ListPlatformPlugins 返回平台插件目录（超级管理员）。
func (s *ModelGatewayPluginService) ListPlatformPlugins(ctx context.Context) ([]PlatformGatewayPlugin, error) {
	var out []PlatformGatewayPlugin
	err := s.platform(ctx, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListPlatformModelGatewayPlugins(ctx)
		if err != nil {
			return err
		}
		out = make([]PlatformGatewayPlugin, 0, len(rows))
		for _, r := range rows {
			entry, ok := s.byKey[r.PluginKey]
			if !ok {
				continue
			}
			out = append(out, platformView(r, entry))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("model gateway plugins: %w", err)
	}
	return out, nil
}

// AllowPlatformPlugin 平台允许插件（超级管理员），幂等，写跨租户审计 allowModelGatewayPlugin。
func (s *ModelGatewayPluginService) AllowPlatformPlugin(ctx context.Context, id string) (PlatformGatewayPlugin, error) {
	return s.setPlatformStatus(ctx, id, domain.GatewayPluginAllowed, "allowModelGatewayPlugin")
}

// DenyPlatformPlugin 平台禁止插件（超级管理员）：所有租户的新请求不再经过它、不能启用、不能新建 / 修改它的连接；租户的设置
// 与连接保留。幂等，写跨租户审计 denyModelGatewayPlugin。
func (s *ModelGatewayPluginService) DenyPlatformPlugin(ctx context.Context, id string) (PlatformGatewayPlugin, error) {
	return s.setPlatformStatus(ctx, id, domain.GatewayPluginDenied, "denyModelGatewayPlugin")
}

func (s *ModelGatewayPluginService) setPlatformStatus(ctx context.Context, id, status, action string) (PlatformGatewayPlugin, error) {
	var out PlatformGatewayPlugin
	err := s.platform(ctx, func(q *sqlc.Queries, userID string) error {
		cur, err := q.GetModelGatewayPlugin(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model gateway plugin")
		}
		if err != nil {
			return err
		}
		if _, ok := s.byKey[cur.PluginKey]; !ok {
			return errs.NotFound("model gateway plugin")
		}
		if cur.PlatformStatus != status {
			if _, err := q.SetModelGatewayPluginPlatformStatus(ctx, sqlc.SetModelGatewayPluginPlatformStatusParams{
				ID: id, PlatformStatus: status, UpdatedBy: text(userID),
			}); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "model_gateway_plugin", ResourceID: id,
			Params: map[string]any{"plugin_key": cur.PluginKey, "platform_status": status, "changed": cur.PlatformStatus != status},
		}); err != nil {
			return err
		}
		rows, err := q.ListPlatformModelGatewayPlugins(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ID == id {
				out = platformView(r, s.byKey[r.PluginKey])
			}
		}
		return nil
	})
	if err != nil {
		return PlatformGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	return out, nil
}

func platformView(r sqlc.ListPlatformModelGatewayPluginsRow, entry catalog.Entry) PlatformGatewayPlugin {
	state := domain.GatewayPluginState{Kind: string(entry.Manifest.Kind), TenantDefault: r.TenantDefaultStatus}
	return PlatformGatewayPlugin{
		ID: r.ID, Entry: entry, PlatformStatus: r.PlatformStatus, TenantDefaultStatus: state.DefaultStatus(),
		TenantsWithConnections: r.TenantsWithConnections, TenantsUsingDefault: r.TenantsUsingDefault, UpdatedAt: r.UpdatedAt.Time.UTC(),
		AllowDedicatedManagement: r.AllowDedicatedManagement, DedicatedConnections: r.DedicatedConnections,
	}
}

// SetPlatformPluginTenantDefault 修改插件的租户默认值（超级管理员，D-084 第 91 项）：没有为该插件写过设置的租户立即按新默认值
// 启用或停用（下一个请求起生效），已设置过的租户不受影响。幂等，写跨租户审计 setModelGatewayPluginTenantDefault（参数带受影响
// 的租户数与 changed）。
func (s *ModelGatewayPluginService) SetPlatformPluginTenantDefault(ctx context.Context, id, status string) (PlatformGatewayPlugin, error) {
	if !domain.ValidGatewayPluginTenantStatus(status) {
		return PlatformGatewayPlugin{}, invalidArgument("tenant_default_status", errors.New("tenant_default_status must be enabled or disabled"))
	}
	var out PlatformGatewayPlugin
	err := s.platform(ctx, func(q *sqlc.Queries, userID string) error {
		cur, err := q.GetModelGatewayPlugin(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model gateway plugin")
		}
		if err != nil {
			return err
		}
		entry, ok := s.byKey[cur.PluginKey]
		if !ok {
			return errs.NotFound("model gateway plugin")
		}
		previous := domain.GatewayPluginState{Kind: string(entry.Manifest.Kind), TenantDefault: cur.TenantDefaultStatus}.DefaultStatus()
		if previous != status || cur.TenantDefaultStatus != status {
			if _, err := q.SetModelGatewayPluginTenantDefault(ctx, sqlc.SetModelGatewayPluginTenantDefaultParams{
				ID: id, TenantDefaultStatus: status, UpdatedBy: text(userID),
			}); err != nil {
				return err
			}
		}
		rows, err := q.ListPlatformModelGatewayPlugins(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ID == id {
				out = platformView(r, entry)
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setModelGatewayPluginTenantDefault", ResourceType: "model_gateway_plugin", ResourceID: id,
			Params: map[string]any{
				"plugin_key": cur.PluginKey, "tenant_default_status": status, "previous": previous, "changed": previous != status,
				"tenants_using_default": out.TenantsUsingDefault,
			},
		})
	})
	if err != nil {
		return PlatformGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	return out, nil
}

// SetPlatformPluginDedicatedManagement 允许或禁止插件的连接使用专属后端级别（dedicated）的管理（超级管理员，PR E.5，默认禁止）：
// 禁止后已保存为 dedicated 的连接保留设置，但从下一个请求起不再具备 dedicated 级别（读取为 isolation_required，Gateway 不解密全局
// 凭据）。只对提供 dedicated 级别的插件有意义（其余为 INVALID_ARGUMENT）。幂等，写跨租户审计 setModelGatewayPluginDedicatedManagement
// （参数带 previous、changed 与申请了 dedicated 的连接数）。
func (s *ModelGatewayPluginService) SetPlatformPluginDedicatedManagement(ctx context.Context, id string, allow bool) (PlatformGatewayPlugin, error) {
	var out PlatformGatewayPlugin
	err := s.platform(ctx, func(q *sqlc.Queries, userID string) error {
		cur, err := q.GetModelGatewayPlugin(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("model gateway plugin")
		}
		if err != nil {
			return err
		}
		entry, ok := s.byKey[cur.PluginKey]
		if !ok {
			return errs.NotFound("model gateway plugin")
		}
		offered := false
		for _, t := range entry.Manifest.CapabilityTiers {
			offered = offered || string(t) == domain.GatewayTierDedicated
		}
		if !offered {
			return invalidArgument("allow_dedicated_management", errors.New("the plugin offers no dedicated management"))
		}
		if cur.AllowDedicatedManagement != allow {
			if _, err := q.SetModelGatewayPluginDedicatedManagement(ctx, sqlc.SetModelGatewayPluginDedicatedManagementParams{
				ID: id, AllowDedicatedManagement: allow, UpdatedBy: text(userID),
			}); err != nil {
				return err
			}
		}
		rows, err := q.ListPlatformModelGatewayPlugins(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ID == id {
				out = platformView(r, entry)
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setModelGatewayPluginDedicatedManagement", ResourceType: "model_gateway_plugin", ResourceID: id,
			Params: map[string]any{
				"plugin_key": cur.PluginKey, "allow_dedicated_management": allow, "previous": cur.AllowDedicatedManagement,
				"changed": cur.AllowDedicatedManagement != allow, "dedicated_connections": out.DedicatedConnections,
			},
		})
	})
	if err != nil {
		return PlatformGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	return out, nil
}

func (s *ModelGatewayPluginService) platform(ctx context.Context, fn func(*sqlc.Queries, string) error) error {
	return NewPlatformService(s.store, s.audit, DeploymentInfo{}).platform(ctx, authz.PlatformManageCatalog, fn)
}

// checkGatewayPlugin 确认插件对租户可用（新建 / 修改连接之前，在同一事务中）：租户未启用为 MODEL_GATEWAY_PLUGIN_DISABLED，
// 平台禁止或本进程摘要校验失败（failed）为 MODEL_GATEWAY_PLUGIN_NOT_ALLOWED。
func checkGatewayPlugin(ctx context.Context, q *sqlc.Queries, tenantID, pluginKey string, failed []string) error {
	kind, err := domain.GatewayPluginKind(pluginKey)
	if err != nil {
		return gatewayFieldErr(err)
	}
	row, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantID, PluginKey: pluginKey})
	state := domain.GatewayPluginState{Kind: kind, IntegrityFailed: slices.Contains(failed, pluginKey)}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// not registered on the platform: unavailable (fail closed)
	case err != nil:
		return err
	default:
		state.PlatformStatus, state.TenantDefault, state.TenantStatus = row.PlatformStatus, row.TenantDefaultStatus, row.TenantStatus.String
	}
	return gatewayPluginError(pluginKey, state.CheckAvailable())
}

// gatewayPluginStates 返回租户每个插件是否可用及不可用的原因（plugin_key → 原因，可用的插件原因为空）；没有登记的插件不在其中，
// 调用方按不可用处理。failed 是本进程摘要校验失败的插件（原因 digest_mismatch）。
func gatewayPluginStates(ctx context.Context, q *sqlc.Queries, tenantID string, failed []string) (map[string]string, error) {
	rows, err := q.ListTenantModelGatewayPluginStates(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		kind, err := domain.GatewayPluginKind(r.PluginKey)
		if err != nil {
			continue
		}
		_, reason := domain.GatewayPluginState{
			Kind: kind, PlatformStatus: r.PlatformStatus, TenantDefault: r.TenantDefaultStatus, TenantStatus: r.TenantStatus.String,
			IntegrityFailed: slices.Contains(failed, r.PluginKey),
		}.Available()
		out[r.PluginKey] = reason
	}
	return out, nil
}

// gatewayPluginReason 是插件对租户不可用的原因（没有登记的插件按平台禁止处理），可用时为空。
func gatewayPluginReason(states map[string]string, pluginKey string) string {
	reason, ok := states[pluginKey]
	if !ok {
		return domain.GatewayPluginReasonPlatformDenied
	}
	return reason
}

func gatewayPluginError(pluginKey string, err error) error {
	details := map[string]any{"plugin_key": pluginKey}
	switch {
	case errors.Is(err, domain.ErrGatewayPluginNotAllowed):
		return errs.New(errs.CodeModelGatewayPluginNotAllowed, "the model gateway plugin is denied by the platform").WithDetails(details)
	case errors.Is(err, domain.ErrGatewayPluginDisabled):
		return errs.New(errs.CodeModelGatewayPluginDisabled, "the model gateway plugin is not enabled for this tenant").WithDetails(details)
	}
	return err
}
