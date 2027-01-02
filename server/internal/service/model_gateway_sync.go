package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const DefaultModelSyncInterval = 6 * time.Hour

const modelSyncBatch = 50

const modelSyncActor = "model-sync"

const maxNotifiedModels = 10

func (s *ModelGatewayService) WithModelSync(notifier *notify.Notifier, clk clock.Clock, interval time.Duration, logger *slog.Logger) *ModelGatewayService {
	if interval <= 0 {
		interval = DefaultModelSyncInterval
	}
	s.notifier, s.clock, s.syncInterval, s.logger = notifier, clk, interval, logger
	return s
}

func (s *ModelGatewayService) now() time.Time {
	if s.clock == nil {
		return time.Now().UTC()
	}
	return s.clock.Now().UTC()
}

func (s *ModelGatewayService) log() *slog.Logger {
	if s.logger == nil {
		return slog.Default()
	}
	return s.logger
}

type ModelSyncView struct {
	ModelSync          string
	AutoDisableMissing bool
	DisableOnEmptyList bool
	NotifyEmail        bool
	LastSyncedAt       *time.Time
	Result             string
	ModelsCheckedAt    *time.Time
	Truncated          bool
	Addable            []modelgateway.UpstreamModel
	Disabled           []SyncDisabledEntry
	Reappeared         []SyncDisabledEntry
	Skipped            string
}

type SyncDisabledEntry struct{ ID, BackendModel, ModelSlug string }

func syncModels(p sqlc.ModelGatewayProvider) []modelgateway.UpstreamModel {
	var out []modelgateway.UpstreamModel
	if len(p.LastSyncModels) > 0 {
		_ = json.Unmarshal(p.LastSyncModels, &out)
	}
	return out
}

func modelSyncView(p sqlc.ModelGatewayProvider, catalog []string) *ModelSyncView {
	upstream := syncModels(p)
	byID := make(map[string]modelgateway.UpstreamModel, len(upstream))
	order := make([]string, 0, len(upstream))
	for _, m := range upstream {
		byID[m.ID] = m
		order = append(order, m.ID)
	}
	v := &ModelSyncView{
		ModelSync: p.ModelSync, AutoDisableMissing: p.AutoDisableMissing, LastSyncedAt: timePtr(p.LastSyncedAt),
		DisableOnEmptyList: p.DisableOnEmptyList, NotifyEmail: p.NotifyEmail,
		Result: p.LastSyncResult, ModelsCheckedAt: timePtr(p.LastSyncModelsAt), Truncated: p.LastSyncTruncated,
		Addable: []modelgateway.UpstreamModel{},
	}
	for _, id := range domain.AddableModels(order, catalog) {
		v.Addable = append(v.Addable, byID[id])
	}
	return v
}

func reappearedEntries(upstream []modelgateway.UpstreamModel, entries []SyncDisabledEntry, disabledMissing map[string]bool) []SyncDisabledEntry {
	if len(upstream) == 0 || len(disabledMissing) == 0 {
		return nil
	}
	present := make(map[string]bool, len(upstream))
	for _, m := range upstream {
		present[m.ID] = true
	}
	var out []SyncDisabledEntry
	for _, e := range entries {
		if disabledMissing[e.ID] && present[e.BackendModel] {
			out = append(out, e)
		}
	}
	return out
}

