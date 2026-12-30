package service

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func projectCustomImageBuildRow(b sqlc.CustomImageBuild) sqlc.ListCustomImageBuildsPageRow {
	return sqlc.ListCustomImageBuildsPageRow{
		ID: b.ID, ProjectID: b.ProjectID, CustomImageID: b.CustomImageID, Revision: b.Revision,
		RuntimeVersionID: b.RuntimeVersionID, BaseImageRef: b.BaseImageRef, Platform: b.Platform, Trigger: b.Trigger,
		Status: b.Status, ErrorCode: b.ErrorCode, Error: b.Error, ImageRef: b.ImageRef, ImageTag: b.ImageTag,
		AddedBytes: b.AddedBytes, ScanStatus: b.ScanStatus, ScanSummary: b.ScanSummary, ScanDbVersion: b.ScanDbVersion,
		ScanWaiver: b.ScanWaiver, ScannedAt: b.ScannedAt, VerificationStatus: b.VerificationStatus,
		VerificationID: b.VerificationID, SourceBuildID: b.SourceBuildID, StrippedFiles: b.StrippedFiles,
		LogBytes: b.LogBytes, LogTruncated: b.LogTruncated, BuildSeconds: b.BuildSeconds,
		StartedAt: b.StartedAt, FinishedAt: b.FinishedAt, CreatedBy: b.CreatedBy,
		CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
	}
}

