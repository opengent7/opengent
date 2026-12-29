package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CatalogEntryInput struct {
	BackendModel, BackendRouteRef       string
	NewBackendModel, NewBackendRouteRef *string
	ModelSlug, DisplayName              *string
	Protocols                           *[]string
	ContextTokens                       *int64
	Enabled                             *bool
	Price                               *domain.ModelPrice
	ClearPrice                          bool
}

func catalogPrice(price *domain.ModelPrice) (*domain.ModelPrice, []byte, error) {
	if price == nil {
		return nil, nil, nil
	}
	p, err := price.Normalize()
	if err != nil {
		return nil, nil, gatewayFieldErr(err)
	}
	raw, err := json.Marshal(p)
	return &p, raw, err
}

func loadCatalogEntry(ctx context.Context, q *sqlc.Queries, tenantID, providerID, id string) (sqlc.ModelCatalogEntry, error) {
	e, err := q.GetModelCatalogEntry(ctx, sqlc.GetModelCatalogEntryParams{TenantID: tenantID, ProviderID: providerID, ID: id})
	return e, notFoundOrWrap(err, "model catalog entry", "load model catalog entry "+id)
}

type catalogEntryBatchItem struct {
	spec        domain.CatalogEntrySpec
	enabled     bool
	price       *domain.ModelPrice
	priceRaw    []byte
	priceSource string
}

func (s *ModelGatewayService) insertCatalogEntryTx(
	ctx context.Context, q *sqlc.Queries, tenantID, userID, providerID string,
	spec domain.CatalogEntrySpec, enabled bool, price *domain.ModelPrice, priceRaw []byte, priceSource string, auditPrice bool,
) (sqlc.ModelCatalogEntry, error) {
	if priceSource == "" {
		priceSource = domain.PriceSourceManual
	}
	out, err := q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
		ID: ids.New(ids.ModelCatalogEntry), TenantID: tenantID, ProviderID: providerID, BackendModel: spec.BackendModel,
		BackendRouteRef: spec.BackendRouteRef, ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName, Protocols: spec.Protocols,
		ContextTokens: contextTokens(spec.ContextTokens), Source: "manual", Enabled: enabled, CreatedBy: text(userID),
		PriceSnapshot: priceRaw, PriceSource: priceSource,
	})
	if err != nil {
		return sqlc.ModelCatalogEntry{}, conflictOr(err, "this backend model is already in the catalog", "backend_model")
	}
	params := map[string]any{
		"provider_id": providerID, "backend_model": spec.BackendModel, "backend_route_ref": spec.BackendRouteRef,
		"model_slug": spec.ModelSlug, "protocols": spec.Protocols, "enabled": enabled,
	}
	if auditPrice {
		params["price"] = price
	}
	return out, s.audit.Record(ctx, q, audit.Entry{
		Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: out.ID, Params: params,
	})
}

func (s *ModelGatewayService) insertCatalogEntriesBatchTx(
	ctx context.Context, q *sqlc.Queries, tenantID, userID, providerID string,
	items []catalogEntryBatchItem, auditPrice bool,
) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) == 1 {
		it := items[0]
		_, err := s.insertCatalogEntryTx(ctx, q, tenantID, userID, providerID, it.spec, it.enabled, it.price, it.priceRaw, it.priceSource, auditPrice)
		return err
	}
	n := len(items)
	arg := sqlc.CreateModelCatalogEntriesBatchParams{
		Ids:              make([]string, n),
		TenantID:         tenantID,
		ProviderID:       providerID,
		BackendModels:    make([]string, n),
		BackendRouteRefs: make([]string, n),
		ModelSlugs:       make([]string, n),
		DisplayNames:     make([]string, n),
		ProtocolsCsv:     make([]string, n),
		ContextTokens:    make([]int32, n),
		Source:           "manual",
		Enableds:         make([]bool, n),
		CreatedBy:        text(userID),
		PriceSnapshots:   make([]string, n),
		PriceSources:     make([]string, n),
	}
	audits := make([]audit.Entry, n)
	for i, it := range items {
		id := ids.New(ids.ModelCatalogEntry)
		priceSource := it.priceSource
		if priceSource == "" {
			priceSource = domain.PriceSourceManual
		}
		arg.Ids[i] = id
		arg.BackendModels[i] = it.spec.BackendModel
		arg.BackendRouteRefs[i] = it.spec.BackendRouteRef
		arg.ModelSlugs[i] = it.spec.ModelSlug
		arg.DisplayNames[i] = it.spec.DisplayName
		arg.ProtocolsCsv[i] = strings.Join(it.spec.Protocols, ",")
		if it.spec.ContextTokens > 0 {
			arg.ContextTokens[i] = int32(it.spec.ContextTokens) //nolint:gosec // bounded by domain.MaxContextTokens
		}
		arg.Enableds[i] = it.enabled
		if len(it.priceRaw) > 0 {
			arg.PriceSnapshots[i] = string(it.priceRaw)
		}
		arg.PriceSources[i] = priceSource
		params := map[string]any{
			"provider_id": providerID, "backend_model": it.spec.BackendModel, "backend_route_ref": it.spec.BackendRouteRef,
			"model_slug": it.spec.ModelSlug, "protocols": it.spec.Protocols, "enabled": it.enabled,
		}
		if auditPrice {
			params["price"] = it.price
		}
		audits[i] = audit.Entry{
			Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id, Params: params,
		}
	}
	if err := q.CreateModelCatalogEntriesBatch(ctx, arg); err != nil {
		return conflictOr(err, "this backend model is already in the catalog", "backend_model")
	}
	return s.audit.RecordBatch(ctx, q, audits)
}

