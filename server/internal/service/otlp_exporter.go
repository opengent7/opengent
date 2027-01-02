package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

const (
	otlpTestRatePerMin = 10
	otlpTestRateWindow = time.Minute
)

type OTLPExporterService struct {
	store        Store
	audit        *audit.Recorder
	box          *secret.Box
	httpClient   *http.Client
	logger       *slog.Logger
	onInvalidate func(tenantID string)

	testMu   sync.Mutex
	testHits map[string][]time.Time
}

func NewOTLPExporterService(s Store, rec *audit.Recorder, box *secret.Box, logger *slog.Logger) *OTLPExporterService {
	return &OTLPExporterService{
		store:    s,
		audit:    rec,
		box:      box,
		logger:   logger,
		testHits: make(map[string][]time.Time),
	}
}

func (s *OTLPExporterService) SetInvalidateHook(fn func(tenantID string)) {
	s.onInvalidate = fn
}

func (s *OTLPExporterService) invalidateTenant(tenantID string) {
	if s.onInvalidate != nil && tenantID != "" {
		s.onInvalidate(tenantID)
	}
}

func (s *OTLPExporterService) allowTest(tenantID string, now time.Time) bool {
	s.testMu.Lock()
	defer s.testMu.Unlock()
	if s.testHits == nil {
		s.testHits = make(map[string][]time.Time)
	}
	cutoff := now.Add(-otlpTestRateWindow)
	prev := s.testHits[tenantID]
	kept := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= otlpTestRatePerMin {
		s.testHits[tenantID] = kept
		return false
	}
	s.testHits[tenantID] = append(kept, now)
	return true
}

var (
	_ telemetry.TenantTargetLoader      = (*OTLPExporterService)(nil)
	_ telemetry.BatchTenantTargetLoader = (*OTLPExporterService)(nil)
)

func otlpExporterHeadersPurpose(tenantID, exporterID string) string {
	return fmt.Sprintf("tenant_otlp_exporter:%s:%s", tenantID, exporterID)
}

type TenantOTLPExporterView struct {
	ID            string
	Name          string
	Endpoint      string
	Protocol      string
	Enabled       bool
	HeaderNames   []string
	ExportTraces  bool
	ExportMetrics bool
	IncludeBodies bool
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type TenantOTLPExporterInput struct {
	Name          *string
	Endpoint      *string
	Enabled       *bool
	Headers       *map[string]string
	ExportTraces  *bool
	ExportMetrics *bool
	IncludeBodies *bool
}

type TenantOTLPExporterTestResult struct {
	OK         bool
	StatusCode int
	ErrorClass string
	LatencyMS  int64
}

func otlpExporterView(r sqlc.TenantOtlpExporter) TenantOTLPExporterView {
	return otlpExporterListView(sqlc.ListTenantOTLPExportersRow{
		ID:            r.ID,
		TenantID:      r.TenantID,
		Name:          r.Name,
		Endpoint:      r.Endpoint,
		Protocol:      r.Protocol,
		Enabled:       r.Enabled,
		HeadersMeta:   r.HeadersMeta,
		ExportTraces:  r.ExportTraces,
		ExportMetrics: r.ExportMetrics,
		IncludeBodies: r.IncludeBodies,
		CreatedBy:     r.CreatedBy,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	})
}

func otlpExporterListView(r sqlc.ListTenantOTLPExportersRow) TenantOTLPExporterView {
	var names []string
	_ = json.Unmarshal(r.HeadersMeta, &names)
	if names == nil {
		names = []string{}
	}
	return TenantOTLPExporterView{
		ID:            r.ID,
		Name:          r.Name,
		Endpoint:      r.Endpoint,
		Protocol:      r.Protocol,
		Enabled:       r.Enabled,
		HeaderNames:   names,
		ExportTraces:  r.ExportTraces,
		ExportMetrics: r.ExportMetrics,
		IncludeBodies: r.IncludeBodies,
		CreatedBy:     r.CreatedBy,
		CreatedAt:     r.CreatedAt.Time.UTC(),
		UpdatedAt:     r.UpdatedAt.Time.UTC(),
	}
}

func (s *OTLPExporterService) requireAdmin(ctx context.Context) (store.Scope, authz.Principal, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return store.Scope{}, authz.Principal{}, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return store.Scope{}, authz.Principal{}, err
	}
	return store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, p, nil
}