func projectModelGatewayProviderRow(p sqlc.ModelGatewayProvider) sqlc.ListModelGatewayProvidersRow {
	return sqlc.ListModelGatewayProvidersRow{
		ID: p.ID, PluginKey: p.PluginKey, PluginVersion: p.PluginVersion, ProviderKind: p.ProviderKind, Name: p.Name,
		Conversion: p.Conversion, UpstreamProvider: p.UpstreamProvider, UpstreamBaseUrl: p.UpstreamBaseUrl, UpstreamConfig: p.UpstreamConfig,
		BaseApi: p.BaseApi, ChatBaseUrl: p.ChatBaseUrl, ResponsesBaseUrl: p.ResponsesBaseUrl,
		AnthropicBaseUrl: p.AnthropicBaseUrl, GeminiBaseUrl: p.GeminiBaseUrl, ModelsUrl: p.ModelsUrl,
		AuthHeader: p.AuthHeader, FetchModels: p.FetchModels, BackendVersion: p.BackendVersion,
		InferenceBaseUrl: p.InferenceBaseUrl, InferenceSecretID: p.InferenceSecretID,
		ManagementBaseUrl: p.ManagementBaseUrl, ManagementSecretID: p.ManagementSecretID,
		ExternalScopeRef: p.ExternalScopeRef, Status: p.Status, AllowedProjectIds: p.AllowedProjectIds,
		ModelSync: p.ModelSync, AutoDisableMissing: p.AutoDisableMissing, DisableOnEmptyList: p.DisableOnEmptyList,
		NotifyEmail: p.NotifyEmail, LastSyncedAt: p.LastSyncedAt, LastSyncResult: p.LastSyncResult,
		EffortRounding: p.EffortRounding, PriceRate: p.PriceRate, CountFree: p.CountFree,
		UseFirst: p.UseFirst, NoStandIn: p.NoStandIn,
		ManagementScope: p.ManagementScope, ManagementIdentity: p.ManagementIdentity,
		ManagementResult: p.ManagementResult, ManagementCheckedAt: p.ManagementCheckedAt,
		DedicatedAttestedBy: p.DedicatedAttestedBy, DedicatedAttestedAt: p.DedicatedAttestedAt,
		ReconcileQuotaPerUnit: p.ReconcileQuotaPerUnit, ReconcileScope: p.ReconcileScope,
		RotationDeleteOriginalKey: p.RotationDeleteOriginalKey, SingleUpstreamAccount: p.SingleUpstreamAccount,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

type fakeStructRow[T any] struct {
	item T
}

func (r fakeStructRow[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.item)
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

type fakeProjectionDB struct {
	images    map[string]sqlc.CustomImage
	builds    []sqlc.CustomImageBuild
	providers []sqlc.ModelGatewayProvider
	secrets   map[string]string
	channels  []sqlc.AlertChannel
	exporters []sqlc.TenantOtlpExporter
}

func (d *fakeProjectionDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (d *fakeProjectionDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "-- name: ListProjectRolesOfUser"):
		return fakeEmptyRows{}, nil
	case strings.Contains(sql, "-- name: ListCustomImageBuildsPage"):
		limit := int(args[4].(int32))
		rows := make([]sqlc.ListCustomImageBuildsPageRow, 0, min(limit, len(d.builds)))
		for i := 0; i < len(d.builds) && i < limit; i++ {
			rows = append(rows, projectCustomImageBuildRow(d.builds[i]))
		}
		return &t3StructRows[sqlc.ListCustomImageBuildsPageRow]{rows: rows}, nil
	case strings.Contains(sql, "-- name: ListModelGatewayProviders"):
		limit := int(args[3].(int32))
		rows := make([]sqlc.ListModelGatewayProvidersRow, 0, min(limit, len(d.providers)))
		for i := 0; i < len(d.providers) && i < limit; i++ {
			rows = append(rows, projectModelGatewayProviderRow(d.providers[i]))
		}
		return &t3StructRows[sqlc.ListModelGatewayProvidersRow]{rows: rows}, nil
	case strings.Contains(sql, "-- name: ListModelGatewaySecretLast4ByIDs"):
		ids := args[1].([]string)
		rows := make([]sqlc.ListModelGatewaySecretLast4ByIDsRow, 0, len(ids))
		for _, id := range ids {
			if l4, ok := d.secrets[id]; ok {
				rows = append(rows, sqlc.ListModelGatewaySecretLast4ByIDsRow{ID: id, Last4: l4})
			}
		}
		return &t3StructRows[sqlc.ListModelGatewaySecretLast4ByIDsRow]{rows: rows}, nil
	case strings.Contains(sql, "-- name: ListAlertChannels "):
		tenantID := args[0].(string)
		rows := make([]sqlc.ListAlertChannelsRow, 0, len(d.channels))
		for _, ch := range d.channels {
			if ch.TenantID == tenantID {
				rows = append(rows, projectAlertChannelRow(ch))
			}
		}
		return &t3StructRows[sqlc.ListAlertChannelsRow]{rows: rows}, nil
	case strings.Contains(sql, "-- name: ListTenantOTLPExporters "):
		tenantID := args[0].(string)
		rows := make([]sqlc.ListTenantOTLPExportersRow, 0, len(d.exporters))
		for _, ex := range d.exporters {
			if ex.TenantID == tenantID {
				rows = append(rows, projectOTLPExporterRow(ex))
			}
		}
		return &t3StructRows[sqlc.ListTenantOTLPExportersRow]{rows: rows}, nil
	}
	return fakeEmptyRows{}, nil
}

func (d *fakeProjectionDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "-- name: GetCustomImage "):
		img, ok := d.images[args[1].(string)]
		if !ok {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeStructRow[sqlc.CustomImage]{item: img}
	case strings.Contains(sql, "-- name: GetCustomImageBuild "):
		id := args[1].(string)
		for _, b := range d.builds {
			if b.ID == id {
				return fakeStructRow[sqlc.CustomImageBuild]{item: b}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(sql, "-- name: GetModelGatewayProvider "):
		id := args[1].(string)
		for _, p := range d.providers {
			if p.ID == id {
				return fakeStructRow[sqlc.ModelGatewayProvider]{item: p}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(sql, "-- name: GetModelGatewaySecretLast4 "):
		id := args[1].(string)
		l4, ok := d.secrets[id]
		if !ok {
			return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
		}
		return fakeSingleRow{scanFn: func(dest ...any) error {
			*dest[0].(*string) = l4
			return nil
		}}
	case strings.Contains(sql, "-- name: GetAlertChannel "):
		tenantID, id := args[0].(string), args[1].(string)
		for _, ch := range d.channels {
			if ch.TenantID == tenantID && ch.ID == id {
				return fakeStructRow[sqlc.AlertChannel]{item: ch}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	case strings.Contains(sql, "-- name: GetTenantOTLPExporter "):
		tenantID, id := args[0].(string), args[1].(string)
		for _, ex := range d.exporters {
			if ex.TenantID == tenantID && ex.ID == id {
				return fakeStructRow[sqlc.TenantOtlpExporter]{item: ex}
			}
		}
		return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
	}
	return fakeSingleRow{scanFn: func(...any) error { return pgx.ErrNoRows }}
}

func sampleRealisticCustomImageBuild(base time.Time, id string, findingsSize, layersSize int) sqlc.CustomImageBuild {
	scannedAt := base.Add(-2 * time.Minute)
	startedAt := base.Add(-5 * time.Minute)
	finishedAt := base.Add(-1 * time.Minute)
	waiverRaw, _ := json.Marshal(CustomImageScanWaiver{
		Reason: "accepted risk for base glibc patch",
		By:     "usr_sec_admin",
		At:     base.Add(-30 * time.Second),
	})
	return sqlc.CustomImageBuild{
		ID:                 id,
		TenantID:           "ten_1",
		ProjectID:          pgtype.Text{String: "prj_1", Valid: true},
		CustomImageID:      "img_1",
		Revision:           3,
		RuntimeVersionID:   "rv_2026_12",
		BaseImageRef:       "registry.example.com/opengent/runtime@sha256:1111",
		Platform:           "linux/amd64",
		Trigger:            domain.BuildTriggerManual,
		Status:             domain.BuildSucceeded,
		ErrorCode:          "",
		Error:              "",
		ImageRef:           "registry.example.com/custom/img_1@sha256:2222",
		Layers:             syntheticJSONPayload("layers", layersSize),
		AddedBytes:         128 * 1024 * 1024,
		ScanStatus:         "waived",
		ScanSummary:        []byte(`{"critical":0,"high":1,"medium":4,"low":12}`),
		ScanDbVersion:      "2026-12-26T00:00:00Z",
		ScanWaiver:         waiverRaw,
		VerificationStatus: "passed",
		VerificationID:     pgtype.Text{String: "ver_1", Valid: true},
		StrippedFiles:      []byte(`["/etc/shadow.bak","/root/.bash_history"]`),
		BuilderTargetID:    pgtype.Text{String: "tgt_builder_1", Valid: true},
		BuilderNodeID:      pgtype.Text{String: "nod_builder_1", Valid: true},
		LogBytes:           65536,
		LogTruncated:       true,
		StartedAt:          pgtype.Timestamptz{Time: startedAt, Valid: true},
		FinishedAt:         pgtype.Timestamptz{Time: finishedAt, Valid: true},
		CreatedBy:          pgtype.Text{String: "usr_admin", Valid: true},
		CreatedAt:          pgtype.Timestamptz{Time: base, Valid: true},
		UpdatedAt:          pgtype.Timestamptz{Time: base.Add(time.Minute), Valid: true},
		DeadlineAt:         pgtype.Timestamptz{Time: base.Add(30 * time.Minute), Valid: true},
		LastReportAt:       pgtype.Timestamptz{Time: finishedAt, Valid: true},
		BuildSeconds:       240,
		ImageRepository:    "registry.example.com/custom/img_1",
		ScanFindings:       syntheticJSONPayload("vulnerabilities", findingsSize),
		ScannedAt:          pgtype.Timestamptz{Time: scannedAt, Valid: true},
		SourceBuildID:      pgtype.Text{String: "bld_prev", Valid: true},
		ImageTag:           "r3-2026-12-amd64",
		VerificationExempt: false,
	}
}

func sampleRealisticModelGatewayProvider(base time.Time, id string, syncModelsSize int) sqlc.ModelGatewayProvider {
	syncedAt := base.Add(-15 * time.Minute)
	checkedAt := base.Add(-10 * time.Minute)
	attestedAt := base.Add(-2 * time.Hour)
	return sqlc.ModelGatewayProvider{
		ID:                              id,
		TenantID:                        "ten_1",
		PluginKey:                       "opengent",
		PluginVersion:                   "1.0.0",
		ProviderKind:                    domain.GatewayKindNative,
		Name:                            "Primary OpenAI",
		UpstreamProvider:                "openai",
		UpstreamBaseUrl:                 "https://api.openai.com/v1",
		BackendVersion:                  "v1",
		InferenceBaseUrl:                "https://api.openai.com/v1",
		InferenceSecretID:               pgtype.Text{String: "sec_inf_1", Valid: true},
		ManagementBaseUrl:               "https://mgmt.openai.example.com",
		ManagementSecretID:              pgtype.Text{String: "sec_mgmt_1", Valid: true},
		ExternalScopeRef:                "org_123",
		Status:                          "active",
		AllowedProjectIds:               []string{"prj_1", "prj_2"},
		CreatedBy:                       pgtype.Text{String: "usr_admin", Valid: true},
		CreatedAt:                       pgtype.Timestamptz{Time: base, Valid: true},
		UpdatedAt:                       pgtype.Timestamptz{Time: base.Add(time.Minute), Valid: true},
		Conversion:                      "auto",
		ModelSync:                       "on",
		AutoDisableMissing:              true,
		LastSyncedAt:                    pgtype.Timestamptz{Time: syncedAt, Valid: true},
		LastSyncResult:                  "ok",
		LastSyncModels:                  syntheticJSONPayload("models", syncModelsSize),
		LastSyncModelsAt:                pgtype.Timestamptz{Time: syncedAt, Valid: true},
		LastSyncTruncated:               false,
		DisableOnEmptyList:              true,
		NotifyEmail:                     true,
		EffortRounding:                  "nearest",
		ManagementScope:                 "dedicated",
		ManagementIdentity:              "admin@example.com",
		ManagementCheckedAt:             pgtype.Timestamptz{Time: checkedAt, Valid: true},
		ManagementResult:                "ok",
		DedicatedAttestedBy:             pgtype.Text{String: "usr_sec_admin", Valid: true},
		DedicatedAttestedAt:             pgtype.Timestamptz{Time: attestedAt, Valid: true},
		ManagementBackendKey:            "backend-key-internal",
		InferenceHostKey:                pgtype.Text{String: "api.openai.com:443", Valid: true},
		ManagementHostKey:               pgtype.Text{String: "mgmt.openai.example.com:443", Valid: true},
		ManagementGrants:                []string{"read:usage", "read:models"},
		ReconcileQuotaPerUnit:           true,
		ReconcileScope:                  "tenant",
		RotationDeleteOriginalKey:       true,
		SingleUpstreamAccount:           true,
		BackendCostsSyncedAt:            pgtype.Timestamptz{Time: syncedAt, Valid: true},
		BaseApi:                         "openai-responses",
		ChatBaseUrl:                     "https://api.openai.com/v1/chat/completions",
		ResponsesBaseUrl:                "https://api.openai.com/v1/responses",
		AnthropicBaseUrl:                "https://api.anthropic.com/v1/messages",
		ModelsUrl:                       "https://api.openai.com/v1/models",
		AuthHeader:                      "authorization",
		FetchModels:                     true,
		PriceRate:                       pgtype.Numeric{Int: big.NewInt(125), Exp: -2, Valid: true},
		CountFree:                       true,
		UpstreamConfig:                  []byte(`{"region":"us-east-1","project":"proj-demo"}`),
		GeminiBaseUrl:                   "https://generativelanguage.googleapis.com/v1beta",
		UseFirst:                        true,
		NoStandIn:                       true,
		BackendCostsAttemptedAt:         pgtype.Timestamptz{Time: syncedAt, Valid: true},
		BackendCostsNextAttemptAt:       pgtype.Timestamptz{Time: base.Add(time.Hour), Valid: true},
		BackendCostsConsecutiveFailures: 2,
	}
}

func syntheticJSONPayload(key string, targetBytes int) []byte {
	prefix := []byte(`{"` + key + `":"`)
	suffix := []byte(`"}`)
	padLen := max(0, targetBytes-len(prefix)-len(suffix))
	buf := make([]byte, 0, len(prefix)+padLen+len(suffix))
	buf = append(buf, prefix...)
	buf = append(buf, bytes.Repeat([]byte("a"), padLen)...)
	buf = append(buf, suffix...)
	return buf
}

func TestCustomImageListBuildsParityWithGetBuild(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	fullBuild := sampleRealisticCustomImageBuild(now, "bld_full", 100*1024, 8*1024)
	minimalBuild := sqlc.CustomImageBuild{
		ID:                 "bld_minimal",
		TenantID:           "ten_1",
		CustomImageID:      "img_1",
		Revision:           1,
		RuntimeVersionID:   "rv_2026_12",
		BaseImageRef:       "registry.example.com/opengent/runtime@sha256:0000",
		Platform:           "linux/arm64",
		Trigger:            domain.BuildTriggerRevision,
		Status:             domain.BuildQueued,
		ScanStatus:         "pending",
		ScanSummary:        []byte(`{}`),
		VerificationStatus: "pending",
		StrippedFiles:      []byte(`[]`),
		CreatedAt:          pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
		UpdatedAt:          pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
		ScanFindings:       syntheticJSONPayload("vulnerabilities", 100*1024),
		Layers:             syntheticJSONPayload("layers", 4*1024),
	}

	db := &fakeProjectionDB{
		images: map[string]sqlc.CustomImage{
			"img_1": {
				ID:        "img_1",
				TenantID:  "ten_1",
				Key:       "dev-python",
				Name:      "Dev Python",
				Status:    domain.CustomImageActive,
				CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
				UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true},
			},
		},
		builds: []sqlc.CustomImageBuild{fullBuild, minimalBuild},
	}
	svc := NewCustomImageService(&fakeDBStore{db: db}, audit.NewRecorder(clocktest.New(now)), true)
	ctx := t3HumanCtx("usr_admin", false, "ten_1", "tenant_admin")

	page, err := svc.ListBuilds(ctx, "img_1", 10, "")
	if err != nil {
		t.Fatalf("ListBuilds error: %v", err)
	}
	if len(page.Items) != 2 || page.NextPageToken != "" {
		t.Fatalf("ListBuilds got %d items (next=%q), want 2 items and empty token", len(page.Items), page.NextPageToken)
	}

	for i, b := range db.builds {
		gotGet, err := svc.GetBuild(ctx, b.ID)
		if err != nil {
			t.Fatalf("GetBuild(%s) error: %v", b.ID, err)
		}
		if !reflect.DeepEqual(page.Items[i], gotGet) {
			t.Errorf("ListBuilds item[%d] (%s) diverged from GetBuild:\nlist=%+v\nget =%+v", i, b.ID, page.Items[i], gotGet)
		}
	}

	if page.Items[0].Waiver == nil || page.Items[0].Waiver.By != "usr_sec_admin" {
		t.Errorf("expected scan_waiver to be preserved on ListBuilds, got %+v", page.Items[0].Waiver)
	}
	if len(page.Items[0].Stripped) != 2 {
		t.Errorf("expected stripped_files to be preserved on ListBuilds, got %v", page.Items[0].Stripped)
	}
	if page.Items[0].Summary["high"] != float64(1) {
		t.Errorf("expected scan_summary to be preserved on ListBuilds, got %v", page.Items[0].Summary)
	}

	paged, err := svc.ListBuilds(ctx, "img_1", 1, "")
	if err != nil {
		t.Fatalf("ListBuilds(pageSize=1) error: %v", err)
	}
	if len(paged.Items) != 1 || paged.Items[0].ID != fullBuild.ID || paged.NextPageToken == "" {
		t.Fatalf("ListBuilds(pageSize=1) = (len=%d, next=%q), want 1 item with NextPageToken", len(paged.Items), paged.NextPageToken)
	}
}

func TestModelGatewayListProvidersParityWithGetProvider(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	fullProvider := sampleRealisticModelGatewayProvider(now, "prv_full", 20*1024)
	minimalProvider := sqlc.ModelGatewayProvider{
		ID:               "prv_minimal",
		TenantID:         "ten_1",
		PluginKey:        "opengent",
		PluginVersion:    "1.0.0",
		ProviderKind:     domain.GatewayKindNative,
		Name:             "Minimal Provider",
		UpstreamProvider: "anthropic",
		Status:           "active",
		ModelSync:        "off",
		LastSyncModels:   syntheticJSONPayload("models", 20*1024),
		CreatedAt:        pgtype.Timestamptz{Time: now.Add(time.Minute), Valid: true},
		UpdatedAt:        pgtype.Timestamptz{Time: now.Add(time.Minute), Valid: true},
	}

	db := &fakeProjectionDB{
		providers: []sqlc.ModelGatewayProvider{fullProvider, minimalProvider},
		secrets: map[string]string{
			"sec_inf_1":  "9876",
			"sec_mgmt_1": "4321",
		},
	}
	svc := NewModelGatewayService(&fakeDBStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil)
	ctx := t3HumanCtx("usr_admin", false, "ten_1", "tenant_admin")

	page, err := svc.ListProviders(ctx, 10, "")
	if err != nil {
		t.Fatalf("ListProviders error: %v", err)
	}
	if len(page.Items) != 2 || page.NextPageToken != "" {
		t.Fatalf("ListProviders got %d items (next=%q), want 2 items and empty token", len(page.Items), page.NextPageToken)
	}

	for i, p := range db.providers {
		gotGet, err := svc.GetProvider(ctx, p.ID)
		if err != nil {
			t.Fatalf("GetProvider(%s) error: %v", p.ID, err)
		}
		if !reflect.DeepEqual(page.Items[i], gotGet) {
			t.Errorf("ListProviders item[%d] (%s) diverged from GetProvider:\nlist=%+v\nget =%+v", i, p.ID, page.Items[i], gotGet)
		}
	}

	if page.Items[0].InferenceKeyLast4 != "9876" || page.Items[0].ManagementKeyLast4 != "4321" {
		t.Errorf("expected secret last4s preserved, got inf=%q mgmt=%q", page.Items[0].InferenceKeyLast4, page.Items[0].ManagementKeyLast4)
	}
	if page.Items[0].LastSyncedAt == nil || page.Items[0].LastSyncResult != "ok" {
		t.Errorf("expected sync status/timestamp preserved, got at=%v result=%q", page.Items[0].LastSyncedAt, page.Items[0].LastSyncResult)
	}
	if page.Items[0].PriceRate != 1.25 {
		t.Errorf("expected price_rate=1.25 preserved, got %v", page.Items[0].PriceRate)
	}

	paged, err := svc.ListProviders(ctx, 1, "")
	if err != nil {
		t.Fatalf("ListProviders(pageSize=1) error: %v", err)
	}
	if len(paged.Items) != 1 || paged.Items[0].ID != fullProvider.ID || paged.NextPageToken == "" {
		t.Fatalf("ListProviders(pageSize=1) = (len=%d, next=%q), want 1 item with NextPageToken", len(paged.Items), paged.NextPageToken)
	}
}

type wireCloningRows[T any] struct {
	pgx.Rows
	rows []T
	idx  int
}

func (r *wireCloningRows[T]) Close()                                       {}
func (r *wireCloningRows[T]) Err() error                                   { return nil }
func (r *wireCloningRows[T]) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("") }
func (r *wireCloningRows[T]) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *wireCloningRows[T]) Values() ([]any, error)                       { return nil, nil }
func (r *wireCloningRows[T]) RawValues() [][]byte                          { return nil }
func (r *wireCloningRows[T]) Conn() *pgx.Conn                              { return nil }

func (r *wireCloningRows[T]) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *wireCloningRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.rows[r.idx-1])
	for i := range dest {
		fv := v.Field(i)
		if bs, ok := fv.Interface().([]byte); ok && len(bs) > 0 {
			*dest[i].(*[]byte) = slices.Clone(bs)
			continue
		}
		reflect.ValueOf(dest[i]).Elem().Set(fv)
	}
	return nil
}

func structPayloadBytes(v any) int {
	rv := reflect.ValueOf(v)
	total := 0
	for i := range rv.NumField() {
		f := rv.Field(i)
		switch val := f.Interface().(type) {
		case []byte:
			total += len(val)
		case string:
			total += len(val)
		case []string:
			for _, s := range val {
				total += len(s)
			}
		case pgtype.Text:
			if val.Valid {
				total += len(val.String)
			}
		case pgtype.Timestamptz:
			if val.Valid {
				total += 8
			}
		case int64:
			total += 8
		case int32:
			total += 4
		case bool:
			total++
		case pgtype.Numeric:
			if val.Valid {
				total += 8
			}
		}
	}
	return total
}

func BenchmarkListCustomImageBuildsScan(b *testing.B) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	const pageSize = 50
	wideRows := make([]sqlc.CustomImageBuild, pageSize)
	narrowRows := make([]sqlc.ListCustomImageBuildsPageRow, pageSize)
	for i := range pageSize {
		wideRows[i] = sampleRealisticCustomImageBuild(now.Add(time.Duration(i)*time.Second), "bld_bench", 100*1024, 8*1024)
		narrowRows[i] = projectCustomImageBuildRow(wideRows[i])
	}
	wideCols := reflect.TypeOf(sqlc.CustomImageBuild{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListCustomImageBuildsPageRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])

	b.Run("WideSelectStar_43cols_100KB_findings_8KB_layers", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.CustomImageBuild]{rows: wideRows}
			out := make([]CustomImageBuildView, 0, pageSize)
			for rows.Next() {
				var row sqlc.CustomImageBuild
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.ProjectID, &row.CustomImageID, &row.Revision,
					&row.RuntimeVersionID, &row.BaseImageRef, &row.Platform, &row.Trigger, &row.Status,
					&row.ErrorCode, &row.Error, &row.ImageRef, &row.Layers, &row.AddedBytes,
					&row.ScanStatus, &row.ScanSummary, &row.ScanDbVersion, &row.ScanWaiver,
					&row.VerificationStatus, &row.VerificationID, &row.StrippedFiles,
					&row.BuilderTargetID, &row.BuilderNodeID, &row.LogBytes, &row.LogTruncated,
					&row.StartedAt, &row.FinishedAt, &row.CreatedBy, &row.CreatedAt, &row.UpdatedAt,
					&row.UnreferencedSince, &row.DeadlineAt, &row.CancelRequestedAt, &row.LastReportAt,
					&row.BuildSeconds, &row.ImageRepository, &row.ScanFindings, &row.ScannedAt,
					&row.SourceBuildID, &row.ImageTag, &row.FailureNotifiedAt, &row.VerificationExempt,
				)
				v, err := imageBuildView(row)
				if err != nil {
					b.Fatal(err)
				}
				out = append(out, v)
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowProjection_31cols", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListCustomImageBuildsPageRow]{rows: narrowRows}
			out := make([]CustomImageBuildView, 0, pageSize)
			for rows.Next() {
				var row sqlc.ListCustomImageBuildsPageRow
				_ = rows.Scan(
					&row.ID, &row.ProjectID, &row.CustomImageID, &row.Revision, &row.RuntimeVersionID,
					&row.BaseImageRef, &row.Platform, &row.Trigger, &row.Status, &row.ErrorCode,
					&row.Error, &row.ImageRef, &row.ImageTag, &row.AddedBytes, &row.ScanStatus,
					&row.ScanSummary, &row.ScanDbVersion, &row.ScanWaiver, &row.ScannedAt,
					&row.VerificationStatus, &row.VerificationID, &row.SourceBuildID, &row.StrippedFiles,
					&row.LogBytes, &row.LogTruncated, &row.BuildSeconds, &row.StartedAt, &row.FinishedAt,
					&row.CreatedBy, &row.CreatedAt, &row.UpdatedAt,
				)
				v, err := imageBuildPageView(row)
				if err != nil {
					b.Fatal(err)
				}
				out = append(out, v)
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}

func BenchmarkListModelGatewayProvidersScan(b *testing.B) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	const pageSize = 50
	wideRows := make([]sqlc.ModelGatewayProvider, pageSize)
	narrowRows := make([]sqlc.ListModelGatewayProvidersRow, pageSize)
	for i := range pageSize {
		wideRows[i] = sampleRealisticModelGatewayProvider(now.Add(time.Duration(i)*time.Second), "prv_bench", 20*1024)
		narrowRows[i] = projectModelGatewayProviderRow(wideRows[i])
	}
	wideCols := reflect.TypeOf(sqlc.ModelGatewayProvider{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListModelGatewayProvidersRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])

	b.Run("WideSelectStar_61cols_20KB_sync_models", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ModelGatewayProvider]{rows: wideRows}
			out := make([]*GatewayProvider, 0, pageSize)
			for rows.Next() {
				var row sqlc.ModelGatewayProvider
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.PluginKey, &row.PluginVersion, &row.ProviderKind,
					&row.Name, &row.UpstreamProvider, &row.UpstreamBaseUrl, &row.BackendVersion,
					&row.InferenceBaseUrl, &row.InferenceSecretID, &row.ManagementBaseUrl, &row.ManagementSecretID,
					&row.ExternalScopeRef, &row.Status, &row.AllowedProjectIds, &row.CreatedBy,
					&row.CreatedAt, &row.UpdatedAt, &row.Conversion, &row.ModelSync, &row.AutoDisableMissing,
					&row.LastSyncedAt, &row.LastSyncResult, &row.LastSyncModels, &row.LastSyncModelsAt,
					&row.LastSyncTruncated, &row.DisableOnEmptyList, &row.NotifyEmail, &row.EffortRounding,
					&row.ManagementScope, &row.ManagementIdentity, &row.ManagementCheckedAt, &row.ManagementResult,
					&row.DedicatedAttestedBy, &row.DedicatedAttestedAt, &row.ManagementBackendKey,
					&row.InferenceHostKey, &row.ManagementHostKey, &row.ManagementGrants,
					&row.ReconcileQuotaPerUnit, &row.ReconcileScope, &row.RotationDeleteOriginalKey,
					&row.SingleUpstreamAccount, &row.BackendCostsSyncedAt, &row.BaseApi, &row.ChatBaseUrl,
					&row.ResponsesBaseUrl, &row.AnthropicBaseUrl, &row.ModelsUrl, &row.AuthHeader,
					&row.FetchModels, &row.PriceRate, &row.CountFree, &row.UpstreamConfig, &row.GeminiBaseUrl,
					&row.UseFirst, &row.NoStandIn, &row.BackendCostsAttemptedAt, &row.BackendCostsNextAttemptAt,
					&row.BackendCostsConsecutiveFailures,
				)
				out = append(out, newGatewayProvider(row, "9876", "4321"))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowProjection_48cols", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListModelGatewayProvidersRow]{rows: narrowRows}
			out := make([]*GatewayProvider, 0, pageSize)
			for rows.Next() {
				var row sqlc.ListModelGatewayProvidersRow
				_ = rows.Scan(
					&row.ID, &row.PluginKey, &row.PluginVersion, &row.ProviderKind, &row.Name, &row.Conversion,
					&row.UpstreamProvider, &row.UpstreamBaseUrl, &row.UpstreamConfig,
					&row.BaseApi, &row.ChatBaseUrl, &row.ResponsesBaseUrl, &row.AnthropicBaseUrl, &row.GeminiBaseUrl,
					&row.ModelsUrl, &row.AuthHeader, &row.FetchModels, &row.BackendVersion,
					&row.InferenceBaseUrl, &row.InferenceSecretID, &row.ManagementBaseUrl, &row.ManagementSecretID,
					&row.ExternalScopeRef, &row.Status, &row.AllowedProjectIds,
					&row.ModelSync, &row.AutoDisableMissing, &row.DisableOnEmptyList, &row.NotifyEmail,
					&row.LastSyncedAt, &row.LastSyncResult, &row.EffortRounding,
					&row.PriceRate, &row.CountFree, &row.UseFirst, &row.NoStandIn,
					&row.ManagementScope, &row.ManagementIdentity, &row.ManagementResult, &row.ManagementCheckedAt,
					&row.DedicatedAttestedBy, &row.DedicatedAttestedAt,
					&row.ReconcileQuotaPerUnit, &row.ReconcileScope, &row.RotationDeleteOriginalKey, &row.SingleUpstreamAccount,
					&row.CreatedAt, &row.UpdatedAt,
				)
				out = append(out, newGatewayProvider(gatewayProviderFromListRow(row), "9876", "4321"))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}

func projectAlertChannelRow(ch sqlc.AlertChannel) sqlc.ListAlertChannelsRow {
	return sqlc.ListAlertChannelsRow{
		ID:          ch.ID,
		TenantID:    ch.TenantID,
		Name:        ch.Name,
		ChannelType: ch.ChannelType,
		Enabled:     ch.Enabled,
		Events:      ch.Events,
		ConfigMeta:  ch.ConfigMeta,
		CreatedBy:   ch.CreatedBy,
		CreatedAt:   ch.CreatedAt,
		UpdatedAt:   ch.UpdatedAt,
	}
}

func projectOTLPExporterRow(ex sqlc.TenantOtlpExporter) sqlc.ListTenantOTLPExportersRow {
	return sqlc.ListTenantOTLPExportersRow{
		ID:            ex.ID,
		TenantID:      ex.TenantID,
		Name:          ex.Name,
		Endpoint:      ex.Endpoint,
		Protocol:      ex.Protocol,
		Enabled:       ex.Enabled,
		HeadersMeta:   ex.HeadersMeta,
		ExportTraces:  ex.ExportTraces,
		ExportMetrics: ex.ExportMetrics,
		IncludeBodies: ex.IncludeBodies,
		CreatedBy:     ex.CreatedBy,
		CreatedAt:     ex.CreatedAt,
		UpdatedAt:     ex.UpdatedAt,
	}
}

func sampleRealisticK8sCredential(base time.Time, targetID string, credEncSize, checkResultSize int) sqlc.TargetK8sCredential {
	return sqlc.TargetK8sCredential{
		TargetID:      targetID,
		TenantID:      "ten_1",
		Kind:          "kubeconfig",
		ApiServer:     "https://k8s.prod.internal:6443",
		TokenLast4:    "abcd",
		Insecure:      false,
		CredentialEnc: bytes.Repeat([]byte("k"), credEncSize),
		CheckResult:   syntheticJSONPayload("diagnostics", checkResultSize),
		CheckedAt:     pgtype.Timestamptz{Time: base.Add(-time.Minute), Valid: true},
		CreatedBy:     pgtype.Text{String: "usr_admin", Valid: true},
		CreatedAt:     pgtype.Timestamptz{Time: base, Valid: true},
		UpdatedAt:     pgtype.Timestamptz{Time: base.Add(time.Minute), Valid: true},
		Healthy:       true,
	}
}

func sampleRealisticAlertChannel(base time.Time, id string, configEncSize int) sqlc.AlertChannel {
	metaRaw, _ := json.Marshal(domain.AlertChannelMeta{
		URLHost:     "hooks.alerts.example.com",
		HasSecret:   true,
		HeaderNames: []string{"X-Webhook-Token", "X-Org-ID"},
		Recipients:  []string{"ops@example.com", "sec@example.com"},
	})
	return sqlc.AlertChannel{
		ID:          id,
		TenantID:    "ten_1",
		Name:        "Production Pager Webhook",
		ChannelType: "webhook",
		Enabled:     true,
		Events:      []string{"instance.oom", "target.offline", "budget.exceeded"},
		ConfigEnc:   bytes.Repeat([]byte("c"), configEncSize),
		ConfigMeta:  metaRaw,
		CreatedBy:   "usr_admin",
		CreatedAt:   pgtype.Timestamptz{Time: base, Valid: true},
		UpdatedAt:   pgtype.Timestamptz{Time: base.Add(time.Minute), Valid: true},
	}
}

func sampleRealisticOTLPExporter(base time.Time, id string, headersEncSize int) sqlc.TenantOtlpExporter {
	metaRaw, _ := json.Marshal([]string{"Authorization", "X-Tenant-Key"})
	return sqlc.TenantOtlpExporter{
		ID:            id,
		TenantID:      "ten_1",
		Name:          "Primary OTLP Collector",
		Endpoint:      "https://otlp.observability.example.com/v1/traces",
		Protocol:      "http/protobuf",
		Enabled:       true,
		HeadersEnc:    bytes.Repeat([]byte("h"), headersEncSize),
		HeadersMeta:   metaRaw,
		ExportTraces:  true,
		ExportMetrics: true,
		IncludeBodies: false,
		CreatedBy:     "usr_admin",
		CreatedAt:     pgtype.Timestamptz{Time: base, Valid: true},
		UpdatedAt:     pgtype.Timestamptz{Time: base.Add(time.Minute), Valid: true},
	}
}

func TestAlertChannelsListParityWithGetChannel(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	fullCh := sampleRealisticAlertChannel(now, "alc_full", 4*1024)
	minimalCh := sqlc.AlertChannel{
		ID:          "alc_minimal",
		TenantID:    "ten_1",
		Name:        "Minimal Email",
		ChannelType: "email",
		Enabled:     false,
		ConfigEnc:   bytes.Repeat([]byte("x"), 4*1024),
		ConfigMeta:  []byte(`{}`),
		CreatedBy:   "usr_admin",
		CreatedAt:   pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
		UpdatedAt:   pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
	}

	db := &fakeProjectionDB{
		channels: []sqlc.AlertChannel{fullCh, minimalCh},
	}
	svc := NewAlertService(&fakeDBStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil, nil, nil, nil)
	ctx := t3HumanCtx("usr_admin", false, "ten_1", "tenant_admin")

	listViews, err := svc.ListChannels(ctx)
	if err != nil {
		t.Fatalf("ListChannels error: %v", err)
	}
	if len(listViews) != 2 {
		t.Fatalf("ListChannels got %d items, want 2", len(listViews))
	}
	for i, ch := range db.channels {
		gotGet, err := svc.GetChannel(ctx, ch.ID)
		if err != nil {
			t.Fatalf("GetChannel(%s) error: %v", ch.ID, err)
		}
		if !reflect.DeepEqual(listViews[i], gotGet) {
			t.Errorf("ListChannels item[%d] (%s) diverged from GetChannel:\nlist=%+v\nget =%+v", i, ch.ID, listViews[i], gotGet)
		}
	}
	if listViews[0].URLHost != "hooks.alerts.example.com" || !listViews[0].HasSecret || len(listViews[0].HeaderNames) != 2 || len(listViews[0].Recipients) != 2 {
		t.Errorf("expected config_meta fields preserved on ListChannels, got %+v", listViews[0])
	}
}

func TestOTLPExportersListParityWithGet(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	fullEx := sampleRealisticOTLPExporter(now, "otx_full", 4*1024)
	minimalEx := sqlc.TenantOtlpExporter{
		ID:          "otx_minimal",
		TenantID:    "ten_1",
		Name:        "Minimal OTLP",
		Endpoint:    "https://collector.example.com",
		Protocol:    "http/protobuf",
		Enabled:     false,
		HeadersEnc:  bytes.Repeat([]byte("y"), 4*1024),
		HeadersMeta: []byte(`[]`),
		CreatedBy:   "usr_admin",
		CreatedAt:   pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
		UpdatedAt:   pgtype.Timestamptz{Time: now.Add(-time.Hour), Valid: true},
	}

	db := &fakeProjectionDB{
		exporters: []sqlc.TenantOtlpExporter{fullEx, minimalEx},
	}
	svc := NewOTLPExporterService(&fakeDBStore{db: db}, audit.NewRecorder(clocktest.New(now)), nil, nil)
	ctx := t3HumanCtx("usr_admin", false, "ten_1", "tenant_admin")

	listViews, err := svc.List(ctx)
	if err != nil {
		t.Fatalf("List error: %v", err)
	}
	if len(listViews) != 2 {
		t.Fatalf("List got %d items, want 2", len(listViews))
	}
	for i, ex := range db.exporters {
		gotGet, err := svc.Get(ctx, ex.ID)
		if err != nil {
			t.Fatalf("Get(%s) error: %v", ex.ID, err)
		}
		if !reflect.DeepEqual(listViews[i], gotGet) {
			t.Errorf("List item[%d] (%s) diverged from Get:\nlist=%+v\nget =%+v", i, ex.ID, listViews[i], gotGet)
		}
	}
	if !slices.Equal(listViews[0].HeaderNames, []string{"Authorization", "X-Tenant-Key"}) {
		t.Errorf("expected headers_meta preserved on List, got %v", listViews[0].HeaderNames)
	}
}

func BenchmarkListTargetK8sCredentialsByTargetsScan(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	const batchSize = 50
	wideRows := make([]sqlc.TargetK8sCredential, batchSize)
	narrowRows := make([]sqlc.ListTargetK8sCredentialsByTargetsRow, batchSize)
	for i := range batchSize {
		wideRows[i] = sampleRealisticK8sCredential(now.Add(time.Duration(i)*time.Second), "tgt_bench", 16*1024, 2*1024)
		narrowRows[i] = sqlc.ListTargetK8sCredentialsByTargetsRow{
			TargetID: wideRows[i].TargetID,
			Healthy:  wideRows[i].Healthy,
		}
	}
	wideCols := reflect.TypeOf(sqlc.TargetK8sCredential{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListTargetK8sCredentialsByTargetsRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])

	b.Run("WideSelectStar_13cols_16KB_cred_2KB_check", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.TargetK8sCredential]{rows: wideRows}
			out := make([]sqlc.TargetK8sCredential, 0, batchSize)
			for rows.Next() {
				var row sqlc.TargetK8sCredential
				_ = rows.Scan(
					&row.TargetID, &row.TenantID, &row.Kind, &row.ApiServer, &row.TokenLast4,
					&row.Insecure, &row.CredentialEnc, &row.CheckResult, &row.CheckedAt,
					&row.CreatedBy, &row.CreatedAt, &row.UpdatedAt, &row.Healthy,
				)
				out = append(out, row)
			}
			if len(out) != batchSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowProjection_2cols", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListTargetK8sCredentialsByTargetsRow]{rows: narrowRows}
			out := make([]sqlc.ListTargetK8sCredentialsByTargetsRow, 0, batchSize)
			for rows.Next() {
				var row sqlc.ListTargetK8sCredentialsByTargetsRow
				_ = rows.Scan(&row.TargetID, &row.Healthy)
				out = append(out, row)
			}
			if len(out) != batchSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}

func BenchmarkListAlertChannelsScan(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	const pageSize = 50
	wideRows := make([]sqlc.AlertChannel, pageSize)
	narrowRows := make([]sqlc.ListAlertChannelsRow, pageSize)
	for i := range pageSize {
		wideRows[i] = sampleRealisticAlertChannel(now.Add(time.Duration(i)*time.Second), "alc_bench", 4*1024)
		narrowRows[i] = projectAlertChannelRow(wideRows[i])
	}
	wideCols := reflect.TypeOf(sqlc.AlertChannel{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListAlertChannelsRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])

	b.Run("WideSelectStar_11cols_4KB_config_enc", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.AlertChannel]{rows: wideRows}
			out := make([]AlertChannelView, 0, pageSize)
			for rows.Next() {
				var row sqlc.AlertChannel
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.Name, &row.ChannelType, &row.Enabled,
					&row.Events, &row.ConfigEnc, &row.ConfigMeta, &row.CreatedBy,
					&row.CreatedAt, &row.UpdatedAt,
				)
				out = append(out, alertChannelView(row))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowProjection_10cols", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListAlertChannelsRow]{rows: narrowRows}
			out := make([]AlertChannelView, 0, pageSize)
			for rows.Next() {
				var row sqlc.ListAlertChannelsRow
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.Name, &row.ChannelType, &row.Enabled,
					&row.Events, &row.ConfigMeta, &row.CreatedBy, &row.CreatedAt, &row.UpdatedAt,
				)
				out = append(out, alertChannelListView(row))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}

func BenchmarkListTenantOTLPExportersScan(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	const pageSize = 50
	wideRows := make([]sqlc.TenantOtlpExporter, pageSize)
	narrowRows := make([]sqlc.ListTenantOTLPExportersRow, pageSize)
	for i := range pageSize {
		wideRows[i] = sampleRealisticOTLPExporter(now.Add(time.Duration(i)*time.Second), "otx_bench", 4*1024)
		narrowRows[i] = projectOTLPExporterRow(wideRows[i])
	}
	wideCols := reflect.TypeOf(sqlc.TenantOtlpExporter{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListTenantOTLPExportersRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])

	b.Run("WideSelectStar_14cols_4KB_headers_enc", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.TenantOtlpExporter]{rows: wideRows}
			out := make([]TenantOTLPExporterView, 0, pageSize)
			for rows.Next() {
				var row sqlc.TenantOtlpExporter
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.Name, &row.Endpoint, &row.Protocol,
					&row.Enabled, &row.HeadersEnc, &row.HeadersMeta, &row.ExportTraces,
					&row.ExportMetrics, &row.IncludeBodies, &row.CreatedBy, &row.CreatedAt, &row.UpdatedAt,
				)
				out = append(out, otlpExporterView(row))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowProjection_13cols", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListTenantOTLPExportersRow]{rows: narrowRows}
			out := make([]TenantOTLPExporterView, 0, pageSize)
			for rows.Next() {
				var row sqlc.ListTenantOTLPExportersRow
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.Name, &row.Endpoint, &row.Protocol,
					&row.Enabled, &row.HeadersMeta, &row.ExportTraces, &row.ExportMetrics,
					&row.IncludeBodies, &row.CreatedBy, &row.CreatedAt, &row.UpdatedAt,
				)
				out = append(out, otlpExporterListView(row))
			}
			if len(out) != pageSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}

func projectSecretBindingViewRow(s sqlc.Secret) sqlc.ListInstanceSecretBindingViewsRow {
	return sqlc.ListInstanceSecretBindingViewsRow{
		ID:                s.ID,
		Scope:             s.Scope,
		ProjectID:         s.ProjectID,
		OwnerID:           s.OwnerID,
		Name:              s.Name,
		Type:              s.Type,
		EnvName:           s.EnvName,
		FileName:          s.FileName,
		Description:       s.Description,
		Last4:             s.Last4,
		AllowedProjectIds: s.AllowedProjectIds,
		CreatedBy:         s.CreatedBy,
		CreatedAt:         s.CreatedAt,
		UpdatedAt:         s.UpdatedAt,
		Purpose:           s.Purpose,
	}
}

func sampleRealisticTargetNode(base time.Time, targetID, nodeID string, clusterSize int) sqlc.TargetNode {
	return sqlc.TargetNode{
		ID:                        nodeID,
		TenantID:                  "ten_1",
		TargetID:                  targetID,
		Hostname:                  "worker-" + nodeID + ".prod.internal",
		AgentVersion:              "2026.12.30",
		Os:                        "linux",
		Arch:                      "amd64",
		Kernel:                    "6.8.0-49-generic",
		FormFactor:                "vm",
		Kvm:                       true,
		SandboxRuntimes:           []string{"kata", "runc"},
		CgroupVersion:             "v2",
		Capacity:                  syntheticJSONPayload("capacity", 2*1024),
		Used:                      syntheticJSONPayload("used", 2*1024),
		RunningInstances:          12,
		Cordoned:                  false,
		Draining:                  false,
		LastHeartbeatAt:           pgtype.Timestamptz{Time: base.Add(-15 * time.Second), Valid: true},
		ConnectedAt:               pgtype.Timestamptz{Time: base.Add(-2 * time.Hour), Valid: true},
		CreatedAt:                 pgtype.Timestamptz{Time: base.Add(-24 * time.Hour), Valid: true},
		UpdatedAt:                 pgtype.Timestamptz{Time: base.Add(-15 * time.Second), Valid: true},
		EgressPolicyHash:          "sha256:abcdef0123456789",
		FirewallHealthy:           true,
		FirewallIncidentID:        "",
		FirewallSequence:          42,
		FirewallStatus:            "healthy",
		Cluster:                   syntheticJSONPayload("cluster_nodes", clusterSize),
		NodeSettingsHash:          "sha256:1234567890abcdef",
		External:                  syntheticJSONPayload("external_meta", 2*1024),
		DurableStopAck:            true,
		DurableStopAckConnectedAt: pgtype.Timestamptz{Time: base.Add(-2 * time.Hour), Valid: true},
		MigrationProtocolVersion:  2,
		LinuxMachineID:            "0123456789abcdef0123456789abcdef",
		StorageDomainID:           "sdom_1",
	}
}

func sampleRealisticSandboxConfig(base time.Time, targetID string, credEncSize int) sqlc.TargetSandboxConfig {
	return sqlc.TargetSandboxConfig{
		TargetID:                   targetID,
		TenantID:                   "ten_1",
		Driver:                     "e2b",
		Hosting:                    "saas",
		Endpoint:                   "https://api.e2b.dev",
		Region:                     "us-east-1",
		DataProcessor:              "E2B",
		MaxConcurrency:             50,
		CredentialEnc:              bytes.Repeat([]byte("e"), credEncSize),
		KeyLast4:                   "9876",
		CheckResult:                []byte(`{"reachable":true,"authorized":true,"limits":{"max_cpu_millis":8000,"max_memory_bytes":17179869184}}`),
		CheckedAt:                  pgtype.Timestamptz{Time: base.Add(-5 * time.Minute), Valid: true},
		Healthy:                    true,
		CreatedBy:                  pgtype.Text{String: "usr_admin", Valid: true},
		CreatedAt:                  pgtype.Timestamptz{Time: base.Add(-24 * time.Hour), Valid: true},
		UpdatedAt:                  pgtype.Timestamptz{Time: base.Add(-5 * time.Minute), Valid: true},
		SandboxUrl:                 "https://sbx.e2b.example.com",
		EgressPolicy:               domain.SandboxEgressCluster,
		PlatformEntry:              domain.PlatformEntryRelay,
		Options:                    []byte(`{"team":"platform"}`),
		EgressMode:                 domain.SandboxEgressModeTunnel,
		PlatformEntryMigration:     domain.PlatformEntryKeepUntilRebuild,
		Settings:                   []byte(`{"strict_account_checks":true}`),
		ExtraOptions:               []byte(`{"tier":"dedicated"}`),
		ConfigurationRevision:      7,
		CredentialRevision:         4,
		CurrentCredentialVersionID: pgtype.Text{String: "scv_4", Valid: true},
		CredentialChangedAt:        pgtype.Timestamptz{Time: base.Add(-time.Hour), Valid: true},
	}
}

func sampleRealisticSecret(base time.Time, id string, valueEncSize int) sqlc.Secret {
	return sqlc.Secret{
		ID:                id,
		TenantID:          "ten_1",
		Scope:             domain.SecretScopeTenant,
		ProjectID:         "",
		OwnerID:           "",
		Name:              "prod-secret-" + id,
		Type:              domain.SecretTypeEnv,
		EnvName:           "PROD_TOKEN_" + strings.ToUpper(id),
		FileName:          "prod_token_" + id,
		Description:       "Production integration token",
		ValueEnc:          bytes.Repeat([]byte("x"), valueEncSize),
		Last4:             "4242",
		AllowedProjectIds: []string{"prj_1", "prj_2"},
		CreatedBy:         pgtype.Text{String: "usr_admin", Valid: true},
		CreatedAt:         pgtype.Timestamptz{Time: base.Add(-24 * time.Hour), Valid: true},
		UpdatedAt:         pgtype.Timestamptz{Time: base.Add(-time.Hour), Valid: true},
		Purpose:           domain.SecretPurposeGeneral,
		ValueVersion:      3,
		ProjectRefID:      pgtype.Text{},
		BoundDestination:  "api.example.com",
		AadVersion:        1,
	}
}

func TestTargetNodeStatusSummariesParityAndFullNodesPreserved(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)

	db := newTargetBatchFakeDB()
	dockerTgt := makeTestExecutionTarget("tnt_acme", "tgt_docker", "docker-prod", "docker", AccessModeAgent, "tenant", nil, now)
	cordonedTgt := makeTestExecutionTarget("tnt_acme", "tgt_cordoned", "docker-cordoned", "docker", AccessModeAgent, "tenant", nil, now)
	poolTgt := makeTestExecutionTarget(ids.PoolTenant, "tgt_pool", "pool-shared", "docker", AccessModeAgent, "tenant", []byte(`{"tier":"shared"}`), now)
	db.targetsByTenant["tnt_acme"] = []sqlc.ExecutionTarget{dockerTgt, cordonedTgt}
	db.grantedPoolByTenant["tnt_acme"] = []sqlc.ExecutionTarget{poolTgt}

	n1 := sampleRealisticTargetNode(now, "tgt_docker", "nod_1", 16*1024)
	n1.TenantID = "tnt_acme"
	n2 := sampleRealisticTargetNode(now, "tgt_docker", "nod_2", 16*1024)
	n2.TenantID = "tnt_acme"
	n2.FirewallStatus = "unhealthy"
	n2.FirewallHealthy = false
	n2.LastHeartbeatAt = pgtype.Timestamptz{Time: now.Add(-15 * time.Minute), Valid: true}

	n3 := sampleRealisticTargetNode(now, "tgt_cordoned", "nod_3", 8*1024)
	n3.TenantID = "tnt_acme"
	n3.Cordoned = true
	n3.FirewallStatus = "unknown"

	nPool := sampleRealisticTargetNode(now, "tgt_pool", "nod_pool", 16*1024)
	nPool.TenantID = ids.PoolTenant
	nPool.FirewallStatus = "unhealthy"

	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_docker"}] = []sqlc.TargetNode{n1, n2}
	db.nodesByTarget[targetBatchKey{"tnt_acme", "tgt_cordoned"}] = []sqlc.TargetNode{n3}
	db.nodesByTarget[targetBatchKey{ids.PoolTenant, "tgt_pool"}] = []sqlc.TargetNode{nPool}

	st := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
	svc := makeTargetBatchService(st, now)

	statusViews, err := svc.ListStatusTargets(adminCtx)
	if err != nil {
		t.Fatalf("ListStatusTargets: %v", err)
	}
	if db.countQuery("ListTargetNodeStatusSummariesByTargets") != 2 {
		t.Fatalf("ListStatusTargets must query ListTargetNodeStatusSummariesByTargets twice (own + pool), got %d", db.countQuery("ListTargetNodeStatusSummariesByTargets"))
	}
	if db.countQuery("ListTargetNodesByTargets") != 0 {
		t.Fatalf("ListStatusTargets must not query wide ListTargetNodesByTargets, got %d", db.countQuery("ListTargetNodesByTargets"))
	}

	db.resetCounters()
	fullViews, err := svc.List(adminCtx, "")
	if err != nil {
		t.Fatalf("TargetService.List: %v", err)
	}
	if db.countQuery("ListTargetNodesByTargets") != 2 {
		t.Fatalf("TargetService.List must still query full ListTargetNodesByTargets, got %d", db.countQuery("ListTargetNodesByTargets"))
	}
	if len(statusViews) != len(fullViews) {
		t.Fatalf("len(statusViews)=%d != len(fullViews)=%d", len(statusViews), len(fullViews))
	}
	for i := range fullViews {
		if statusViews[i].ID != fullViews[i].ID || statusViews[i].Status != fullViews[i].Status || statusViews[i].Pool != fullViews[i].Pool {
			t.Errorf("target[%d] mismatch: status=(%s,%s,%v) full=(%s,%s,%v)", i, statusViews[i].ID, statusViews[i].Status, statusViews[i].Pool, fullViews[i].ID, fullViews[i].Status, fullViews[i].Pool)
		}
	}
	if egressFirewallStatus(statusViews) != egressFirewallStatus(fullViews) {
		t.Errorf("egressFirewallStatus mismatch: status=%q full=%q", egressFirewallStatus(statusViews), egressFirewallStatus(fullViews))
	}
	if len(fullViews[0].Nodes) != 2 || len(fullViews[0].Nodes[0].Cluster) < 16*1024 || fullViews[0].Nodes[0].Hostname == "" {
		t.Errorf("TargetService.List must preserve full TargetView.Nodes fields, got %+v", fullViews[0].Nodes[0])
	}
	if len(statusViews[2].Nodes) != 0 || len(statusViews[2].Labels) != 0 {
		t.Errorf("pool target must remain redacted in ListStatusTargets, got %+v", statusViews[2])
	}
}

