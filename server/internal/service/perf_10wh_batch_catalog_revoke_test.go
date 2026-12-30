package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type recordedBatchAudit struct {
	ids           []string
	tenantIDs     []string
	actorTypes    []string
	actorIDs      []string
	actorRoles    []string
	actions       []string
	resourceTypes []string
	resourceIDs   []string
	paramsDigests []string
	results       []string
}

type recordedSingleAudit struct {
	id           string
	tenantID     pgtype.Text
	actorType    string
	actorID      string
	actorRole    string
	action       string
	resourceType string
	resourceID   string
	paramsDigest []byte
	result       string
}

type recordedCatalogBatch struct {
	ids              []string
	tenantID         string
	providerID       string
	backendModels    []string
	backendRouteRefs []string
	modelSlugs       []string
	displayNames     []string
	protocolsCSV     []string
	contextTokens    []int32
	source           string
	enableds         []bool
	createdBy        pgtype.Text
	priceSnapshots   []string
	priceSources     []string
}

type recordedVKEventBatch struct {
	ids           []string
	tenantID      string
	virtualKeyIDs []string
	action        string
	actorID       pgtype.Text
	reason        string
	createdAt     pgtype.Timestamptz
}

type capture10WHDB struct {
	provider        sqlc.ModelGatewayProvider
	syncEntries     []sqlc.ListModelCatalogEntriesForSyncRow
	disableReturn   []perf3StringRow
	revokedKeys     []string
	catalogBatchErr error
	disableBatchErr error
	vkEventBatchErr error

	ops                []string
	singleCatalogCalls int
	catalogBatches     []recordedCatalogBatch
	singleAudits       []recordedSingleAudit
	batchAudits        []recordedBatchAudit
	singleVKEvents     int
	vkEventBatches     []recordedVKEventBatch
}

func (db *capture10WHDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "pg_notify") {
		db.ops = append(db.ops, "pg_notify")
		return pgconn.NewCommandTag("SELECT 1"), nil
	}
	name := catalogSQLName(query)
	db.ops = append(db.ops, name)
	switch name {
	case "LockTenantModelRouteAutoGroups":
		return pgconn.NewCommandTag("SELECT 1"), nil
	case "CreateModelCatalogEntriesBatch":
		if db.catalogBatchErr != nil {
			return pgconn.CommandTag{}, db.catalogBatchErr
		}
		db.catalogBatches = append(db.catalogBatches, recordedCatalogBatch{
			ids:              slices.Clone(args[0].([]string)),
			tenantID:         args[1].(string),
			providerID:       args[2].(string),
			backendModels:    slices.Clone(args[3].([]string)),
			backendRouteRefs: slices.Clone(args[4].([]string)),
			modelSlugs:       slices.Clone(args[5].([]string)),
			displayNames:     slices.Clone(args[6].([]string)),
			protocolsCSV:     slices.Clone(args[7].([]string)),
			contextTokens:    slices.Clone(args[8].([]int32)),
			source:           args[9].(string),
			enableds:         slices.Clone(args[10].([]bool)),
			createdBy:        args[11].(pgtype.Text),
			priceSnapshots:   slices.Clone(args[12].([]string)),
			priceSources:     slices.Clone(args[13].([]string)),
		})
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "InsertAuditLog":
		db.singleAudits = append(db.singleAudits, recordedSingleAudit{
			id:           args[0].(string),
			tenantID:     args[1].(pgtype.Text),
			actorType:    args[2].(string),
			actorID:      args[3].(string),
			actorRole:    args[4].(string),
			action:       args[7].(string),
			resourceType: args[8].(string),
			resourceID:   args[9].(string),
			paramsDigest: slices.Clone(args[10].([]byte)),
			result:       args[11].(string),
		})
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "InsertAuditLogsBatch":
		db.batchAudits = append(db.batchAudits, recordedBatchAudit{
			ids:           slices.Clone(args[0].([]string)),
			tenantIDs:     slices.Clone(args[1].([]string)),
			actorTypes:    slices.Clone(args[2].([]string)),
			actorIDs:      slices.Clone(args[3].([]string)),
			actorRoles:    slices.Clone(args[4].([]string)),
			actions:       slices.Clone(args[7].([]string)),
			resourceTypes: slices.Clone(args[8].([]string)),
			resourceIDs:   slices.Clone(args[9].([]string)),
			paramsDigests: slices.Clone(args[10].([]string)),
			results:       slices.Clone(args[11].([]string)),
		})
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "InsertModelVirtualKeyEvent":
		db.singleVKEvents++
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case "InsertModelVirtualKeyEventsBatch":
		if db.vkEventBatchErr != nil {
			return pgconn.CommandTag{}, db.vkEventBatchErr
		}
		db.vkEventBatches = append(db.vkEventBatches, recordedVKEventBatch{
			ids:           slices.Clone(args[0].([]string)),
			tenantID:      args[1].(string),
			virtualKeyIDs: slices.Clone(args[2].([]string)),
			action:        args[3].(string),
			actorID:       args[4].(pgtype.Text),
			reason:        args[5].(string),
			createdAt:     args[6].(pgtype.Timestamptz),
		})
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q", name)
	}
}