func contextTokens(n int64) pgtype.Int4 {
	return pgtype.Int4{Int32: int32(n), Valid: n > 0} //nolint:gosec // bounded by domain.MaxContextTokens
}

func (s *ModelGatewayService) ListCatalogEntries(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[CatalogEntryView], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	limit := pageLimit(size)
	var (
		out  Page[CatalogEntryView]
		rows []sqlc.ModelCatalogEntry
	)
	err = s.manageReadBatch(ctx,
		func(q *sqlc.Queries, tenantID, _ string) error {
			_, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
			return err
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListModelCatalogEntries(ctx, sqlc.ListModelCatalogEntriesParams{
				TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: limit,
			})
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
	)
	if err != nil {
		return &out, err
	}
	out = buildPage(rows, size,
		func(r sqlc.ModelCatalogEntry) (time.Time, string) { return r.CreatedAt.Time, r.ID },
		newCatalogEntryView,
	)
	return &out, nil
}

func (s *ModelGatewayService) GetCatalogEntry(ctx context.Context, providerID, id string) (CatalogEntryView, error) {
	var out sqlc.ModelCatalogEntry
	err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		out = got
		return nil
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
	return newCatalogEntryView(out), nil
}

func (s *ModelGatewayService) CreateCatalogEntry(ctx context.Context, providerID string, in CatalogEntryInput) (CatalogEntryView, error) {
	spec := domain.CatalogEntrySpec{BackendModel: in.BackendModel, BackendRouteRef: in.BackendRouteRef}
	assign(&spec.ModelSlug, in.ModelSlug)
	assign(&spec.DisplayName, in.DisplayName)
	if in.Protocols != nil {
		spec.Protocols = *in.Protocols
	}
	if in.ContextTokens != nil {
		spec.ContextTokens = *in.ContextTokens
	}
	enabled := in.Enabled == nil || *in.Enabled
	price, priceRaw, err := catalogPrice(in.Price)
	if err != nil {
		return CatalogEntryView{}, err
	}
	var out sqlc.ModelCatalogEntry
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		if spec, err = spec.Normalize(p.ProviderKind); err != nil {
			return gatewayFieldErr(err)
		}
		hint := providerMetaHint(p.UpstreamProvider, p.UpstreamBaseUrl, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, p.GeminiBaseUrl)
		var prSrc string
		spec, price, priceRaw, prSrc = enrichCatalogFromModelsDev(spec, hint, price, priceRaw, false)
		out, err = s.insertCatalogEntryTx(ctx, q, tenantID, userID, providerID, spec, enabled, price, priceRaw, prSrc, true)
		return err
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return newCatalogEntryView(out), nil
}

func (s *ModelGatewayService) UpdateCatalogEntry(ctx context.Context, providerID, id string, in CatalogEntryInput) (CatalogEntryView, error) {
	if in.ClearPrice && in.Price != nil {
		return CatalogEntryView{}, invalidArgument("clear_price", errors.New("clear_price cannot be combined with price"))
	}
	price, priceRaw, err := catalogPrice(in.Price)
	if err != nil {
		return CatalogEntryView{}, err
	}
	var out sqlc.ModelCatalogEntry
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		cur, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		spec := domain.CatalogEntrySpec{
			BackendModel: cur.BackendModel, BackendRouteRef: cur.BackendRouteRef, ModelSlug: cur.ModelSlug,
			DisplayName: cur.DisplayName, Protocols: cur.Protocols, ContextTokens: int64(cur.ContextTokens.Int32),
		}
		assign(&spec.BackendModel, in.NewBackendModel)
		assign(&spec.BackendRouteRef, in.NewBackendRouteRef)
		assign(&spec.ModelSlug, in.ModelSlug)
		assign(&spec.DisplayName, in.DisplayName)
		changed := map[string]any{}
		if in.Protocols != nil {
			spec.Protocols = *in.Protocols
		}
		if in.ContextTokens != nil {
			spec.ContextTokens = *in.ContextTokens
		}
		if spec, err = spec.Normalize(p.ProviderKind); err != nil {
			return gatewayFieldErr(err)
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if spec.BackendModel != cur.BackendModel {
			changed["backend_model"] = spec.BackendModel
		}
		if spec.BackendRouteRef != cur.BackendRouteRef {
			changed["backend_route_ref"] = spec.BackendRouteRef
		}
		if spec.ModelSlug != cur.ModelSlug {
			changed["model_slug"] = spec.ModelSlug
		}
		if spec.DisplayName != cur.DisplayName {
			changed["display_name"] = spec.DisplayName
		}
		if !slices.Equal(spec.Protocols, cur.Protocols) {
			changed["protocols"] = spec.Protocols
		}
		if spec.ContextTokens != int64(cur.ContextTokens.Int32) {
			changed["context_tokens"] = spec.ContextTokens
		}
		if enabled != cur.Enabled {
			changed["enabled"] = enabled
		}
		snapshot := cur.PriceSnapshot
		priceSource := cur.PriceSource
		if priceSource == "" {
			priceSource = domain.PriceSourceManual
		}
		switch {
		case in.ClearPrice:
			if len(snapshot) > 0 {
				changed["price"] = nil
			}
			snapshot = nil
			priceSource = domain.PriceSourceManual
		case price != nil:
			if old, ok := decodePrice(cur.PriceSnapshot); !ok || old != *price {
				changed["price"] = price
			}
			snapshot = priceRaw
			priceSource = domain.PriceSourceManual
		}
		out, err = q.UpdateModelCatalogEntry(ctx, sqlc.UpdateModelCatalogEntryParams{
			TenantID: tenantID, ProviderID: providerID, ID: id,
			BackendModel: spec.BackendModel, BackendRouteRef: spec.BackendRouteRef,
			ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName,
			Protocols: spec.Protocols, ContextTokens: contextTokens(spec.ContextTokens), Enabled: enabled,
			PriceSnapshot: snapshot, PriceSource: priceSource,
		})
		if err != nil {
			return conflictOr(err, "this backend model is already in the catalog", "backend_model")
		}
		cascaded, err := cascadeCatalogEntryUpdateTx(ctx, q, s.clock, s.audit, tenantID, userID, p, cur, out)
		if err != nil {
			return err
		}
		if len(cascaded) > 0 {
			changed["cascaded_route_groups"] = detachedRouteGroupsAuditParam(cascaded)
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id, Params: changed,
		})
	})
	if err != nil {
		return CatalogEntryView{}, err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return newCatalogEntryView(out), nil
}