func TestTargetSandboxConfigsListParityAndHasCredentialMatrix(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	adminCtx := targetBatchCtx("usr_admin", false, "tnt_acme", authz.TenantAdmin)

	cases := []struct {
		id         string
		driver     string
		credEnc    []byte
		last4      string
		healthy    bool
		wantStatus string
	}{
		{id: "tgt_null_cred", driver: "e2b", credEnc: nil, last4: "", healthy: true, wantStatus: domain.TargetPending},
		{id: "tgt_empty_cred", driver: "e2b", credEnc: []byte{}, last4: "", healthy: true, wantStatus: domain.TargetPending},
		{id: "tgt_cipher_only", driver: "e2b", credEnc: bytes.Repeat([]byte("k"), 16*1024), last4: "", healthy: true, wantStatus: domain.TargetReady},
		{id: "tgt_last4_only", driver: "e2b", credEnc: nil, last4: "9876", healthy: true, wantStatus: domain.TargetReady},
		{id: "tgt_both_healthy", driver: "e2b", credEnc: bytes.Repeat([]byte("b"), 16*1024), last4: "4321", healthy: true, wantStatus: domain.TargetReady},
		{id: "tgt_both_unhealthy", driver: "e2b", credEnc: bytes.Repeat([]byte("u"), 16*1024), last4: "0000", healthy: false, wantStatus: domain.TargetNotReady},
		{id: "tgt_unregistered", driver: "unknown_driver", credEnc: bytes.Repeat([]byte("x"), 16*1024), last4: "7777", healthy: true, wantStatus: domain.TargetNotReady},
	}

	db := newTargetBatchFakeDB()
	db.tenantAllowsRelay["tnt_acme"] = true
	targetIDs := make([]string, 0, len(cases))
	for _, tc := range cases {
		targetIDs = append(targetIDs, tc.id)
		db.targetsByTenant["tnt_acme"] = append(db.targetsByTenant["tnt_acme"],
			makeTestExecutionTarget("tnt_acme", tc.id, tc.id, "sandbox", AccessModeAgent, "tenant", nil, now),
		)
		cfg := sampleRealisticSandboxConfig(now, tc.id, 0)
		cfg.TenantID = "tnt_acme"
		cfg.Driver = tc.driver
		cfg.CredentialEnc = tc.credEnc
		cfg.KeyLast4 = tc.last4
		cfg.Healthy = tc.healthy
		db.sandboxByTarget[targetBatchKey{"tnt_acme", tc.id}] = cfg
	}

	st := &targetBatchStore{targetBatchBaseStore: targetBatchBaseStore{db: db}}
	svc := makeTargetBatchService(st, now)

	listViews, err := svc.List(adminCtx, "")
	if err != nil {
		t.Fatalf("TargetService.List: %v", err)
	}
	if len(listViews) != len(cases) {
		t.Fatalf("len(listViews)=%d, want %d", len(listViews), len(cases))
	}
	for i, tc := range cases {
		gotGet, err := svc.Get(adminCtx, tc.id)
		if err != nil {
			t.Fatalf("TargetService.Get(%s): %v", tc.id, err)
		}
		if listViews[i].Status != tc.wantStatus {
			t.Errorf("%s: List status=%q, want %q", tc.id, listViews[i].Status, tc.wantStatus)
		}
		if !reflect.DeepEqual(listViews[i], gotGet) {
			t.Errorf("%s: List view diverged from Get:\nlist=%+v\nget =%+v", tc.id, listViews[i], gotGet)
		}
		if listViews[i].Sandbox != nil && !reflect.DeepEqual(listViews[i].Sandbox, gotGet.Sandbox) {
			t.Errorf("%s: Sandbox view diverged:\nlist=%+v\nget =%+v", tc.id, listViews[i].Sandbox, gotGet.Sandbox)
		}
	}

	q := st.Queries()
	batchCaps, err := svc.SandboxCapabilitiesByTargets(context.Background(), q, "tnt_acme", targetIDs)
	if err != nil {
		t.Fatalf("SandboxCapabilitiesByTargets: %v", err)
	}
	batchWake, err := svc.SandboxWakeKindsByTargets(context.Background(), q, "tnt_acme", targetIDs)
	if err != nil {
		t.Fatalf("SandboxWakeKindsByTargets: %v", err)
	}
	for _, tc := range cases {
		singleCaps, ok, err := svc.SandboxCapabilities(context.Background(), q, "tnt_acme", tc.id)
		if err != nil || !ok {
			t.Fatalf("SandboxCapabilities(%s): ok=%v err=%v", tc.id, ok, err)
		}
		if !reflect.DeepEqual(batchCaps[tc.id], singleCaps) {
			t.Errorf("%s: batch caps %+v != single caps %+v", tc.id, batchCaps[tc.id], singleCaps)
		}
		singleWake, err := svc.SandboxWakeKind(context.Background(), q, "tnt_acme", tc.id)
		if err != nil {
			t.Fatalf("SandboxWakeKind(%s): %v", tc.id, err)
		}
		if batchWake[tc.id] != singleWake {
			t.Errorf("%s: batch wake=%q != single wake=%q", tc.id, batchWake[tc.id], singleWake)
		}
	}
}