func (db *capture10WHDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	name := catalogSQLName(query)
	db.ops = append(db.ops, name)
	switch name {
	case "ListModelCatalogEntriesForSync":
		return &structRows[sqlc.ListModelCatalogEntriesForSyncRow]{rows: slices.Clone(db.syncEntries), idx: -1}, nil
	case "AutoDisableModelCatalogEntriesBatch":
		if db.disableBatchErr != nil {
			return nil, db.disableBatchErr
		}
		return &perf3StringRows{rows: slices.Clone(db.disableReturn), idx: -1}, nil
	case "RevokeModelVirtualKeysFor":
		return &catalogStringRows{rows: slices.Clone(db.revokedKeys), idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected Query %q", name)
	}
}

func (db *capture10WHDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := catalogSQLName(query)
	db.ops = append(db.ops, name)
	switch name {
	case "GetTenantModelGatewayPluginState":
		row := sqlc.GetTenantModelGatewayPluginStateRow{
			ID:                  "mgp_opengent",
			PluginKey:           domain.GatewayPluginOpenGent,
			PlatformStatus:      domain.GatewayPluginAllowed,
			TenantDefaultStatus: domain.GatewayPluginEnabled,
			TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case "CreateModelGatewayProvider":
		p := db.provider
		p.ID = args[0].(string)
		p.TenantID = args[1].(string)
		return funcRow{scan: func(dest ...any) error { return scanProviderRow(p, dest...) }}
	case "GetModelGatewayProviderForUpdate":
		p := db.provider
		return funcRow{scan: func(dest ...any) error { return scanProviderRow(p, dest...) }}
	case "RecordModelGatewayProviderSync":
		p := db.provider
		p.LastSyncedAt = args[0].(pgtype.Timestamptz)
		p.LastSyncResult = args[1].(string)
		if raw, ok := args[2].([]byte); ok {
			p.LastSyncModels = raw
		}
		return funcRow{scan: func(dest ...any) error { return scanProviderRow(p, dest...) }}
	case "CreateModelCatalogEntry":
		db.singleCatalogCalls++
		e := sqlc.ModelCatalogEntry{
			ID:              args[0].(string),
			TenantID:        args[1].(string),
			ProviderID:      args[2].(string),
			BackendModel:    args[3].(string),
			BackendRouteRef: args[4].(string),
			ModelSlug:       args[5].(string),
			DisplayName:     args[6].(string),
			Protocols:       args[7].([]string),
			ContextTokens:   args[8].(pgtype.Int4),
			Source:          args[9].(string),
			Enabled:         args[10].(bool),
			CreatedBy:       args[11].(pgtype.Text),
			PriceSource:     args[13].(string),
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(e, dest...) }}
	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q", name)}
	}
}

type capture10WHTx struct {
	pgx.Tx
	db *capture10WHDB
}

func (t *capture10WHTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

func (t *capture10WHTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *capture10WHTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

type capture10WHStore struct {
	db *capture10WHDB
}

func (s *capture10WHStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *capture10WHStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *capture10WHStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *capture10WHStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &capture10WHTx{db: s.db})
}

func TestCreateProviderInlineModelsBatchingAndParity(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	ctx := perf10WHAdminCtx()
	baseURL := "https://api.openai.com/v1"
	provName := "OpenAI Batch"
	baseProv := sqlc.ModelGatewayProvider{
		TenantID:         "tnt_bench",
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		Name:             provName,
		UpstreamProvider: domain.UpstreamOpenAI,
		UpstreamBaseUrl:  baseURL,
		Status:           domain.GatewayStatusActive,
		ModelSync:        domain.ModelSyncOff,
		CreatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
		UpdatedAt:        pgtype.Timestamptz{Time: now, Valid: true},
	}

	t.Run("zero inline models emits no catalog query", func(t *testing.T) {
		db := &capture10WHDB{provider: baseProv}
		svc := NewModelGatewayService(&capture10WHStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil)
		_, err := svc.CreateProvider(ctx, GatewayProviderInput{
			PluginKey:        domain.GatewayPluginOpenGent,
			UpstreamProvider: domain.UpstreamOpenAI,
			Name:             &provName,
			UpstreamBaseURL:  &baseURL,
		})
		if err != nil {
			t.Fatalf("CreateProvider: %v", err)
		}
		if db.singleCatalogCalls != 0 || len(db.catalogBatches) != 0 || len(db.batchAudits) != 0 || len(db.singleAudits) != 1 {
			t.Fatalf("unexpected counts singleCat=%d batchCat=%d batchAud=%d singleAud=%d", db.singleCatalogCalls, len(db.catalogBatches), len(db.batchAudits), len(db.singleAudits))
		}
	})

	t.Run("single inline model uses single insert and single audit", func(t *testing.T) {
		db := &capture10WHDB{provider: baseProv}
		svc := NewModelGatewayService(&capture10WHStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil)
		slug := "custom-one"
		_, err := svc.CreateProvider(ctx, GatewayProviderInput{
			PluginKey:        domain.GatewayPluginOpenGent,
			UpstreamProvider: domain.UpstreamOpenAI,
			Name:             &provName,
			UpstreamBaseURL:  &baseURL,
			Models:           []CatalogEntryInput{{BackendModel: "custom-one", ModelSlug: &slug}},
		})
		if err != nil {
			t.Fatalf("CreateProvider: %v", err)
		}
		if db.singleCatalogCalls != 1 || len(db.catalogBatches) != 0 || len(db.batchAudits) != 0 || len(db.singleAudits) != 2 {
			t.Fatalf("unexpected counts singleCat=%d batchCat=%d batchAud=%d singleAud=%d", db.singleCatalogCalls, len(db.catalogBatches), len(db.batchAudits), len(db.singleAudits))
		}
		if db.singleAudits[0].action != "createModelCatalogEntry" || db.singleAudits[1].action != "createModelGatewayProvider" {
			t.Fatalf("audit actions = [%s, %s]", db.singleAudits[0].action, db.singleAudits[1].action)
		}
	})

	t.Run("multiple inline models batch into 1 catalog insert and 1 audit batch", func(t *testing.T) {
		db := &capture10WHDB{provider: baseProv}
		svc := NewModelGatewayService(&capture10WHStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil)
		f := false
		tok200k := int64(200000)
		protosMulti := []string{domain.GatewayProtocolChat, domain.GatewayProtocolResponses, domain.GatewayProtocolGemini}
		protosAnthropic := []string{domain.GatewayProtocolAnthropic}
		slug1, disp1 := "custom-m1", "Custom M1"
		slug2, disp2 := "custom-m2", "Custom M2"
		slug3 := "custom-m3"
		price := &domain.ModelPrice{Currency: "USD", InputPerMTok: "2.5", OutputPerMTok: "10.0"}
		created, err := svc.CreateProvider(ctx, GatewayProviderInput{
			PluginKey:        domain.GatewayPluginOpenGent,
			UpstreamProvider: domain.UpstreamOpenAI,
			Name:             &provName,
			UpstreamBaseURL:  &baseURL,
			Models: []CatalogEntryInput{
				{BackendModel: "custom-m1", ModelSlug: &slug1, DisplayName: &disp1, Protocols: &protosMulti, ContextTokens: &tok200k, Price: price},
				{BackendModel: "custom-m2", ModelSlug: &slug2, DisplayName: &disp2, Protocols: &protosAnthropic, Enabled: &f},
				{BackendModel: "custom-m3", ModelSlug: &slug3},
			},
		})
		if err != nil {
			t.Fatalf("CreateProvider: %v", err)
		}
		if db.singleCatalogCalls != 0 || len(db.catalogBatches) != 1 || len(db.batchAudits) != 1 || len(db.singleAudits) != 1 {
			t.Fatalf("unexpected counts singleCat=%d batchCat=%d batchAud=%d singleAud=%d", db.singleCatalogCalls, len(db.catalogBatches), len(db.batchAudits), len(db.singleAudits))
		}
		cb := db.catalogBatches[0]
		if cb.tenantID != "tnt_bench" || cb.providerID != created.ID || cb.source != "manual" || cb.createdBy.String != "usr_bench_admin" {
			t.Fatalf("unexpected batch header: %+v", cb)
		}
		if !slices.Equal(cb.backendModels, []string{"custom-m1", "custom-m2", "custom-m3"}) {
			t.Fatalf("backendModels = %v", cb.backendModels)
		}
		if !slices.Equal(cb.protocolsCSV, []string{"chat,gemini,responses", "anthropic", "chat"}) {
			t.Fatalf("protocolsCSV = %v", cb.protocolsCSV)
		}
		if !slices.Equal(cb.contextTokens, []int32{200000, 0, 0}) {
			t.Fatalf("contextTokens = %v", cb.contextTokens)
		}
		if !slices.Equal(cb.enableds, []bool{true, false, true}) {
			t.Fatalf("enableds = %v", cb.enableds)
		}
		if cb.priceSnapshots[0] == "" || cb.priceSnapshots[1] != "" || cb.priceSnapshots[2] != "" {
			t.Fatalf("priceSnapshots = %v", cb.priceSnapshots)
		}
		if !slices.Equal(cb.priceSources, []string{domain.PriceSourceManual, domain.PriceSourceManual, domain.PriceSourceManual}) {
			t.Fatalf("priceSources = %v", cb.priceSources)
		}

		ba := db.batchAudits[0]
		if len(ba.ids) != 3 {
			t.Fatalf("audit batch len = %d, want 3", len(ba.ids))
		}
		for i := range 3 {
			if ba.actions[i] != "createModelCatalogEntry" || ba.resourceTypes[i] != "model_catalog_entry" || ba.resourceIDs[i] != cb.ids[i] {
				t.Fatalf("audit[%d] mismatch: action=%q rt=%q rid=%q want rid=%q", i, ba.actions[i], ba.resourceTypes[i], ba.resourceIDs[i], cb.ids[i])
			}
			var p map[string]any
			if err := json.Unmarshal([]byte(ba.paramsDigests[i]), &p); err != nil {
				t.Fatalf("audit[%d] invalid JSON: %v", i, err)
			}
			if p["provider_id"] != created.ID || p["backend_model"] != cb.backendModels[i] || p["enabled"] != cb.enableds[i] {
				t.Fatalf("audit[%d] params = %v", i, p)
			}
			if _, hasPrice := p["price"]; hasPrice {
				t.Fatalf("inline model create audit must not include price key: %v", p)
			}
		}
	})

	t.Run("unique conflict error maps to CodeConflict without audit batch", func(t *testing.T) {
		db := &capture10WHDB{
			provider:        baseProv,
			catalogBatchErr: &pgconn.PgError{Code: "23505", ConstraintName: "model_catalog_entries_unique"},
		}
		svc := NewModelGatewayService(&capture10WHStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil)
		s1, s2 := "m-1", "m-2"
		_, err := svc.CreateProvider(ctx, GatewayProviderInput{
			PluginKey:        domain.GatewayPluginOpenGent,
			UpstreamProvider: domain.UpstreamOpenAI,
			Name:             &provName,
			UpstreamBaseURL:  &baseURL,
			Models: []CatalogEntryInput{
				{BackendModel: "m-1", ModelSlug: &s1},
				{BackendModel: "m-2", ModelSlug: &s2},
			},
		})
		if errCode(err) != errs.CodeConflict {
			t.Fatalf("err = %v, want CodeConflict", err)
		}
		if len(db.batchAudits) != 0 || len(db.singleAudits) != 0 {
			t.Fatalf("expected 0 audits after conflict, got batch=%d single=%d", len(db.batchAudits), len(db.singleAudits))
		}
	})
}

func TestSyncProviderAutoDisableBatchOrderAndAuditParity(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	ctx := perf10WHAdminCtx()
	scope := store.Scope{TenantID: "tnt_bench"}
	baseProv := sqlc.ModelGatewayProvider{
		ID:                 "mgw_sync",
		TenantID:           "tnt_bench",
		PluginKey:          domain.GatewayPluginOpenGent,
		ProviderKind:       domain.GatewayKindNative,
		Name:               "Sync Prov",
		Status:             domain.GatewayStatusActive,
		FetchModels:        true,
		ModelSync:          domain.ModelSyncOn,
		AutoDisableMissing: true,
		CreatedAt:          pgtype.Timestamptz{Time: now, Valid: true},
		UpdatedAt:          pgtype.Timestamptz{Time: now, Valid: true},
	}

	t.Run("zero disabled skips batch update and records single sync audit", func(t *testing.T) {
		db := &capture10WHDB{
			provider: baseProv,
			syncEntries: []sqlc.ListModelCatalogEntriesForSyncRow{
				{ID: "mce_keep", BackendModel: "keep-model", ModelSlug: "keep-model", Enabled: true},
			},
		}
		clk := clocktest.New(now)
		svc := NewModelGatewayService(&capture10WHStore{db: db}, audit.NewRecorder(clk), nil).
			WithConnectionTester(&perf10WHSyncTester{res: gateway.ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{{ID: "keep-model"}}}}).
			WithModelSync(nil, clk, DefaultModelSyncInterval, nil)
		out, err := svc.syncProvider(ctx, "tnt_bench", "mgw_sync", scope, true)
		if err != nil {
			t.Fatalf("syncProvider: %v", err)
		}
		if out.Disabled == nil || len(out.Disabled) != 0 {
			t.Fatalf("expected non-nil empty Disabled, got %#v", out.Disabled)
		}
		if slices.Contains(db.ops, "AutoDisableModelCatalogEntriesBatch") {
			t.Fatalf("unexpected batch disable op: %v", db.ops)
		}
		if len(db.singleAudits) != 1 || len(db.batchAudits) != 0 || db.singleAudits[0].action != "syncModelGatewayProviderModels" {
			t.Fatalf("unexpected audits single=%d batch=%d", len(db.singleAudits), len(db.batchAudits))
		}
	})

	t.Run("shuffled RETURNING rows preserve plan order, skip already disabled, and mix system+user actors on manual sync", func(t *testing.T) {
		db := &capture10WHDB{
			provider: baseProv,
			syncEntries: []sqlc.ListModelCatalogEntriesForSyncRow{
				{ID: "mce_keep", BackendModel: "keep-model", ModelSlug: "keep-model", Enabled: true},
				{ID: "mce_1", BackendModel: "miss-1", ModelSlug: "slug-1", Enabled: true},
				{ID: "mce_2", BackendModel: "miss-2", ModelSlug: "slug-2", Enabled: true},
				{ID: "mce_3", BackendModel: "miss-3", ModelSlug: "slug-3", Enabled: true},
				{ID: "mce_4", BackendModel: "miss-4", ModelSlug: "slug-4", Enabled: true},
			},
			disableReturn: []perf3StringRow{
				{a: "mce_4", b: "miss-4", c: "slug-4"},
				{a: "mce_1", b: "miss-1", c: "slug-1"},
				{a: "mce_3", b: "miss-3", c: "slug-3"},
			},
		}
		clk := clocktest.New(now)
		svc := NewModelGatewayService(&capture10WHStore{db: db}, audit.NewRecorder(clk), nil).
			WithConnectionTester(&perf10WHSyncTester{res: gateway.ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{{ID: "keep-model"}}}}).
			WithModelSync(nil, clk, DefaultModelSyncInterval, nil)
		out, err := svc.syncProvider(ctx, "tnt_bench", "mgw_sync", scope, false)
		if err != nil {
			t.Fatalf("syncProvider: %v", err)
		}
		wantDisabled := []SyncDisabledEntry{
			{ID: "mce_1", BackendModel: "miss-1", ModelSlug: "slug-1"},
			{ID: "mce_3", BackendModel: "miss-3", ModelSlug: "slug-3"},
			{ID: "mce_4", BackendModel: "miss-4", ModelSlug: "slug-4"},
		}
		if !reflect.DeepEqual(out.Disabled, wantDisabled) {
			t.Fatalf("Disabled = %+v, want %+v", out.Disabled, wantDisabled)
		}
		if len(db.batchAudits) != 1 || len(db.singleAudits) != 0 {
			t.Fatalf("expected 1 batch audit and 0 single audits, got batch=%d single=%d", len(db.batchAudits), len(db.singleAudits))
		}
		ba := db.batchAudits[0]
		if len(ba.actions) != 4 {
			t.Fatalf("batch audit len = %d, want 4", len(ba.actions))
		}
		for i, want := range wantDisabled {
			if ba.actions[i] != "autoDisableModelCatalogEntry" || ba.resourceTypes[i] != "model_catalog_entry" || ba.resourceIDs[i] != want.ID {
				t.Fatalf("audit[%d] = (%s,%s,%s)", i, ba.actions[i], ba.resourceTypes[i], ba.resourceIDs[i])
			}
			if ba.actorTypes[i] != audit.ActorSystem || ba.actorIDs[i] != modelSyncActor || ba.tenantIDs[i] != "tnt_bench" {
				t.Fatalf("audit[%d] actor = (%s,%s,%s)", i, ba.actorTypes[i], ba.actorIDs[i], ba.tenantIDs[i])
			}
		}
		if ba.actions[3] != "syncModelGatewayProviderModels" || ba.actorTypes[3] != audit.ActorUser || ba.actorIDs[3] != "usr_bench_admin" {
			t.Fatalf("summary audit = action=%q actor=(%s,%s)", ba.actions[3], ba.actorTypes[3], ba.actorIDs[3])
		}
		var summaryParams map[string]any
		if err := json.Unmarshal([]byte(ba.paramsDigests[3]), &summaryParams); err != nil {
			t.Fatalf("summary params invalid JSON: %v", err)
		}
		if summaryParams["disabled"] != float64(3) || summaryParams["trigger"] != "manual" {
			t.Fatalf("summary params = %v", summaryParams)
		}
	})

	t.Run("batch disable DB error aborts without audit", func(t *testing.T) {
		boom := errors.New("db lock timeout")
		db := &capture10WHDB{
			provider: baseProv,
			syncEntries: []sqlc.ListModelCatalogEntriesForSyncRow{
				{ID: "mce_keep", BackendModel: "keep-model", ModelSlug: "keep-model", Enabled: true},
				{ID: "mce_1", BackendModel: "miss-1", ModelSlug: "slug-1", Enabled: true},
			},
			disableBatchErr: boom,
		}
		clk := clocktest.New(now)
		svc := NewModelGatewayService(&capture10WHStore{db: db}, audit.NewRecorder(clk), nil).
			WithConnectionTester(&perf10WHSyncTester{res: gateway.ModelDiscoveryResult{Models: []modelgateway.UpstreamModel{{ID: "keep-model"}}}}).
			WithModelSync(nil, clk, DefaultModelSyncInterval, nil)
		if _, err := svc.syncProvider(ctx, "tnt_bench", "mgw_sync", scope, true); !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if len(db.batchAudits) != 0 || len(db.singleAudits) != 0 {
			t.Fatalf("expected 0 audits on error, got batch=%d single=%d", len(db.batchAudits), len(db.singleAudits))
		}
	})
}