func (s *OTLPExporterService) List(ctx context.Context) ([]TenantOTLPExporterView, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	tenantID := sc.TenantID
	var rows []sqlc.ListTenantOTLPExportersRow
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: sc.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, err := q.ListTenantOTLPExporters(ctx, tenantID)
		if err != nil {
			return err
		}
		rows = got
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list tenant otlp exporters: %w", err)
	}
	out := make([]TenantOTLPExporterView, 0, len(rows))
	for _, r := range rows {
		out = append(out, otlpExporterListView(r))
	}
	return out, nil
}

func (s *OTLPExporterService) Get(ctx context.Context, id string) (TenantOTLPExporterView, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return TenantOTLPExporterView{}, err
	}
	params := sqlc.GetTenantOTLPExporterParams{TenantID: sc.TenantID, ID: id}
	var row sqlc.TenantOtlpExporter
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: sc.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
		r, err := q.GetTenantOTLPExporter(ctx, params)
		if err != nil {
			return err
		}
		row = r
		return nil
	})
	if err != nil {
		return TenantOTLPExporterView{}, fmt.Errorf("get tenant otlp exporter: %w", notFoundOr(err, "otlp exporter"))
	}
	return otlpExporterView(row), nil
}

func (s *OTLPExporterService) Create(ctx context.Context, in TenantOTLPExporterInput) (TenantOTLPExporterView, error) {
	sc, p, err := s.requireAdmin(ctx)
	if err != nil {
		return TenantOTLPExporterView{}, err
	}
	name, err := domain.ValidateOTLPExporterName(deref(in.Name))
	if err != nil {
		return TenantOTLPExporterView{}, invalidArgument("name", err)
	}
	endpoint, err := domain.ValidateTenantOTLPEndpoint(deref(in.Endpoint))
	if err != nil {
		return TenantOTLPExporterView{}, invalidArgument("endpoint", err)
	}
	var headersIn map[string]string
	if in.Headers != nil {
		headersIn = *in.Headers
	}
	cleanHeaders, headerNames, err := domain.ValidateOTLPHeaders(headersIn)
	if err != nil {
		return TenantOTLPExporterView{}, invalidArgument("headers", err)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	exportTraces := true
	if in.ExportTraces != nil {
		exportTraces = *in.ExportTraces
	}
	exportMetrics := true
	if in.ExportMetrics != nil {
		exportMetrics = *in.ExportMetrics
	}
	includeBodies := false
	if in.IncludeBodies != nil {
		includeBodies = *in.IncludeBodies
	}

	id := ids.New(ids.OTLPExporter)
	var headersEnc []byte
	if len(cleanHeaders) > 0 {
		raw, merr := json.Marshal(cleanHeaders)
		if merr != nil {
			return TenantOTLPExporterView{}, merr
		}
		headersEnc, err = s.box.Seal(raw, otlpExporterHeadersPurpose(sc.TenantID, id))
		clear(raw)
		if err != nil {
			return TenantOTLPExporterView{}, fmt.Errorf("seal otlp headers: %w", err)
		}
	}
	metaJSON, err := json.Marshal(headerNames)
	if err != nil {
		return TenantOTLPExporterView{}, err
	}

	var out TenantOTLPExporterView
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		if includeBodies {
			plat, perr := modelGatewaySettings(ctx, q)
			if perr != nil {
				return perr
			}
			if !plat.AllowOTLPBodyExport || !plat.AllowBodyCapture {
				return errs.New(errs.CodeInvalidState, "OTLP body export requires platform allow_otlp_body_export and allow_body_capture switches enabled").
					WithDetails(map[string]any{"field": "include_bodies"})
			}
		}
		r, err := q.CreateTenantOTLPExporter(ctx, sqlc.CreateTenantOTLPExporterParams{
			ID:            id,
			TenantID:      sc.TenantID,
			Name:          name,
			Endpoint:      endpoint,
			Protocol:      domain.OTLPProtocolHTTPJSON,
			Enabled:       enabled,
			HeadersEnc:    headersEnc,
			HeadersMeta:   metaJSON,
			ExportTraces:  exportTraces,
			ExportMetrics: exportMetrics,
			IncludeBodies: includeBodies,
			CreatedBy:     p.UserID,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an OTLP exporter with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		out = otlpExporterView(r)
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "createTenantOtlpExporter",
			ResourceType: "otlp_exporter",
			ResourceID:   r.ID,
			Params:       map[string]any{"name": r.Name, "enabled": r.Enabled, "export_traces": r.ExportTraces, "export_metrics": r.ExportMetrics, "include_bodies": r.IncludeBodies},
		})
	})
	if err != nil {
		return TenantOTLPExporterView{}, fmt.Errorf("create tenant otlp exporter: %w", err)
	}
	s.invalidateTenant(sc.TenantID)
	return out, nil
}