func (s *ModelGatewayService) GetModelSync(ctx context.Context, id string) (*ModelSyncView, error) {
	var (
		p    sqlc.ModelGatewayProvider
		rows []sqlc.ListModelCatalogEntriesForSyncReadRow
	)
	err := s.manageReadBatch(ctx,
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := loadGatewayProvider(ctx, q, tenantID, id, false)
			if err != nil {
				return err
			}
			p = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListModelCatalogEntriesForSyncRead(ctx, sqlc.ListModelCatalogEntriesForSyncReadParams{TenantID: tenantID, ProviderID: id})
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	catalog := make([]string, 0, len(rows))
	entries := make([]SyncDisabledEntry, 0, len(rows))
	missing := map[string]bool{}
	for _, r := range rows {
		catalog = append(catalog, r.BackendModel)
		entries = append(entries, SyncDisabledEntry{ID: r.ID, BackendModel: r.BackendModel, ModelSlug: r.ModelSlug})
		if !r.Enabled && r.DisabledReason == domain.CatalogDisabledUpstreamMissing {
			missing[r.ID] = true
		}
	}
	out := modelSyncView(p, catalog)
	out.Reappeared = reappearedEntries(syncModels(p), entries, missing)
	return out, nil
}

func (s *ModelGatewayService) SyncModels(ctx context.Context, id string) (*ModelSyncView, error) {
	tenantID, scope, prov, err := s.beforeGatewayCall(ctx, id)
	if err != nil {
		return nil, err
	}
	if prov.ID != "" && !prov.FetchModels {
		return nil, errs.New(errs.CodeInvalidState, "model list fetching is disabled for this provider")
	}
	out, err := s.syncProvider(ctx, tenantID, id, scope, false)
	if err != nil {
		return nil, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

func (s *ModelGatewayService) SweepModelSync(ctx context.Context, now time.Time) error {
	if s.tester == nil {
		return nil
	}
	interval := s.syncInterval
	if interval <= 0 {
		interval = DefaultModelSyncInterval
	}
	params := sqlc.ListDueModelSyncProvidersParams{
		DueBefore: pgtype.Timestamptz{Time: now.Add(-interval).UTC(), Valid: true},
		PageLimit: modelSyncBatch,
	}
	var due []sqlc.ListDueModelSyncProvidersRow
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListDueModelSyncProviders(ctx, params)
		if err != nil {
			return err
		}
		due = rows
		return nil
	}); err != nil {
		return fmt.Errorf("list due model sync: %w", err)
	}
	var g errgroup.Group
	g.SetLimit(externalSweepConcurrency)
	for _, d := range due {
		if ctx.Err() != nil {
			break
		}
		row := d
		g.Go(func() error {
			res, err := s.syncProvider(ctx, row.TenantID, row.ID, store.Scope{TenantID: row.TenantID}, true)
			if err != nil {
				if errs.From(err).Code != errs.CodeNotFound {
					s.log().WarnContext(ctx, "model sync failed", "tenant_id", row.TenantID, "provider_id", row.ID, "error", err)
				}
				return nil
			}
			s.log().InfoContext(ctx, "model sync", "tenant_id", row.TenantID, "provider_id", row.ID, "result", res.Result,
				"addable", len(res.Addable), "disabled", len(res.Disabled))
			return nil
		})
	}
	_ = g.Wait()
	return ctx.Err()
}

func (s *ModelGatewayService) syncProvider(ctx context.Context, tenantID, id string, scope store.Scope, system bool) (*ModelSyncView, error) {
	res, callErr := s.tester.ListUpstreamModels(ctx, tenantID, id)
	switch {
	case errors.Is(callErr, gateway.ErrModelConnectionNotFound):
		return nil, errs.NotFound("model gateway provider")
	case callErr != nil:
		res = gateway.ModelDiscoveryResult{ErrorClass: domain.ModelSyncResultGatewayUnavailable}
	}
	now := s.now()
	var (
		out   *ModelSyncView
		mails []pendingMail
	)
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		mails = nil
		if err := q.LockTenantModelRouteAutoGroups(ctx, tenantID); err != nil {
			return err
		}
		p, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		rows, err := q.ListModelCatalogEntriesForSync(ctx, sqlc.ListModelCatalogEntriesForSyncParams{TenantID: tenantID, ProviderID: id})
		if err != nil {
			return err
		}
		entries := make([]domain.ModelSyncEntry, 0, len(rows))
		for _, r := range rows {
			entries = append(entries, domain.ModelSyncEntry{ID: r.ID, BackendModel: r.BackendModel, Enabled: r.Enabled, DisabledReason: r.DisabledReason})
		}
		upstream := make([]string, 0, len(res.Models))
		for _, m := range res.Models {
			upstream = append(upstream, m.ID)
		}
		plan := domain.PlanModelSync(domain.ModelSyncInput{
			Upstream: upstream, Truncated: res.Truncated, ErrorClass: res.ErrorClass, AutoDisable: p.AutoDisableMissing,
			DisableOnEmpty: p.DisableOnEmptyList, Entries: entries,
		})
		var modelsRaw []byte
		if plan.Result == domain.ModelSyncResultOK {
			models := res.Models
			if models == nil {
				models = []modelgateway.UpstreamModel{}
			}
			if modelsRaw, err = json.Marshal(models); err != nil {
				return err
			}
		}
		p, err = q.RecordModelGatewayProviderSync(ctx, sqlc.RecordModelGatewayProviderSyncParams{
			TenantID: tenantID, ID: id, SyncedAt: pgtype.Timestamptz{Time: now, Valid: true}, Result: plan.Result,
			Models: modelsRaw, Truncated: res.Truncated,
		})
		if err != nil {
			return err
		}
		disabled := []SyncDisabledEntry{}
		auditEntries := make([]audit.Entry, 0, len(plan.Disable)+1)
		if len(plan.Disable) > 0 {
			updated, err := q.AutoDisableModelCatalogEntriesBatch(ctx, sqlc.AutoDisableModelCatalogEntriesBatchParams{
				TenantID:   tenantID,
				ProviderID: id,
				Ids:        plan.Disable,
				DisabledAt: pgtype.Timestamptz{Time: now, Valid: true},
			})
			if err != nil {
				return err
			}
			byID := make(map[string]sqlc.AutoDisableModelCatalogEntriesBatchRow, len(updated))
			for _, u := range updated {
				byID[u.ID] = u
			}
			disabled = make([]SyncDisabledEntry, 0, len(updated))
			for _, eid := range plan.Disable {
				e, ok := byID[eid]
				if !ok {
					continue
				}
				delete(byID, eid)
				disabled = append(disabled, SyncDisabledEntry{ID: e.ID, BackendModel: e.BackendModel, ModelSlug: e.ModelSlug})
				auditEntries = append(auditEntries, audit.Entry{
					TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: modelSyncActor, Action: "autoDisableModelCatalogEntry",
					ResourceType: "model_catalog_entry", ResourceID: e.ID,
					Params: map[string]any{
						"provider_id": id, "backend_model": e.BackendModel, "model_slug": e.ModelSlug, "reason": domain.CatalogDisabledUpstreamMissing,
					},
				})
			}
		}
		params := map[string]any{
			"result": plan.Result, "models": len(res.Models), "truncated": res.Truncated, "addable": len(plan.Addable),
			"disabled": len(disabled), "reappeared": len(plan.Reappeared), "trigger": "manual",
		}
		if plan.Skipped != "" {
			params["auto_disable_skipped"] = plan.Skipped
		}
		entry := audit.Entry{Action: "syncModelGatewayProviderModels", ResourceType: "model_gateway_provider", ResourceID: id, Params: params}
		if system {
			entry.TenantID, entry.ActorType, entry.ActorID = tenantID, audit.ActorSystem, modelSyncActor
			params["trigger"] = "schedule"
		}
		auditEntries = append(auditEntries, entry)
		if err := s.audit.RecordBatch(ctx, q, auditEntries); err != nil {
			return err
		}
		if len(disabled) > 0 {
			if mails, err = s.notifyAutoDisabled(ctx, q, tenantID, p, disabled, now); err != nil {
				return err
			}
		}
		catalog := make([]string, 0, len(rows))
		byEntryID := make(map[string]SyncDisabledEntry, len(rows))
		for _, r := range rows {
			catalog = append(catalog, r.BackendModel)
			byEntryID[r.ID] = SyncDisabledEntry{ID: r.ID, BackendModel: r.BackendModel, ModelSlug: r.ModelSlug}
		}
		out = modelSyncView(p, catalog)
		out.Disabled, out.Skipped = disabled, plan.Skipped
		if len(plan.Reappeared) > 0 {
			reappeared := make([]SyncDisabledEntry, 0, len(plan.Reappeared))
			for _, eid := range plan.Reappeared {
				if e, ok := byEntryID[eid]; ok {
					reappeared = append(reappeared, e)
				}
			}
			out.Reappeared = reappeared
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, tenantID)
	})
	if err != nil {
		return nil, err
	}
	invalidateModelGatewayCache(tenantID)
	if out != nil && len(out.Disabled) > 0 && s.autoGroups != nil {
		reconcileCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if _, rerr := s.autoGroups.ReconcileAutoGroupsForTenant(reconcileCtx, tenantID); rerr != nil {
			s.log().WarnContext(reconcileCtx, "auto-group reconciliation after model sync failed", "tenant_id", tenantID, "provider_id", id, "error", rerr)
		}
	}
	if out != nil && len(out.Disabled) > 0 && s.alerts != nil {
		models := make([]string, 0, min(len(out.Disabled), maxNotifiedModels))
		for i, d := range out.Disabled {
			if i == maxNotifiedModels {
				break
			}
			models = append(models, d.BackendModel)
		}
		s.alerts.EmitAlert(ctx, tenantID, notify.AlertPayload{
			EventType:  domain.AlertEventModelSyncDisabled,
			Severity:   "warning",
			Title:      "Model catalog entries auto-disabled",
			Summary:    fmt.Sprintf("Model sync disabled %d missing model(s) on provider %s: %s.", len(out.Disabled), id, joinModels(models, len(out.Disabled))),
			Metadata:   map[string]any{"provider_id": id, "disabled_count": len(out.Disabled)},
			OccurredAt: now.UTC(),
		})
	}
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil {
			s.log().WarnContext(ctx, "model catalog auto-disable mail not sent", "tenant_id", tenantID, "provider_id", id, "error", err)
		}
	}
	if callErr != nil {
		return nil, errs.Wrap(errs.CodeUnavailable, errGatewayTestUnavailable.Message, callErr)
	}
	return out, nil
}