func (s *ModelGatewayService) DeleteCatalogEntry(ctx context.Context, providerID, id string) error {
	if err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		detached, err := detachFromRouteGroupsTx(
			ctx, q, s.clock, s.audit, tenantID, userID, "catalog_entry_deleted",
			func(m domain.RouteMember) bool {
				return m.ProviderID == providerID && m.BackendModel == cur.BackendModel && m.BackendRouteRef == cur.BackendRouteRef
			},
			func(dm *domain.DecisionModelConfig) bool {
				return dm != nil && dm.ProviderID == providerID && dm.BackendModel == cur.BackendModel && cur.BackendRouteRef == ""
			},
		)
		if err != nil {
			return err
		}
		if _, err := q.DeleteModelCatalogEntry(ctx, sqlc.DeleteModelCatalogEntryParams{TenantID: tenantID, ProviderID: providerID, ID: id}); err != nil {
			return err
		}
		params := map[string]any{"provider_id": providerID, "backend_model": cur.BackendModel, "model_slug": cur.ModelSlug}
		if len(detached) > 0 {
			params["detached_route_groups"] = detachedRouteGroupsAuditParam(detached)
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id,
			Params: params,
		})
	}); err != nil {
		return err
	}
	s.reconcileAutoGroupsBestEffort(ctx)
	return nil
}