func (s *OTLPExporterService) Update(ctx context.Context, id string, in TenantOTLPExporterInput) (TenantOTLPExporterView, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return TenantOTLPExporterView{}, err
	}
	var out TenantOTLPExporterView
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.GetTenantOTLPExporter(ctx, sqlc.GetTenantOTLPExporterParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "otlp exporter")
		}
		name := cur.Name
		if in.Name != nil {
			name, err = domain.ValidateOTLPExporterName(*in.Name)
			if err != nil {
				return invalidArgument("name", err)
			}
		}
		endpoint := cur.Endpoint
		if in.Endpoint != nil {
			endpoint, err = domain.ValidateTenantOTLPEndpoint(*in.Endpoint)
			if err != nil {
				return invalidArgument("endpoint", err)
			}
			if !sameRemoteOrigin(cur.Endpoint, endpoint) && in.Headers == nil && len(cur.HeadersEnc) > 0 {
				return errs.New(errs.CodeConflict, "changing the OTLP exporter endpoint origin requires replacing or clearing custom headers").
					WithDetails(map[string]any{"field": "headers"})
			}
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		exportTraces := cur.ExportTraces
		if in.ExportTraces != nil {
			exportTraces = *in.ExportTraces
		}
		exportMetrics := cur.ExportMetrics
		if in.ExportMetrics != nil {
			exportMetrics = *in.ExportMetrics
		}
		includeBodies := cur.IncludeBodies
		if in.IncludeBodies != nil {
			includeBodies = *in.IncludeBodies
		}
		if includeBodies && (enabled || !cur.IncludeBodies) {
			plat, perr := modelGatewaySettings(ctx, q)
			if perr != nil {
				return perr
			}
			if !plat.AllowOTLPBodyExport || !plat.AllowBodyCapture {
				return errs.New(errs.CodeInvalidState, "OTLP body export requires platform allow_otlp_body_export and allow_body_capture switches enabled").
					WithDetails(map[string]any{"field": "include_bodies"})
			}
		}
		headersEnc := cur.HeadersEnc
		headersMeta := cur.HeadersMeta
		if in.Headers != nil {
			cleanHeaders, headerNames, verr := domain.ValidateOTLPHeaders(*in.Headers)
			if verr != nil {
				return invalidArgument("headers", verr)
			}
			headersMeta, err = json.Marshal(headerNames)
			if err != nil {
				return err
			}
			if len(cleanHeaders) == 0 {
				headersEnc = nil
			} else {
				raw, merr := json.Marshal(cleanHeaders)
				if merr != nil {
					return merr
				}
				headersEnc, err = s.box.Seal(raw, otlpExporterHeadersPurpose(sc.TenantID, cur.ID))
				clear(raw)
				if err != nil {
					return fmt.Errorf("seal otlp headers: %w", err)
				}
			}
		}
		r, err := q.UpdateTenantOTLPExporter(ctx, sqlc.UpdateTenantOTLPExporterParams{
			TenantID:      sc.TenantID,
			ID:            cur.ID,
			Name:          name,
			Endpoint:      endpoint,
			Enabled:       enabled,
			HeadersEnc:    headersEnc,
			HeadersMeta:   headersMeta,
			ExportTraces:  exportTraces,
			ExportMetrics: exportMetrics,
			IncludeBodies: includeBodies,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an OTLP exporter with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		out = otlpExporterView(r)
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "updateTenantOtlpExporter",
			ResourceType: "otlp_exporter",
			ResourceID:   r.ID,
			Params:       map[string]any{"name": r.Name, "enabled": r.Enabled, "export_traces": r.ExportTraces, "export_metrics": r.ExportMetrics, "include_bodies": r.IncludeBodies},
		})
	})
	if err != nil {
		return TenantOTLPExporterView{}, fmt.Errorf("update tenant otlp exporter: %w", err)
	}
	s.invalidateTenant(sc.TenantID)
	return out, nil
}