func setModelSyncOptions(ctx context.Context, q *sqlc.Queries, tenantID, id string, o domain.ModelSyncOptions) (sqlc.ModelGatewayProvider, error) {
	return q.SetModelGatewayProviderSyncOptions(ctx, sqlc.SetModelGatewayProviderSyncOptionsParams{
		TenantID: tenantID, ID: id, DisableOnEmptyList: o.DisableOnEmptyList, NotifyEmail: o.NotifyEmail,
	})
}

func (s *ModelGatewayService) notifyAutoDisabled(ctx context.Context, q *sqlc.Queries, tenantID string, p sqlc.ModelGatewayProvider,
	disabled []SyncDisabledEntry, now time.Time,
) ([]pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	admins, err := q.ListTenantAdminContacts(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, maxNotifiedModels)
	for i, d := range disabled {
		if i == maxNotifiedModels {
			break
		}
		models = append(models, d.BackendModel)
	}
	entryIDs := make([]string, 0, len(disabled))
	for _, d := range disabled {
		entryIDs = append(entryIDs, d.ID)
	}
	ref, err := json.Marshal(map[string]any{"provider_id": p.ID, "entry_ids": entryIDs})
	if err != nil {
		return nil, err
	}
	data := map[string]any{"Provider": p.Name, "Count": len(disabled), "Models": joinModels(models, len(disabled))}
	var mails []pendingMail
	for _, a := range admins {
		locale := i18n.Resolve(a.Locale.String)
		title, body, err := s.notifier.Render("model_catalog_auto_disabled", locale, data)
		if err != nil {
			return nil, err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: a.ID, TenantID: text(tenantID), Type: "model_gateway.catalog_auto_disabled",
			Title: title, Body: body, Data: ref, CreatedAt: ts(now),
		}); err != nil {
			return nil, err
		}
		if p.NotifyEmail && a.Email != "" {
			mails = append(mails, pendingMail{to: a.Email, locale: locale, key: "model_catalog_auto_disabled", data: map[string]any{
				"Provider": p.Name, "Count": len(disabled), "Models": data["Models"], "URL": s.notifier.Link("/admin/"),
			}})
		}
	}
	return mails, nil
}

func joinModels(models []string, total int) string {
	out := strings.Join(models, ", ")
	if total > len(models) {
		out += ", …"
	}
	return out
}
