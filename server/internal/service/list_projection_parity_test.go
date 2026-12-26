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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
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