func TestRevokeModelVirtualKeysForBatchBoundaries(t *testing.T) {
	ctx := context.Background()

	t.Run("empty revoked slice skips event insert", func(t *testing.T) {
		db := &capture10WHDB{revokedKeys: nil}
		n, err := RevokeModelVirtualKeysFor(ctx, sqlc.New(db), "tnt_1", "prj_1", "usr_1", domain.VirtualKeyRevokedProjectRemoval, "usr_admin")
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if n != 0 || db.singleVKEvents != 0 || len(db.vkEventBatches) != 0 || len(db.ops) != 1 {
			t.Fatalf("n=%d single=%d batches=%d ops=%v", n, db.singleVKEvents, len(db.vkEventBatches), db.ops)
		}
	})

	t.Run("N=1 and N=100 use single batch event insert with exact order and fields", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			n       int
			actorID string
		}{
			{name: "single_with_actor", n: 1, actorID: "usr_admin"},
			{name: "hundred_system_actor", n: 100, actorID: ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				keys := make([]string, tc.n)
				for i := range tc.n {
					keys[i] = fmt.Sprintf("mvk_%04d", i)
				}
				db := &capture10WHDB{revokedKeys: keys}
				n, err := RevokeModelVirtualKeysFor(ctx, sqlc.New(db), "tnt_1", "prj_1", "", domain.VirtualKeyRevokedProjectArchive, tc.actorID)
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if n != tc.n || db.singleVKEvents != 0 || len(db.vkEventBatches) != 1 || len(db.ops) != 2 {
					t.Fatalf("n=%d single=%d batches=%d ops=%v", n, db.singleVKEvents, len(db.vkEventBatches), db.ops)
				}
				b := db.vkEventBatches[0]
				if b.tenantID != "tnt_1" || b.action != "revoke" || b.reason != domain.VirtualKeyRevokedProjectArchive {
					t.Fatalf("batch header = %+v", b)
				}
				if b.actorID.Valid != (tc.actorID != "") || b.actorID.String != tc.actorID {
					t.Fatalf("actorID = %+v, want %q", b.actorID, tc.actorID)
				}
				if b.createdAt.Valid {
					t.Fatalf("expected unset createdAt so DB defaults to now(), got %+v", b.createdAt)
				}
				if !slices.Equal(b.virtualKeyIDs, keys) {
					t.Fatalf("virtualKeyIDs order mismatch")
				}
				seen := make(map[string]bool, tc.n)
				for _, id := range b.ids {
					if !ids.Valid(ids.ModelVirtualKeyEvent, id) || seen[id] {
						t.Fatalf("invalid or duplicate event id %q", id)
					}
					seen[id] = true
				}
			})
		}
	})

	t.Run("batch insert error is wrapped", func(t *testing.T) {
		boom := errors.New("insert failed")
		db := &capture10WHDB{revokedKeys: []string{"mvk_1", "mvk_2"}, vkEventBatchErr: boom}
		n, err := RevokeModelVirtualKeysFor(ctx, sqlc.New(db), "tnt_1", "", "usr_1", domain.VirtualKeyRevokedMemberDisabled, "usr_admin")
		if n != 0 || !errors.Is(err, boom) || !strings.Contains(err.Error(), "record model virtual key event") {
			t.Fatalf("got n=%d err=%v", n, err)
		}
	})
}