func TestSecretBindingViewsParityAndRuntimeDecryptionUntouched(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	box, err := secret.New(bytes.Repeat([]byte{0x22}, 32))
	if err != nil {
		t.Fatal(err)
	}

	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "ten_1", ProjectID: "prj_1", OwnerID: "usr_owner"}
	sGeneral := sampleRealisticSecret(now, "sec_gen", 0)
	encGeneral, aadGeneral, err := sealSecretForDestination(box, "ten_1", "sec_gen", "super-secret-value", sGeneral.BoundDestination)
	if err != nil {
		t.Fatal(err)
	}
	sGeneral.ValueEnc = encGeneral
	sGeneral.AadVersion = aadGeneral

	sModelOnly := sampleRealisticSecret(now, "sec_gw", 0)
	encGateway, aadGateway, err := sealSecretForDestination(box, "ten_1", "sec_gw", "gw-only-value", sModelOnly.BoundDestination)
	if err != nil {
		t.Fatal(err)
	}
	sModelOnly.ValueEnc = encGateway
	sModelOnly.AadVersion = aadGateway
	sModelOnly.Purpose = domain.SecretPurposeUpstreamCredential

	gwSecrets := map[string]bool{}
	for _, full := range []sqlc.Secret{sGeneral, sModelOnly} {
		narrow := projectSecretBindingViewRow(full)
		if gotView, wantView := newSecretBindingView(narrow), newSecretView(full); !reflect.DeepEqual(gotView, wantView) {
			t.Errorf("%s: view mismatch:\ngot =%+v\nwant=%+v", full.ID, gotView, wantView)
		}
		if gotUsable, wantUsable := bindingUsableWithGateway(inst, narrow, gwSecrets, true), usableForWithGateway(inst, full, gwSecrets, true); gotUsable != wantUsable {
			t.Errorf("%s: usable=%v, want %v", full.ID, gotUsable, wantUsable)
		}
	}

	db := &pr9SecretsDB{secrets: []sqlc.Secret{sGeneral, sModelOnly}, ownerRole: authz.ProjectMember}
	q := newPR9CountingStore(db).Queries()

	bindings, err := instanceBindings(context.Background(), q, inst)
	if err != nil {
		t.Fatalf("instanceBindings: %v", err)
	}
	if len(bindings) != 2 || !bindings[0].Usable || bindings[1].Usable {
		t.Fatalf("unexpected bindings usability: %+v", bindings)
	}

	delivered, used, skipped, err := instanceSecrets(context.Background(), q, box, inst, domain.SecretDeliveryReadiness{
		UserIsolation: true, SecretInjectionReady: true,
	})
	if err != nil {
		t.Fatalf("instanceSecrets: %v", err)
	}
	if len(delivered) != 1 || delivered[0].Value != "super-secret-value" || !slices.Equal(used, []string{"sec_gen"}) || !slices.Equal(skipped, []string{"sec_gw"}) {
		t.Fatalf("runtime instanceSecrets mismatch: delivered=%+v used=%v skipped=%v", delivered, used, skipped)
	}
}

