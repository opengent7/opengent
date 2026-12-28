package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ModelGatewayPluginService struct {
	store Store
	audit *audit.Recorder
	byKey map[string]catalog.Entry
}

func NewModelGatewayPluginService(s Store, rec *audit.Recorder, entries []catalog.Entry) *ModelGatewayPluginService {
	byKey := make(map[string]catalog.Entry, len(entries))
	for _, e := range entries {
		byKey[e.Manifest.PluginKey] = e
	}
	return &ModelGatewayPluginService{store: s, audit: rec, byKey: byKey}
}

type TenantGatewayPlugin struct {
	ID                       string
	Entry                    catalog.Entry
	DefaultStatus            string
	PlatformStatus           string
	Status                   string
	StatusSource             string
	Available                bool
	Reason                   string
	Capabilities             []domain.GatewayCapability
	ConnectionCount          int64
	UpdatedAt                *time.Time
	AllowDedicatedManagement bool
}

type PlatformGatewayPlugin struct {
	ID                       string
	Entry                    catalog.Entry
	PlatformStatus           string
	TenantDefaultStatus      string
	TenantsWithConnections   int64
	TenantsUsingDefault      int64
	UpdatedAt                time.Time
	AllowDedicatedManagement bool
	DedicatedConnections     int64
}

const (
	gatewayPluginSourceDefault = "default"
	gatewayPluginSourceTenant  = "tenant"
)