func TestGroupVersionsByAgentParityAndIsolation(t *testing.T) {
	if got := groupVersionsByAgent(nil); got != nil {
		t.Fatalf("nil input = %v, want nil", got)
	}
	if got := groupVersionsByAgent([]sqlc.AgentVersion{}); got != nil {
		t.Fatalf("empty input = %v, want nil", got)
	}

	versions := []sqlc.AgentVersion{
		{ID: "v1", AgentID: "agt_a", Version: "1.0.0"},
		{ID: "v2", AgentID: "agt_b", Version: "2.0.0"},
		{ID: "v3", AgentID: "agt_a", Version: "1.2.0"},
		{ID: "v4", AgentID: "agt_c", Version: "3.0.0"},
		{ID: "v5", AgentID: "agt_b", Version: "2.1.0"},
		{ID: "v6", AgentID: "agt_a", Version: "1.1.0"},
	}
	orig := slices.Clone(versions)
	grouped := groupVersionsByAgent(versions)

	for _, aid := range []string{"agt_a", "agt_b", "agt_c", "agt_missing"} {
		want := versionsForAgent(versions, aid)
		got := grouped[aid]
		if (got == nil) != (want == nil) || !reflect.DeepEqual(got, want) {
			t.Fatalf("agent %s: got=%#v want=%#v", aid, got, want)
		}
	}

	aSlice := grouped["agt_a"]
	bBefore := slices.Clone(grouped["agt_b"])
	cBefore := slices.Clone(grouped["agt_c"])
	_ = append(aSlice, sqlc.AgentVersion{ID: "extra", AgentID: "agt_a", Version: "9.9.9"})
	if !reflect.DeepEqual(grouped["agt_b"], bBefore) || !reflect.DeepEqual(grouped["agt_c"], cBefore) {
		t.Fatalf("append on agt_a corrupted sibling slices: b=%v c=%v", grouped["agt_b"], grouped["agt_c"])
	}
	aSlice[0].Version = "mutated"
	if !reflect.DeepEqual(versions, orig) {
		t.Fatalf("mutating grouped element mutated caller input slice")
	}

	catFallback := agentDeliveryCatalog{versions: versions}
	if !reflect.DeepEqual(catFallback.agentVersions("agt_a"), versionsForAgent(versions, "agt_a")) {
		t.Fatalf("agentDeliveryCatalog fallback mismatch")
	}
}