func BenchmarkListTargetNodeStatusSummariesByTargetsScan(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	const nodeCount = 500
	wideRows := make([]sqlc.TargetNode, nodeCount)
	narrowRows := make([]sqlc.ListTargetNodeStatusSummariesByTargetsRow, nodeCount)
	for i := range nodeCount {
		wideRows[i] = sampleRealisticTargetNode(now.Add(time.Duration(i)*time.Second), "tgt_bench", "nod_bench", 32*1024)
		narrowRows[i] = sqlc.ListTargetNodeStatusSummariesByTargetsRow{
			TargetID:        wideRows[i].TargetID,
			LastHeartbeatAt: wideRows[i].LastHeartbeatAt,
			Cordoned:        wideRows[i].Cordoned,
			FirewallStatus:  wideRows[i].FirewallStatus,
		}
	}
	wideCols := reflect.TypeOf(sqlc.TargetNode{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListTargetNodeStatusSummariesByTargetsRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])
	svc := NewTargetService(nil, nil, clocktest.New(now), InstallInfo{}, nil)

	b.Run("WideSelectStar_34cols_500nodes_32KB_cluster", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.TargetNode]{rows: wideRows}
			out := make([]sqlc.TargetNode, 0, nodeCount)
			for rows.Next() {
				var row sqlc.TargetNode
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.TargetID, &row.Hostname, &row.AgentVersion,
					&row.Os, &row.Arch, &row.Kernel, &row.FormFactor, &row.Kvm,
					&row.SandboxRuntimes, &row.CgroupVersion, &row.Capacity, &row.Used,
					&row.RunningInstances, &row.Cordoned, &row.Draining, &row.LastHeartbeatAt,
					&row.ConnectedAt, &row.CreatedAt, &row.UpdatedAt, &row.EgressPolicyHash,
					&row.FirewallHealthy, &row.FirewallIncidentID, &row.FirewallSequence,
					&row.FirewallStatus, &row.Cluster, &row.NodeSettingsHash, &row.External,
					&row.DurableStopAck, &row.DurableStopAckConnectedAt,
					&row.MigrationProtocolVersion, &row.LinuxMachineID, &row.StorageDomainID,
				)
				out = append(out, row)
			}
			v := &TargetView{}
			svc.fillNodes(v, out)
			if len(v.Nodes) != nodeCount {
				b.Fatalf("got %d nodes", len(v.Nodes))
			}
		}
	})

	b.Run("NarrowStatusSummary_4cols_500nodes", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListTargetNodeStatusSummariesByTargetsRow]{rows: narrowRows}
			out := make([]sqlc.ListTargetNodeStatusSummariesByTargetsRow, 0, nodeCount)
			for rows.Next() {
				var row sqlc.ListTargetNodeStatusSummariesByTargetsRow
				_ = rows.Scan(&row.TargetID, &row.LastHeartbeatAt, &row.Cordoned, &row.FirewallStatus)
				out = append(out, row)
			}
			v := &TargetView{}
			svc.fillNodeStatusSummaries(v, out)
			if len(v.Nodes) != nodeCount {
				b.Fatalf("got %d nodes", len(v.Nodes))
			}
		}
	})
}