func (s *OTLPExporterService) Delete(ctx context.Context, id string) error {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return err
	}
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.GetTenantOTLPExporter(ctx, sqlc.GetTenantOTLPExporterParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "otlp exporter")
		}
		if _, err := q.DeleteTenantOTLPExporter(ctx, sqlc.DeleteTenantOTLPExporterParams{TenantID: sc.TenantID, ID: cur.ID}); err != nil {
			return err
		}
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "deleteTenantOtlpExporter",
			ResourceType: "otlp_exporter",
			ResourceID:   cur.ID,
			Params:       map[string]any{"name": cur.Name},
		})
	})
	if err == nil {
		s.invalidateTenant(sc.TenantID)
	}
	return err
}

func (s *OTLPExporterService) Test(ctx context.Context, id string) (TenantOTLPExporterTestResult, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return TenantOTLPExporterTestResult{}, err
	}
	if !s.allowTest(sc.TenantID, time.Now().UTC()) {
		return TenantOTLPExporterTestResult{}, errs.New(errs.CodeRateLimited, "too many OTLP exporter test requests; please wait a moment")
	}
	var (
		row     sqlc.TenantOtlpExporter
		headers map[string]string
	)
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		var err error
		row, err = q.GetTenantOTLPExporter(ctx, sqlc.GetTenantOTLPExporterParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "otlp exporter")
		}
		if len(row.HeadersEnc) > 0 {
			plain, derr := s.box.Open(row.HeadersEnc, otlpExporterHeadersPurpose(sc.TenantID, row.ID))
			if derr != nil {
				return fmt.Errorf("decrypt otlp headers %s: %w", row.ID, derr)
			}
			defer clear(plain)
			return json.Unmarshal(plain, &headers)
		}
		return nil
	})
	if err != nil {
		return TenantOTLPExporterTestResult{}, fmt.Errorf("test tenant otlp exporter: %w", err)
	}

	start := time.Now()
	code, errClass, probeErr := telemetry.ProbeOTLP(ctx, s.httpClient, row.Endpoint, headers)
	latencyMS := time.Since(start).Milliseconds()

	if s.audit != nil {
		if err := s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "testTenantOtlpExporter",
				ResourceType: "otlp_exporter",
				ResourceID:   row.ID,
				Params:       map[string]any{"ok": probeErr == nil, "status_code": code, "error_class": errClass, "latency_ms": latencyMS},
			})
		}); err != nil {
			return TenantOTLPExporterTestResult{}, fmt.Errorf("audit test tenant otlp exporter: %w", err)
		}
	}
	return TenantOTLPExporterTestResult{
		OK:         probeErr == nil,
		StatusCode: code,
		ErrorClass: errClass,
		LatencyMS:  latencyMS,
	}, nil
}

func (s *OTLPExporterService) decryptOTLPHeaders(ctx context.Context, tenantID, exporterID string, headersEnc []byte) (map[string]string, bool) {
	if len(headersEnc) == 0 {
		return nil, true
	}
	if s.box == nil {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "skip tenant otlp exporter due to decrypt error", "tenant_id", tenantID, "exporter_id", exporterID)
		}
		return nil, false
	}
	plain, derr := s.box.Open(headersEnc, otlpExporterHeadersPurpose(tenantID, exporterID))
	if derr != nil {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "skip tenant otlp exporter due to decrypt error", "tenant_id", tenantID, "exporter_id", exporterID)
		}
		return nil, false
	}
	defer clear(plain)
	var headers map[string]string
	_ = json.Unmarshal(plain, &headers)
	return headers, true
}