func oracleIntersectAllowedProjects(a, b []string) ([]string, bool) {
	if len(a) == 0 {
		out := slices.Clone(b)
		slices.Sort(out)
		return slices.Compact(out), false
	}
	if len(b) == 0 {
		out := slices.Clone(a)
		slices.Sort(out)
		return slices.Compact(out), false
	}
	var out []string
	for _, id := range a {
		if slices.Contains(b, id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	slices.Sort(out)
	return slices.Compact(out), false
}

func oracleProjectScopesOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, id := range a {
		if slices.Contains(b, id) {
			return true
		}
	}
	return false
}

func TestIntersectAllowedProjectsAndOverlapBoundaryMatrix(t *testing.T) {
	sorted8A := makeProjectIDs("p", 8)
	sorted8B := []string{"p_00004", "p_00005", "p_00006", "p_00007", "p_00008", "p_00009", "p_00010", "p_00011"}
	sorted9A := makeProjectIDs("p", 9)
	sorted9B := append(slices.Clone(sorted8B), "p_00012")
	sortedDupA := []string{"p_00001", "p_00001", "p_00002", "p_00003", "p_00003", "p_00005", "p_00006", "p_00007", "p_00008"}
	sortedDupB := []string{"p_00001", "p_00003", "p_00003", "p_00004", "p_00005", "p_00005", "p_00008", "p_00009", "p_00010"}
	largeSortedA := makeProjectIDs("p", 120)
	largeSortedB := make([]string, 120)
	for i := range 120 {
		largeSortedB[i] = fmt.Sprintf("p_%05d", i+60)
	}
	largeUnsortedA := reverseStrings(largeSortedA)
	largeUnsortedB := append(reverseStrings(largeSortedB), "p_00060", "p_00119")
	largeDisjointA := makeProjectIDs("a", 100)
	largeDisjointB := reverseStrings(makeProjectIDs("b", 100))

	cases := []struct {
		name string
		a, b []string
	}{
		{"nil_nil", nil, nil},
		{"nil_empty", nil, []string{}},
		{"empty_nil", []string{}, nil},
		{"empty_empty", []string{}, []string{}},
		{"nil_unsorted_dups", nil, []string{"p2", "p1", "p2"}},
		{"unsorted_dups_nil", []string{"p2", "p1", "p2"}, nil},
		{"empty_unsorted", []string{}, []string{"p3", "p1"}},
		{"single_match", []string{"p1"}, []string{"p1"}},
		{"single_disjoint", []string{"p1"}, []string{"p2"}},
		{"single_vs_large_match", []string{"p_00099"}, largeUnsortedA},
		{"single_vs_large_disjoint", []string{"missing"}, largeUnsortedA},
		{"large_vs_single_match", largeUnsortedA, []string{"p_00000"}},
		{"small_unsorted_dups_both", []string{"p3", "p1", "p2", "p1"}, []string{"p2", "p4", "p2", "p1"}},
		{"small_disjoint", []string{"p3", "p1"}, []string{"p4", "p2"}},
		{"boundary_8x8_sorted", sorted8A, sorted8B},
		{"boundary_8x8_unsorted", reverseStrings(sorted8A), reverseStrings(sorted8B)},
		{"boundary_8x9_sorted", sorted8A, sorted9B},
		{"boundary_9x8_unsorted", reverseStrings(sorted9A), reverseStrings(sorted8B)},
		{"boundary_9x9_sorted_dups", sortedDupA, sortedDupB},
		{"boundary_9x9_unsorted_dups", reverseStrings(sortedDupA), reverseStrings(sortedDupB)},
		{"large_sorted_partial", largeSortedA, largeSortedB},
		{"large_sorted_all_match", largeSortedA, slices.Clone(largeSortedA)},
		{"large_sorted_disjoint", makeProjectIDs("a", 100), makeProjectIDs("b", 100)},
		{"large_unsorted_dups_partial", largeUnsortedA, largeUnsortedB},
		{"large_unsorted_disjoint", largeDisjointA, largeDisjointB},
		{"asymmetric_small_large_unsorted", []string{"p_00100", "p_00005", "p_00005", "x"}, largeUnsortedA},
		{"asymmetric_large_small_unsorted", largeUnsortedA, []string{"p_00100", "p_00005", "p_00005", "x"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			aSnap := slices.Clone(tc.a)
			bSnap := slices.Clone(tc.b)

			gotOut, gotConflict := intersectAllowedProjects(tc.a, tc.b)
			wantOut, wantConflict := oracleIntersectAllowedProjects(tc.a, tc.b)
			if gotConflict != wantConflict || (gotOut == nil) != (wantOut == nil) || !slices.Equal(gotOut, wantOut) {
				t.Fatalf("intersectAllowedProjects = (%#v, %v), want (%#v, %v)", gotOut, gotConflict, wantOut, wantConflict)
			}
			if !slices.Equal(tc.a, aSnap) || !slices.Equal(tc.b, bSnap) {
				t.Fatalf("intersectAllowedProjects mutated input slices")
			}

			if len(tc.a) > 0 && len(tc.b) > 0 {
				revOut, revConflict := intersectAllowedProjects(tc.b, tc.a)
				if revConflict != gotConflict || !slices.Equal(revOut, gotOut) {
					t.Fatalf("asymmetric intersectAllowedProjects: fwd=(%v,%v) rev=(%v,%v)", gotOut, gotConflict, revOut, revConflict)
				}
			}

			gotOverlap := projectScopesOverlap(tc.a, tc.b)
			wantOverlap := oracleProjectScopesOverlap(tc.a, tc.b)
			if gotOverlap != wantOverlap {
				t.Fatalf("projectScopesOverlap = %v, want %v", gotOverlap, wantOverlap)
			}
			if projectScopesOverlap(tc.b, tc.a) != gotOverlap {
				t.Fatalf("asymmetric projectScopesOverlap")
			}
			if !slices.Equal(tc.a, aSnap) || !slices.Equal(tc.b, bSnap) {
				t.Fatalf("projectScopesOverlap mutated input slices")
			}
		})
	}
}