func BenchmarkListTargetSandboxConfigsByTargetsScan(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	const batchSize = 50
	wideRows := make([]sqlc.TargetSandboxConfig, batchSize)
	narrowRows := make([]sqlc.ListTargetSandboxConfigsByTargetsRow, batchSize)
	for i := range batchSize {
		wideRows[i] = sampleRealisticSandboxConfig(now.Add(time.Duration(i)*time.Second), "tgt_sbx_bench", 16*1024)
		narrowRows[i] = sandboxConfigListRow(wideRows[i])
	}
	wideCols := reflect.TypeOf(sqlc.TargetSandboxConfig{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListTargetSandboxConfigsByTargetsRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])

	b.Run("WideSelectStar_28cols_16KB_credential_enc", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.TargetSandboxConfig]{rows: wideRows}
			out := make([]sqlc.TargetSandboxConfig, 0, batchSize)
			for rows.Next() {
				var row sqlc.TargetSandboxConfig
				_ = rows.Scan(
					&row.TargetID, &row.TenantID, &row.Driver, &row.Hosting, &row.Endpoint,
					&row.Region, &row.DataProcessor, &row.MaxConcurrency, &row.CredentialEnc,
					&row.KeyLast4, &row.CheckResult, &row.CheckedAt, &row.Healthy,
					&row.CreatedBy, &row.CreatedAt, &row.UpdatedAt, &row.SandboxUrl,
					&row.EgressPolicy, &row.PlatformEntry, &row.Options, &row.EgressMode,
					&row.PlatformEntryMigration, &row.Settings, &row.ExtraOptions,
					&row.ConfigurationRevision, &row.CredentialRevision,
					&row.CurrentCredentialVersionID, &row.CredentialChangedAt,
				)
				out = append(out, row)
			}
			if len(out) != batchSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowProjection_28cols_has_credential", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListTargetSandboxConfigsByTargetsRow]{rows: narrowRows}
			out := make([]sqlc.ListTargetSandboxConfigsByTargetsRow, 0, batchSize)
			for rows.Next() {
				var row sqlc.ListTargetSandboxConfigsByTargetsRow
				_ = rows.Scan(
					&row.TargetID, &row.TenantID, &row.Driver, &row.Hosting, &row.Endpoint,
					&row.Region, &row.DataProcessor, &row.MaxConcurrency, &row.KeyLast4,
					&row.CheckResult, &row.CheckedAt, &row.Healthy, &row.CreatedBy, &row.CreatedAt,
					&row.UpdatedAt, &row.SandboxUrl, &row.EgressPolicy, &row.PlatformEntry,
					&row.Options, &row.EgressMode, &row.PlatformEntryMigration, &row.Settings,
					&row.ExtraOptions, &row.ConfigurationRevision, &row.CredentialRevision,
					&row.CurrentCredentialVersionID, &row.CredentialChangedAt, &row.HasCredential,
				)
				out = append(out, row)
			}
			if len(out) != batchSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}