func (s *ModelGatewayPluginService) ListTenantPlugins(ctx context.Context) ([]TenantGatewayPlugin, error) {
	var rows []sqlc.ListTenantModelGatewayPluginsRow
	err := withGatewayReadBatch(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.ListTenantModelGatewayPlugins(ctx, tenantID)
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("model gateway plugins: %w", err)
	}
	out := make([]TenantGatewayPlugin, 0, len(rows))
	for _, r := range rows {
		if v, ok := s.tenantView(r); ok {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *ModelGatewayPluginService) EnableTenantPlugin(ctx context.Context, id string) (TenantGatewayPlugin, error) {
	return s.setTenantStatus(ctx, id, domain.GatewayPluginEnabled, "enableModelGatewayPlugin")
}

func (s *ModelGatewayPluginService) DisableTenantPlugin(ctx context.Context, id string) (TenantGatewayPlugin, error) {
	return s.setTenantStatus(ctx, id, domain.GatewayPluginDisabled, "disableModelGatewayPlugin")
}

func (s *ModelGatewayPluginService) setTenantStatus(ctx context.Context, id, status, action string) (TenantGatewayPlugin, error) {
	var (
		out             TenantGatewayPlugin
		changedTenantID string
	)
	err := withTenantTx(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		tenantID, userID := sc.TenantID, sc.UserID
		changedTenantID = tenantID
		plugin, err := q.LockModelGatewayPlugin(ctx, id)
		if err != nil {
			return notFoundOr(err, "model gateway plugin")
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
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err != nil {
		return TenantGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	if changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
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

func (s *ModelGatewayPluginService) ListPlatformPlugins(ctx context.Context) ([]PlatformGatewayPlugin, error) {
	var rows []sqlc.ListPlatformModelGatewayPluginsRow
	err := s.platformReadBatch(ctx, func(q *sqlc.Queries, _ string) error {
		got, err := q.ListPlatformModelGatewayPlugins(ctx)
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("model gateway plugins: %w", err)
	}
	out := make([]PlatformGatewayPlugin, 0, len(rows))
	for _, r := range rows {
		entry, ok := s.byKey[r.PluginKey]
		if !ok {
			continue
		}
		out = append(out, platformView(r, entry))
	}
	return out, nil
}

func (s *ModelGatewayPluginService) AllowPlatformPlugin(ctx context.Context, id string) (PlatformGatewayPlugin, error) {
	return s.setPlatformStatus(ctx, id, domain.GatewayPluginAllowed, "allowModelGatewayPlugin")
}

func (s *ModelGatewayPluginService) DenyPlatformPlugin(ctx context.Context, id string) (PlatformGatewayPlugin, error) {
	return s.setPlatformStatus(ctx, id, domain.GatewayPluginDenied, "denyModelGatewayPlugin")
}

func (s *ModelGatewayPluginService) setPlatformStatus(ctx context.Context, id, status, action string) (PlatformGatewayPlugin, error) {
	var out PlatformGatewayPlugin
	err := s.platformTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, userID string) error {
		cur, err := q.GetModelGatewayPlugin(ctx, id)
		if err != nil {
			return notFoundOr(err, "model gateway plugin")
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
		return notifyModelGatewayConfigChangedTx(ctx, tx, "")
	})
	if err != nil {
		return PlatformGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	invalidateModelGatewayCache("")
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

func (s *ModelGatewayPluginService) SetPlatformPluginTenantDefault(ctx context.Context, id, status string) (PlatformGatewayPlugin, error) {
	if !domain.ValidGatewayPluginTenantStatus(status) {
		return PlatformGatewayPlugin{}, invalidArgument("tenant_default_status", errors.New("tenant_default_status must be enabled or disabled"))
	}
	var out PlatformGatewayPlugin
	err := s.platformTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, userID string) error {
		cur, err := q.GetModelGatewayPlugin(ctx, id)
		if err != nil {
			return notFoundOr(err, "model gateway plugin")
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
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setModelGatewayPluginTenantDefault", ResourceType: "model_gateway_plugin", ResourceID: id,
			Params: map[string]any{
				"plugin_key": cur.PluginKey, "tenant_default_status": status, "previous": previous, "changed": previous != status,
				"tenants_using_default": out.TenantsUsingDefault,
			},
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, "")
	})
	if err != nil {
		return PlatformGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	invalidateModelGatewayCache("")
	return out, nil
}

func (s *ModelGatewayPluginService) SetPlatformPluginDedicatedManagement(ctx context.Context, id string, allow bool) (PlatformGatewayPlugin, error) {
	var out PlatformGatewayPlugin
	err := s.platformTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, userID string) error {
		cur, err := q.GetModelGatewayPlugin(ctx, id)
		if err != nil {
			return notFoundOr(err, "model gateway plugin")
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
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setModelGatewayPluginDedicatedManagement", ResourceType: "model_gateway_plugin", ResourceID: id,
			Params: map[string]any{
				"plugin_key": cur.PluginKey, "allow_dedicated_management": allow, "previous": cur.AllowDedicatedManagement,
				"changed": cur.AllowDedicatedManagement != allow, "dedicated_connections": out.DedicatedConnections,
			},
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, "")
	})
	if err != nil {
		return PlatformGatewayPlugin{}, fmt.Errorf("model gateway plugin %s: %w", id, err)
	}
	invalidateModelGatewayCache("")
	return out, nil
}

func (s *ModelGatewayPluginService) platformReadBatch(ctx context.Context, steps ...func(*sqlc.Queries, string) error) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog); err != nil {
		return err
	}
	if len(steps) == 0 {
		return nil
	}
	wrapped := make([]func(q *sqlc.Queries) error, len(steps))
	for i, step := range steps {
		if step == nil {
			continue
		}
		fn := step
		wrapped[i] = func(q *sqlc.Queries) error {
			return fn(q, id.UserID)
		}
	}
	return withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, UserID: id.UserID, ReadOnly: true}, wrapped...)
}

func (s *ModelGatewayPluginService) platformTx(ctx context.Context, fn func(*sqlc.Queries, pgx.Tx, string) error) error {
	return NewPlatformService(s.store, s.audit, DeploymentInfo{}).platformTx(ctx, authz.PlatformManageCatalog, fn)
}

func checkGatewayPlugin(ctx context.Context, q *sqlc.Queries, tenantID, pluginKey string, failed []string) error {
	kind, err := domain.GatewayPluginKind(pluginKey)
	if err != nil {
		return gatewayFieldErr(err)
	}
	row, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantID, PluginKey: pluginKey})
	state := domain.GatewayPluginState{Kind: kind, IntegrityFailed: slices.Contains(failed, pluginKey)}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	default:
		state.PlatformStatus, state.TenantDefault, state.TenantStatus = row.PlatformStatus, row.TenantDefaultStatus, row.TenantStatus.String
	}
	return gatewayPluginError(pluginKey, state.CheckAvailable())
}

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