func (s *OTLPExporterService) LoadTenantOTLPTargets(ctx context.Context, tenantID string) ([]telemetry.Target, error) {
	var (
		rows        []sqlc.TenantOtlpExporter
		rawSettings []byte
		hasSettings bool
		rawPolicy   []byte
		hasPolicy   bool
	)
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			got, err := q.ListEnabledTenantOTLPExporters(ctx, tenantID)
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetModelGatewaySettings(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			rawSettings = raw
			hasSettings = true
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			rawPolicy = raw
			hasPolicy = true
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}

	platAllowBodies := false
	if hasSettings {
		plat, perr := domain.ParseModelGatewaySettings(rawSettings)
		platAllowBodies = perr == nil && plat.AllowOTLPBodyExport && plat.AllowBodyCapture
	}
	allowBodies := false
	if platAllowBodies && hasPolicy {
		pol, serr := domain.ParseSecurityPolicy(rawPolicy)
		allowBodies = serr == nil && pol.ModelGatewayBodyCapture
	}

	out := make([]telemetry.Target, 0, len(rows))
	for _, r := range rows {
		headers, ok := s.decryptOTLPHeaders(ctx, tenantID, r.ID, r.HeadersEnc)
		if !ok {
			continue
		}
		out = append(out, telemetry.Target{
			ID:            r.ID,
			Endpoint:      r.Endpoint,
			ServiceName:   "opengent-gateway",
			Headers:       headers,
			ExportTraces:  r.ExportTraces,
			ExportMetrics: r.ExportMetrics,
			IncludeBodies: r.IncludeBodies && allowBodies,
		})
	}
	return out, nil
}

func (s *OTLPExporterService) LoadTenantsOTLPTargets(ctx context.Context, tenantIDs []string) (map[string][]telemetry.Target, error) {
	uniqueTenantIDs := dedupe(tenantIDs)
	if len(uniqueTenantIDs) == 0 {
		return map[string][]telemetry.Target{}, nil
	}

	var (
		rows        []sqlc.ListEnabledTenantOTLPExportersByTenantsRow
		rawSettings []byte
		hasSettings bool
	)
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			got, err := q.ListEnabledTenantOTLPExportersByTenants(ctx, uniqueTenantIDs)
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
		func(q *sqlc.Queries) error {
			raw, err := q.GetModelGatewaySettings(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			rawSettings = raw
			hasSettings = true
			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	out := make(map[string][]telemetry.Target, len(uniqueTenantIDs))
	for _, tid := range uniqueTenantIDs {
		out[tid] = nil
	}
	if len(rows) == 0 {
		return out, nil
	}

	platAllowBodies := false
	if hasSettings {
		plat, perr := domain.ParseModelGatewaySettings(rawSettings)
		platAllowBodies = perr == nil && plat.AllowOTLPBodyExport && plat.AllowBodyCapture
	}

	var tenantBodyAllowed map[string]bool
	if platAllowBodies {
		tenantBodyAllowed = make(map[string]bool, len(uniqueTenantIDs))
	}

	for _, r := range rows {
		if _, requested := out[r.TenantID]; !requested {
			continue
		}
		allowBodies := false
		if r.IncludeBodies && platAllowBodies {
			allowed, cached := tenantBodyAllowed[r.TenantID]
			if !cached {
				if len(r.TenantSecurityPolicy) > 0 {
					pol, serr := domain.ParseSecurityPolicy(r.TenantSecurityPolicy)
					allowed = serr == nil && pol.ModelGatewayBodyCapture
				}
				tenantBodyAllowed[r.TenantID] = allowed
			}
			allowBodies = allowed
		}
		headers, ok := s.decryptOTLPHeaders(ctx, r.TenantID, r.ID, r.HeadersEnc)
		if !ok {
			continue
		}
		out[r.TenantID] = append(out[r.TenantID], telemetry.Target{
			ID:            r.ID,
			Endpoint:      r.Endpoint,
			ServiceName:   "opengent-gateway",
			Headers:       headers,
			ExportTraces:  r.ExportTraces,
			ExportMetrics: r.ExportMetrics,
			IncludeBodies: r.IncludeBodies && allowBodies,
		})
	}
	return out, nil
}