func BenchmarkListInstanceSecretBindingViewsScan(b *testing.B) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	const batchSize = 50
	wideRows := make([]sqlc.Secret, batchSize)
	narrowRows := make([]sqlc.ListInstanceSecretBindingViewsRow, batchSize)
	for i := range batchSize {
		wideRows[i] = sampleRealisticSecret(now.Add(time.Duration(i)*time.Second), "sec_bench", 64*1024)
		narrowRows[i] = projectSecretBindingViewRow(wideRows[i])
	}
	wideCols := reflect.TypeOf(sqlc.Secret{}).NumField()
	narrowCols := reflect.TypeOf(sqlc.ListInstanceSecretBindingViewsRow{}).NumField()
	wideBytes := structPayloadBytes(wideRows[0])
	narrowBytes := structPayloadBytes(narrowRows[0])
	inst := sqlc.AgentInstance{ID: "ins_1", TenantID: "ten_1", ProjectID: "prj_1", OwnerID: "usr_owner"}
	gwSecrets := map[string]bool{}

	b.Run("WideSelectStar_21cols_64KB_value_enc", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(wideCols), "cols/row")
		b.ReportMetric(float64(wideBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.Secret]{rows: wideRows}
			out := make([]SecretBinding, 0, batchSize)
			for rows.Next() {
				var row sqlc.Secret
				_ = rows.Scan(
					&row.ID, &row.TenantID, &row.Scope, &row.ProjectID, &row.OwnerID,
					&row.Name, &row.Type, &row.EnvName, &row.FileName, &row.Description,
					&row.ValueEnc, &row.Last4, &row.AllowedProjectIds, &row.CreatedBy,
					&row.CreatedAt, &row.UpdatedAt, &row.Purpose, &row.ValueVersion,
					&row.ProjectRefID, &row.BoundDestination, &row.AadVersion,
				)
				out = append(out, SecretBinding{
					Secret: newSecretView(row),
					Usable: usableForWithGateway(inst, row, gwSecrets, true),
				})
			}
			if len(out) != batchSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})

	b.Run("NarrowBindingView_15cols", func(b *testing.B) {
		b.ReportAllocs()
		b.ReportMetric(float64(narrowCols), "cols/row")
		b.ReportMetric(float64(narrowBytes), "wire_bytes/row")
		for range b.N {
			rows := &wireCloningRows[sqlc.ListInstanceSecretBindingViewsRow]{rows: narrowRows}
			out := make([]SecretBinding, 0, batchSize)
			for rows.Next() {
				var row sqlc.ListInstanceSecretBindingViewsRow
				_ = rows.Scan(
					&row.ID, &row.Scope, &row.ProjectID, &row.OwnerID, &row.Name,
					&row.Type, &row.EnvName, &row.FileName, &row.Description, &row.Last4,
					&row.AllowedProjectIds, &row.CreatedBy, &row.CreatedAt, &row.UpdatedAt, &row.Purpose,
				)
				out = append(out, SecretBinding{
					Secret: newSecretBindingView(row),
					Usable: bindingUsableWithGateway(inst, row, gwSecrets, true),
				})
			}
			if len(out) != batchSize {
				b.Fatalf("got %d rows", len(out))
			}
		}
	})
}
