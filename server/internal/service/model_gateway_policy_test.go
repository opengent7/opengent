package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	mgpolicy "github.com/opengent7/opengent/server/internal/modelgateway/policy"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

func TestModelGatewayPolicyEvaluatePromptTextLimit(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	svc := NewModelGatewayPolicyService(&scopeStore{}, nil, clk)

	_, err := svc.Evaluate(gatewayCtx(authz.TenantAdmin), EvaluatePolicyInput{
		PromptText: strings.Repeat("a", 16385),
	})
	if err == nil {
		t.Fatal("expected prompt_text > 16384 bytes to be rejected")
	}
	e := errs.From(err)
	if e.Code != errs.CodeInvalidArgument || e.Details["field"] != "prompt_text" {
		t.Fatalf("code=%s details=%v err=%v", e.Code, e.Details, err)
	}
}

type accountUpdateFakeDB struct {
	sqlc.DBTX
	authKind string
}

func (db *accountUpdateFakeDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("SELECT 1"), nil
}

func (db *accountUpdateFakeDB) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	switch {
	case strings.Contains(query, "-- name: GetModelGatewayProvider "):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "mgw_1"
			*dest[1].(*string) = "tnt_1"
			*dest[4].(*string) = domain.GatewayKindNative
			*dest[5].(*string) = "OpenAI"
			*dest[6].(*string) = "openai"
			*dest[14].(*string) = "active"
			return nil
		}}
	case strings.Contains(query, "-- name: GetModelGatewayAccount "):
		kind := db.authKind
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = "mga_1"
			*dest[1].(*string) = "tnt_1"
			*dest[2].(*string) = "mgw_1"
			*dest[3].(*pgtype.Text) = text("sec_1")
			*dest[5].(*string) = "Sub Account"
			*dest[6].(*string) = kind
			*dest[7].(*string) = "active"
			return nil
		}}
	}
	return errRow{err: errors.New("unexpected query: " + query)}
}

type accountUpdateFakeStore struct {
	Store
	db *accountUpdateFakeDB
}

func (s accountUpdateFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestUpdateModelGatewayAccountRejectsAPIKeyOnOAuthAndDeviceCode(t *testing.T) {
	for _, kind := range []string{domain.AccountAuthOAuthSubscription, domain.AccountAuthDeviceCode} {
		t.Run(kind, func(t *testing.T) {
			svc := NewModelGatewayService(accountUpdateFakeStore{db: &accountUpdateFakeDB{authKind: kind}}, nil, nil)
			key := "sk-live-secret-123456"
			_, err := svc.UpdateAccount(gatewayCtx(authz.TenantAdmin), "mgw_1", "mga_1", GatewayAccountInput{
				APIKey: &key,
			})
			if err == nil {
				t.Fatalf("expected UpdateAccount(APIKey) to reject auth_kind=%s", kind)
			}
			e := errs.From(err)
			if e.Code != errs.CodeInvalidArgument || e.Details["field"] != "api_key" {
				t.Fatalf("code=%s details=%v err=%v", e.Code, e.Details, err)
			}
		})
	}
}

func mgPolicyEvalFixture() *mgReadFakeDB {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	mustRaw := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return b
	}
	hasToolsTrue := true
	cap1024 := 1024
	return &mgReadFakeDB{
		gatewaySettingsRaw: []byte(`{"allow_policy_regex":true,"allow_policy_system_prompt":true}`),
		securityPolicyRaw: map[string][]byte{
			"tnt_1": []byte(`{"model_gateway_content_routing":true,"model_gateway_policy_regex":true,"model_gateway_policy_system_prompt":true}`),
		},
		gatewayPolicies: []sqlc.ModelGatewayPolicy{
			{
				ID:         "mgpol_01j90000000000000000000050",
				TenantID:   "tnt_other",
				Name:       "Other Tenant Deny",
				Enabled:    true,
				Priority:   5,
				Mode:       domain.PolicyModeEnforce,
				Conditions: mustRaw(domain.ModelGatewayPolicyConditions{}),
				Actions:    mustRaw(domain.ModelGatewayPolicyActions{Deny: true}),
				CreatedAt:  mgReadTS(now.Add(-3 * time.Hour)),
				UpdatedAt:  mgReadTS(now),
			},
			{
				ID:         "mgpol_01j90000000000000000000040",
				TenantID:   "tnt_1",
				Name:       "Noon High Effort",
				Enabled:    true,
				Priority:   40,
				Mode:       domain.PolicyModeEnforce,
				Conditions: mustRaw(domain.ModelGatewayPolicyConditions{TimeWindowUTC: &domain.PolicyTimeWindowUTC{StartHour: 12, EndHour: 13}}),
				Actions:    mustRaw(domain.ModelGatewayPolicyActions{SetReasoningEffort: "high"}),
				CreatedAt:  mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt:  mgReadTS(now),
			},
			{
				ID:         "mgpol_01j90000000000000000000010",
				TenantID:   "tnt_1",
				Name:       "Deny Blocked Model",
				Enabled:    true,
				Priority:   10,
				Mode:       domain.PolicyModeEnforce,
				Conditions: mustRaw(domain.ModelGatewayPolicyConditions{ModelSlugs: []string{"blocked-model"}}),
				Actions:    mustRaw(domain.ModelGatewayPolicyActions{Deny: true}),
				CreatedAt:  mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt:  mgReadTS(now),
			},
			{
				ID:         "mgpol_01j90000000000000000000030",
				TenantID:   "tnt_1",
				Name:       "Disabled Catchall Deny",
				Enabled:    false,
				Priority:   30,
				Mode:       domain.PolicyModeEnforce,
				Conditions: mustRaw(domain.ModelGatewayPolicyConditions{}),
				Actions:    mustRaw(domain.ModelGatewayPolicyActions{Deny: true}),
				CreatedAt:  mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt:  mgReadTS(now),
			},
			{
				ID:       "mgpol_01j90000000000000000000020",
				TenantID: "tnt_1",
				Name:     "Regex Tools Safety Prompt",
				Enabled:  true,
				Priority: 20,
				Mode:     domain.PolicyModeEnforce,
				Conditions: mustRaw(domain.ModelGatewayPolicyConditions{
					HasTools:      &hasToolsTrue,
					PromptRegexes: []string{"secret-token"},
				}),
				Actions: mustRaw(domain.ModelGatewayPolicyActions{
					CapMaxTokens: &cap1024,
					InjectSystemPrompt: &domain.PolicySystemPromptAction{
						Mode:    domain.PolicySystemPromptPrepend,
						Content: "follow safety",
					},
				}),
				CreatedAt: mgReadTS(now.Add(-1 * time.Hour)),
				UpdatedAt: mgReadTS(now),
			},
		},
	}
}

func legacyEvaluateModelGatewayPolicy(ctx context.Context, st Store, now time.Time, in EvaluatePolicyInput) (EvaluatePolicyResult, error) {
	callerKind := strings.TrimSpace(in.CallerKind)
	if callerKind == "" {
		callerKind = domain.LLMCallerInstance
	}
	if callerKind != domain.LLMCallerInstance && callerKind != domain.LLMCallerVirtualKey {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "caller_kind must be instance or virtual_key")
	}
	proto := strings.TrimSpace(in.Protocol)
	if proto == "" {
		proto = domain.GatewayProtocolAnthropic
	}
	if !domain.ValidGatewayProtocol(proto) {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "protocol must be anthropic, chat, responses or gemini")
	}
	projectID := strings.TrimSpace(in.ProjectID)
	if projectID != "" && !ids.Valid(ids.Project, projectID) {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "project_id is invalid")
	}
	routeGroupID := strings.TrimSpace(in.RouteGroupID)
	if routeGroupID != "" && !ids.Valid(ids.ModelRouteGroup, routeGroupID) {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "route_group_id is invalid")
	}
	modelSlug := strings.TrimSpace(in.ModelSlug)
	if len(modelSlug) > domain.MaxPolicyModelSlugLen {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "model_slug is too long")
	}
	if in.RequestBytes < 0 || in.RequestBytes > domain.MaxPolicyRequestBytes {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "request_bytes out of range")
	}
	if in.MessageChars < 0 || in.MessageChars > domain.MaxPolicyMessageChars {
		return EvaluatePolicyResult{}, errs.New(errs.CodeInvalidArgument, "message_chars out of range")
	}
	if len(in.PromptText) > 16384 {
		return EvaluatePolicyResult{}, invalidArgument("prompt_text", errors.New("prompt_text must be at most 16384 bytes"))
	}
	evalAt := now.UTC()
	if in.EvaluatedAt != nil && !in.EvaluatedAt.IsZero() {
		evalAt = in.EvaluatedAt.UTC()
	}
	var out EvaluatePolicyResult
	err := withGatewayAction(ctx, st, authz.ModelGatewayPolicyRead, func(q *sqlc.Queries, tenantID, _ string) error {
		secPolicy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		platSettings, err := modelGatewaySettings(ctx, q)
		if err != nil {
			return err
		}
		d129 := domain.ComputeEffectiveModelGatewayD129(platSettings, secPolicy.ModelGatewayD129Switches)
		rows, err := q.ListEnabledModelGatewayPolicies(ctx, tenantID)
		if err != nil {
			return fmt.Errorf("list enabled model gateway policies: %w", err)
		}
		policies, err := decodeModelGatewayPolicies(rows)
		if err != nil {
			return err
		}
		out.ContentInspectionEnabled = secPolicy.ModelGatewayContentRouting
		out.Result = mgpolicy.Evaluate(policies, mgpolicy.Input{
			CallerKind:        callerKind,
			ProjectID:         projectID,
			RouteGroupID:      routeGroupID,
			ModelSlug:         modelSlug,
			Protocol:          proto,
			Stream:            in.Stream,
			RequestBytes:      in.RequestBytes,
			NowUTC:            evalAt,
			ContentAvailable:  secPolicy.ModelGatewayContentRouting,
			HasTools:          in.HasTools,
			HasImages:         in.HasImages,
			MessageChars:      in.MessageChars,
			PromptText:        in.PromptText,
			AllowRegex:        d129.PolicyRegex,
			AllowSystemPrompt: d129.PolicySystemPrompt,
		})
		return nil
	})
	return out, err
}

func TestModelGatewayPolicyEvaluateReadBatch(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	adminCtx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	auditorCtx := mgReadTenantCtx("tnt_1", "usr_auditor", authz.Auditor, false)
	memberCtx := mgReadTenantCtx("tnt_1", "usr_member", authz.Member, false)
	wantOrder := []string{
		"GetTenantSecurityPolicy",
		"GetModelGatewaySettings",
		"ListEnabledModelGatewayPolicies",
	}

	t.Run("AllowDenyAndClock_BatchAndFallbackParity", func(t *testing.T) {
		outsideWindow := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
		cases := []struct {
			name         string
			in           EvaluatePolicyInput
			wantDenied   bool
			wantCap      *int
			wantSys      string
			wantEffort   string
			wantContent  bool
			wantDenyID   string
			wantDenyName string
		}{
			{
				name: "DenyBlockedModel",
				in: EvaluatePolicyInput{
					ModelSlug: "blocked-model",
				},
				wantDenied:   true,
				wantContent:  true,
				wantDenyID:   "mgpol_01j90000000000000000000010",
				wantDenyName: "Deny Blocked Model",
			},
			{
				name: "AllowWithD129AndClockWindow",
				in: EvaluatePolicyInput{
					CallerKind: domain.LLMCallerVirtualKey,
					ModelSlug:  "gpt-4o",
					Protocol:   domain.GatewayProtocolChat,
					HasTools:   true,
					PromptText: "contains secret-token here",
				},
				wantDenied:  false,
				wantCap:     intPtr(1024),
				wantSys:     "follow safety",
				wantEffort:  "high",
				wantContent: true,
			},
			{
				name: "AllowWithExplicitEvaluatedAtOutsideWindow",
				in: EvaluatePolicyInput{
					ModelSlug:   "gpt-4o",
					HasTools:    true,
					PromptText:  "contains secret-token here",
					EvaluatedAt: &outsideWindow,
				},
				wantDenied:  false,
				wantCap:     intPtr(1024),
				wantSys:     "follow safety",
				wantEffort:  "",
				wantContent: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				results := map[string]EvaluatePolicyResult{}
				for _, mode := range mgReadModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := mgPolicyEvalFixture()
						st, base := mode.make(db)
						svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

						got, err := svc.Evaluate(adminCtx, tc.in)
						if err != nil {
							t.Fatalf("Evaluate: %v", err)
						}
						if got.ContentInspectionEnabled != tc.wantContent {
							t.Fatalf("ContentInspectionEnabled = %v, want %v", got.ContentInspectionEnabled, tc.wantContent)
						}
						if got.Result.Denied != tc.wantDenied {
							t.Fatalf("Denied = %v, want %v", got.Result.Denied, tc.wantDenied)
						}
						if got.Result.DeniedByPolicyID != tc.wantDenyID || got.Result.DeniedByPolicyName != tc.wantDenyName {
							t.Fatalf("DeniedBy = (%q, %q), want (%q, %q)", got.Result.DeniedByPolicyID, got.Result.DeniedByPolicyName, tc.wantDenyID, tc.wantDenyName)
						}
						if (got.Result.CapMaxTokens == nil) != (tc.wantCap == nil) || (tc.wantCap != nil && *got.Result.CapMaxTokens != *tc.wantCap) {
							t.Fatalf("CapMaxTokens = %v, want %v", got.Result.CapMaxTokens, tc.wantCap)
						}
						gotSys := ""
						if got.Result.InjectSystemPrompt != nil {
							gotSys = got.Result.InjectSystemPrompt.Content
						}
						if gotSys != tc.wantSys {
							t.Fatalf("InjectSystemPrompt = %q, want %q", gotSys, tc.wantSys)
						}
						if got.Result.SetReasoningEffort != tc.wantEffort {
							t.Fatalf("SetReasoningEffort = %q, want %q", got.Result.SetReasoningEffort, tc.wantEffort)
						}
						if gotOrder := db.snapshotQueryOrder(); !slices.Equal(gotOrder, wantOrder) {
							t.Fatalf("query order = %v, want %v", gotOrder, wantOrder)
						}
						if db.queries.Load() != 3 {
							t.Fatalf("queries = %d, want 3", db.queries.Load())
						}
						wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
						scopes := base.scopesUsed()
						if len(scopes) != 1 || scopes[0] != wantScope {
							t.Fatalf("scopes = %+v, want [%+v]", scopes, wantScope)
						}
						if mode.isBatch {
							if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 || base.txs.Load() != 1 || base.rtts.Load() != 1 {
								t.Fatalf("batch metrics: batch=%d withScope=%d txs=%d rtts=%d, want 1/0/1/1",
									base.batchCalls.Load(), base.withScopeCalls.Load(), base.txs.Load(), base.rtts.Load())
							}
							if !slices.Equal(base.batchStepCounts, []int{3}) {
								t.Fatalf("batchStepCounts = %v, want [3]", base.batchStepCounts)
							}
						} else if base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 1 || base.txs.Load() != 1 || base.rtts.Load() != 5 {
							t.Fatalf("fallback metrics: batch=%d withScope=%d txs=%d rtts=%d, want 0/1/1/5",
								base.batchCalls.Load(), base.withScopeCalls.Load(), base.txs.Load(), base.rtts.Load())
						}
						results[mode.name] = got
					})
				}
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("batch/fallback parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			})
		}
	})

	t.Run("D129SwitchesAndContentRoutingMatrix", func(t *testing.T) {
		in := EvaluatePolicyInput{
			ModelSlug:  "gpt-4o",
			HasTools:   true,
			PromptText: "contains secret-token",
		}
		cases := []struct {
			name        string
			platJSON    string
			tenantJSON  string
			wantContent bool
			wantSkipped int
			wantCap     bool
			wantSys     bool
		}{
			{
				name:        "BothOn",
				platJSON:    `{"allow_policy_regex":true,"allow_policy_system_prompt":true}`,
				tenantJSON:  `{"model_gateway_content_routing":true,"model_gateway_policy_regex":true,"model_gateway_policy_system_prompt":true}`,
				wantContent: true,
				wantSkipped: 0,
				wantCap:     true,
				wantSys:     true,
			},
			{
				name:        "PlatformOff",
				platJSON:    `{"allow_policy_regex":false,"allow_policy_system_prompt":false}`,
				tenantJSON:  `{"model_gateway_content_routing":true,"model_gateway_policy_regex":true,"model_gateway_policy_system_prompt":true}`,
				wantContent: true,
				wantSkipped: 1,
				wantCap:     false,
				wantSys:     false,
			},
			{
				name:        "TenantOff",
				platJSON:    `{"allow_policy_regex":true,"allow_policy_system_prompt":true}`,
				tenantJSON:  `{"model_gateway_content_routing":true,"model_gateway_policy_regex":false,"model_gateway_policy_system_prompt":false}`,
				wantContent: true,
				wantSkipped: 1,
				wantCap:     false,
				wantSys:     false,
			},
			{
				name:        "PlatformRegexOnly",
				platJSON:    `{"allow_policy_regex":true,"allow_policy_system_prompt":false}`,
				tenantJSON:  `{"model_gateway_content_routing":true,"model_gateway_policy_regex":true,"model_gateway_policy_system_prompt":true}`,
				wantContent: true,
				wantSkipped: 0,
				wantCap:     true,
				wantSys:     false,
			},
			{
				name:        "TenantRegexOnly",
				platJSON:    `{"allow_policy_regex":true,"allow_policy_system_prompt":true}`,
				tenantJSON:  `{"model_gateway_content_routing":true,"model_gateway_policy_regex":true,"model_gateway_policy_system_prompt":false}`,
				wantContent: true,
				wantSkipped: 0,
				wantCap:     true,
				wantSys:     false,
			},
			{
				name:        "ContentRoutingOff",
				platJSON:    `{"allow_policy_regex":true,"allow_policy_system_prompt":true}`,
				tenantJSON:  `{"model_gateway_content_routing":false,"model_gateway_policy_regex":true,"model_gateway_policy_system_prompt":true}`,
				wantContent: false,
				wantSkipped: 1,
				wantCap:     false,
				wantSys:     false,
			},
			{
				name:        "MalformedPlatformSettingsTolerated",
				platJSON:    `{not-json`,
				tenantJSON:  `{"model_gateway_content_routing":true,"model_gateway_policy_regex":true,"model_gateway_policy_system_prompt":true}`,
				wantContent: true,
				wantSkipped: 1,
				wantCap:     false,
				wantSys:     false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				results := map[string]EvaluatePolicyResult{}
				for _, mode := range mgReadModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := mgPolicyEvalFixture()
						db.gatewaySettingsRaw = []byte(tc.platJSON)
						db.securityPolicyRaw["tnt_1"] = []byte(tc.tenantJSON)
						st, base := mode.make(db)
						svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

						got, err := svc.Evaluate(adminCtx, in)
						if err != nil {
							t.Fatalf("Evaluate: %v", err)
						}
						if got.ContentInspectionEnabled != tc.wantContent {
							t.Fatalf("ContentInspectionEnabled = %v, want %v", got.ContentInspectionEnabled, tc.wantContent)
						}
						if got.Result.SkippedContentPolicies != tc.wantSkipped {
							t.Fatalf("SkippedContentPolicies = %d, want %d", got.Result.SkippedContentPolicies, tc.wantSkipped)
						}
						if (got.Result.CapMaxTokens != nil) != tc.wantCap {
							t.Fatalf("CapMaxTokens present = %v, want %v", got.Result.CapMaxTokens != nil, tc.wantCap)
						}
						if (got.Result.InjectSystemPrompt != nil) != tc.wantSys {
							t.Fatalf("InjectSystemPrompt present = %v, want %v", got.Result.InjectSystemPrompt != nil, tc.wantSys)
						}
						if mode.isBatch && base.rtts.Load() != 1 {
							t.Fatalf("rtts = %d, want 1", base.rtts.Load())
						}
						results[mode.name] = got
					})
				}
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			})
		}
	})

	t.Run("ValidationErrorsBeforeAuthAndDB", func(t *testing.T) {
		cases := []struct {
			name string
			in   EvaluatePolicyInput
		}{
			{name: "BadCallerKind", in: EvaluatePolicyInput{CallerKind: "bogus"}},
			{name: "BadProtocol", in: EvaluatePolicyInput{Protocol: "bogus"}},
			{name: "BadProjectID", in: EvaluatePolicyInput{ProjectID: "bad-project"}},
			{name: "BadRouteGroupID", in: EvaluatePolicyInput{RouteGroupID: "bad-group"}},
			{name: "LongModelSlug", in: EvaluatePolicyInput{ModelSlug: strings.Repeat("m", domain.MaxPolicyModelSlugLen+1)}},
			{name: "NegativeRequestBytes", in: EvaluatePolicyInput{RequestBytes: -1}},
			{name: "ExcessiveRequestBytes", in: EvaluatePolicyInput{RequestBytes: domain.MaxPolicyRequestBytes + 1}},
			{name: "NegativeMessageChars", in: EvaluatePolicyInput{MessageChars: -1}},
			{name: "ExcessiveMessageChars", in: EvaluatePolicyInput{MessageChars: domain.MaxPolicyMessageChars + 1}},
			{name: "ExcessivePromptText", in: EvaluatePolicyInput{PromptText: strings.Repeat("x", 16385)}},
		}

		for _, tc := range cases {
			for _, mode := range mgReadModes() {
				t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
					db := mgPolicyEvalFixture()
					st, base := mode.make(db)
					svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

					_, err := svc.Evaluate(context.Background(), tc.in)
					if e := errs.From(err); e == nil || e.Code != errs.CodeInvalidArgument {
						t.Fatalf("expected InvalidArgument before auth/DB, got %v", err)
					}
					if db.queries.Load() != 0 || base.txs.Load() != 0 || base.rtts.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 {
						t.Fatalf("expected 0 DB work on validation failure, got queries=%d txs=%d rtts=%d",
							db.queries.Load(), base.txs.Load(), base.rtts.Load())
					}
				})
			}
		}
	})

	t.Run("AuthorizationBeforeDB", func(t *testing.T) {
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/MissingTenantScope", func(t *testing.T) {
				db := mgPolicyEvalFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

				_, err := svc.Evaluate(context.Background(), EvaluatePolicyInput{ModelSlug: "gpt-4o"})
				if err == nil || !strings.Contains(err.Error(), "tenant scope missing") {
					t.Fatalf("expected missing tenant scope error, got %v", err)
				}
				if db.queries.Load() != 0 || base.txs.Load() != 0 || base.rtts.Load() != 0 {
					t.Fatalf("expected 0 DB queries/txs/rtts, got %d/%d/%d", db.queries.Load(), base.txs.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/MemberRejected", func(t *testing.T) {
				db := mgPolicyEvalFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

				_, err := svc.Evaluate(memberCtx, EvaluatePolicyInput{ModelSlug: "gpt-4o"})
				if e := errs.From(err); e == nil || e.Code != errs.CodePermissionDenied {
					t.Fatalf("expected PermissionDenied, got %v", err)
				}
				if db.queries.Load() != 0 || base.txs.Load() != 0 || base.rtts.Load() != 0 {
					t.Fatalf("expected 0 DB queries/txs/rtts, got %d/%d/%d", db.queries.Load(), base.txs.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/AuditorAllowed", func(t *testing.T) {
				db := mgPolicyEvalFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

				got, err := svc.Evaluate(auditorCtx, EvaluatePolicyInput{ModelSlug: "blocked-model"})
				if err != nil {
					t.Fatalf("Evaluate(auditor): %v", err)
				}
				if !got.Result.Denied {
					t.Fatalf("expected blocked-model to be denied")
				}
				wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_auditor", ReadOnly: true, RepeatableRead: true}
				if scopes := base.scopesUsed(); len(scopes) != 1 || scopes[0] != wantScope {
					t.Fatalf("scopes = %+v, want [%+v]", scopes, wantScope)
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("rtts = %d, want 1", base.rtts.Load())
				}
			})

			t.Run(mode.name+"/EmptyPoliciesAllowed", func(t *testing.T) {
				db := mgPolicyEvalFixture()
				db.gatewayPolicies = nil
				st, base := mode.make(db)
				svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

				got, err := svc.Evaluate(adminCtx, EvaluatePolicyInput{ModelSlug: "gpt-4o"})
				if err != nil {
					t.Fatalf("Evaluate(empty): %v", err)
				}
				if got.Result.Denied || len(got.Result.Matched) != 0 || !got.ContentInspectionEnabled {
					t.Fatalf("unexpected empty-policy result: %+v", got)
				}
				wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
				if scopes := base.scopesUsed(); len(scopes) != 1 || scopes[0] != wantScope {
					t.Fatalf("scopes = %+v, want [%+v]", scopes, wantScope)
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("rtts = %d, want 1", base.rtts.Load())
				}
			})
		}
	})

	t.Run("DBAndDecodeErrorPropagationParity", func(t *testing.T) {
		secErr := errors.New("security policy db fail")
		setErr := errors.New("gateway settings db fail")
		polErr := errors.New("policies list db fail")

		cases := []struct {
			name       string
			mutate     func(db *mgReadFakeDB)
			wantSubstr string
			wantErrIs  error
		}{
			{
				name: "Step1SecurityPolicyDBErrPrecedence",
				mutate: func(db *mgReadFakeDB) {
					db.errsByQuery = map[string]error{
						"GetTenantSecurityPolicy":         secErr,
						"GetModelGatewaySettings":         setErr,
						"ListEnabledModelGatewayPolicies": polErr,
					}
				},
				wantSubstr: "load security policy of tnt_1",
				wantErrIs:  secErr,
			},
			{
				name: "Step1SecurityPolicyNotFound",
				mutate: func(db *mgReadFakeDB) {
					delete(db.securityPolicyRaw, "tnt_1")
				},
				wantSubstr: "load security policy of tnt_1",
				wantErrIs:  pgx.ErrNoRows,
			},
			{
				name: "Step1SecurityPolicyDecodeErrPrecedence",
				mutate: func(db *mgReadFakeDB) {
					db.securityPolicyRaw["tnt_1"] = []byte("{broken")
					db.errsByQuery = map[string]error{
						"GetModelGatewaySettings":         setErr,
						"ListEnabledModelGatewayPolicies": polErr,
					}
				},
				wantSubstr: "decode security policy of tnt_1",
			},
			{
				name: "Step2SettingsDBErrPrecedence",
				mutate: func(db *mgReadFakeDB) {
					db.errsByQuery = map[string]error{
						"GetModelGatewaySettings":         setErr,
						"ListEnabledModelGatewayPolicies": polErr,
					}
				},
				wantErrIs: setErr,
			},
			{
				name: "Step3PoliciesDBErr",
				mutate: func(db *mgReadFakeDB) {
					db.errsByQuery = map[string]error{
						"ListEnabledModelGatewayPolicies": polErr,
					}
				},
				wantSubstr: "list enabled model gateway policies",
				wantErrIs:  polErr,
			},
			{
				name: "PostBatchDecodeConditionsErr",
				mutate: func(db *mgReadFakeDB) {
					db.gatewayPolicies[2].Conditions = []byte("{broken")
				},
				wantSubstr: "decode conditions of policy",
			},
			{
				name: "PostBatchDecodeActionsErr",
				mutate: func(db *mgReadFakeDB) {
					db.gatewayPolicies[2].Actions = []byte("{broken")
				},
				wantSubstr: "decode actions of policy",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				errMsgs := map[string]string{}
				for _, mode := range mgReadModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := mgPolicyEvalFixture()
						tc.mutate(db)
						st, _ := mode.make(db)
						svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

						_, err := svc.Evaluate(adminCtx, EvaluatePolicyInput{ModelSlug: "gpt-4o"})
						if err == nil {
							t.Fatalf("expected error, got nil")
						}
						if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
							t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantSubstr)
						}
						if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
							t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErrIs)
						}
						errMsgs[mode.name] = err.Error()
					})
				}
				if errMsgs["WithScopeReadBatch"] != errMsgs["FallbackWithScope"] {
					t.Fatalf("error parity mismatch: batch=%q fallback=%q", errMsgs["WithScopeReadBatch"], errMsgs["FallbackWithScope"])
				}
			})
		}
	})

	t.Run("SingleStepVsMultiStepGatewayReadBatchScope", func(t *testing.T) {
		for _, mode := range mgReadModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := mgPolicyEvalFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

				if _, err := svc.List(adminCtx, 10, ""); err != nil {
					t.Fatalf("List: %v", err)
				}
				if _, err := svc.Evaluate(adminCtx, EvaluatePolicyInput{ModelSlug: "gpt-4o"}); err != nil {
					t.Fatalf("Evaluate: %v", err)
				}
				scopes := base.scopesUsed()
				if len(scopes) != 2 {
					t.Fatalf("expected 2 scopes, got %+v", scopes)
				}
				wantSingle := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: false}
				wantMulti := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
				if scopes[0] != wantSingle {
					t.Fatalf("single-step List scope = %+v, want %+v", scopes[0], wantSingle)
				}
				if scopes[1] != wantMulti {
					t.Fatalf("multi-step Evaluate scope = %+v, want %+v", scopes[1], wantMulti)
				}
			})
		}
	})

	t.Run("BeforeAfterRTTAndResultParity", func(t *testing.T) {
		validProjectID := ids.New(ids.Project)
		validRouteGroupID := ids.New(ids.ModelRouteGroup)
		in := EvaluatePolicyInput{
			ProjectID:    " " + validProjectID + " ",
			RouteGroupID: " " + validRouteGroupID + " ",
			ModelSlug:    " gpt-4o ",
			HasTools:     true,
			PromptText:   "contains secret-token",
		}

		beforeDB := mgPolicyEvalFixture()
		beforeStore := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: beforeDB}}
		beforeRes, err := legacyEvaluateModelGatewayPolicy(adminCtx, beforeStore, now, in)
		if err != nil {
			t.Fatalf("legacy evaluate: %v", err)
		}

		afterDB := mgPolicyEvalFixture()
		afterStore := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: afterDB}}
		svc := NewModelGatewayPolicyService(afterStore, nil, clocktest.New(now))
		afterRes, err := svc.Evaluate(adminCtx, in)
		if err != nil {
			t.Fatalf("batched evaluate: %v", err)
		}

		if !reflect.DeepEqual(afterRes, beforeRes) {
			t.Fatalf("result mismatch: after=%+v before=%+v", afterRes, beforeRes)
		}
		if beforeStore.txs.Load() != 1 || beforeDB.queries.Load() != 3 || beforeStore.rtts.Load() != 5 {
			t.Fatalf("before metrics = tx:%d queries:%d rtts:%d, want 1/3/5",
				beforeStore.txs.Load(), beforeDB.queries.Load(), beforeStore.rtts.Load())
		}
		if len(beforeStore.withScopeScopes) != 1 || beforeStore.withScopeScopes[0].ReadOnly || beforeStore.withScopeScopes[0].RepeatableRead {
			t.Fatalf("before scope = %+v, want RW READ COMMITTED", beforeStore.withScopeScopes)
		}
		if afterStore.txs.Load() != 1 || afterDB.queries.Load() != 3 || afterStore.rtts.Load() != 1 {
			t.Fatalf("after metrics = tx:%d queries:%d rtts:%d, want 1/3/1",
				afterStore.txs.Load(), afterDB.queries.Load(), afterStore.rtts.Load())
		}
		wantAfterScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
		if len(afterStore.batchScopes) != 1 || afterStore.batchScopes[0] != wantAfterScope {
			t.Fatalf("after scope = %+v, want [%+v]", afterStore.batchScopes, wantAfterScope)
		}
	})
}

type mgPolicyEvalBenchDB struct {
	secRaw   []byte
	platRaw  []byte
	policies []sqlc.ModelGatewayPolicy
	queries  atomic.Int64
}

func (d *mgPolicyEvalBenchDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *mgPolicyEvalBenchDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "name: GetTenantSecurityPolicy :one"):
		return mgReadScalarRow[[]byte]{val: d.secRaw}
	case strings.Contains(sql, "name: GetModelGatewaySettings :one"):
		return mgReadScalarRow[[]byte]{val: d.platRaw}
	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func (d *mgPolicyEvalBenchDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	if strings.Contains(sql, "name: ListEnabledModelGatewayPolicies :many") {
		return &mgReadStructRows[sqlc.ModelGatewayPolicy]{items: d.policies}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

type mgPolicyEvalBenchBaseStore struct {
	db   *mgPolicyEvalBenchDB
	txs  atomic.Int64
	rtts atomic.Int64
}

func (s *mgPolicyEvalBenchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *mgPolicyEvalBenchBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.rtts.Add(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.rtts.Add(1) }}))
	s.rtts.Add(1)
	return err
}

func (s *mgPolicyEvalBenchBaseStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.rtts.Add(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.rtts.Add(1) }}))
	s.rtts.Add(1)
	return err
}

func (s *mgPolicyEvalBenchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type mgPolicyEvalBenchBatchStore struct {
	mgPolicyEvalBenchBaseStore
}

func (s *mgPolicyEvalBenchBatchStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	return storetest.RunReadBatch(s.db, func(_ []storetest.CapturedQuery) error {
		s.txs.Add(1)
		s.rtts.Add(1)
		return nil
	}, steps...)
}

func BenchmarkModelGatewayPolicyEvaluate(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	in := EvaluatePolicyInput{
		ModelSlug:  "gpt-4o",
		HasTools:   true,
		PromptText: "contains secret-token",
	}
	fixture := mgPolicyEvalFixture()
	enabled := make([]sqlc.ModelGatewayPolicy, 0, len(fixture.gatewayPolicies))
	for _, p := range fixture.gatewayPolicies {
		if p.TenantID == "tnt_1" && p.Enabled {
			enabled = append(enabled, p)
		}
	}
	slices.SortFunc(enabled, func(a, b sqlc.ModelGatewayPolicy) int {
		if a.Priority != b.Priority {
			if a.Priority < b.Priority {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	makeDB := func() *mgPolicyEvalBenchDB {
		return &mgPolicyEvalBenchDB{
			secRaw:   fixture.securityPolicyRaw["tnt_1"],
			platRaw:  fixture.gatewaySettingsRaw,
			policies: enabled,
		}
	}

	b.Run("before-rw-serial", func(b *testing.B) {
		db := makeDB()
		st := &mgPolicyEvalBenchBatchStore{mgPolicyEvalBenchBaseStore: mgPolicyEvalBenchBaseStore{db: db}}
		b.ReportAllocs()
		b.ResetTimer()
		var n int64
		for b.Loop() {
			n++
			res, err := legacyEvaluateModelGatewayPolicy(ctx, st, now, in)
			if err != nil || res.Result.InjectSystemPrompt == nil {
				b.Fatalf("legacy evaluate failed: res=%+v err=%v", res, err)
			}
		}
		b.StopTimer()
		if n > 0 {
			b.ReportMetric(float64(st.txs.Load())/float64(n), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(n), "queries/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(n), "rtts/op")
		}
	})

	b.Run("after-ro-read-batch", func(b *testing.B) {
		db := makeDB()
		st := &mgPolicyEvalBenchBatchStore{mgPolicyEvalBenchBaseStore: mgPolicyEvalBenchBaseStore{db: db}}
		svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))
		b.ReportAllocs()
		b.ResetTimer()
		var n int64
		for b.Loop() {
			n++
			res, err := svc.Evaluate(ctx, in)
			if err != nil || res.Result.InjectSystemPrompt == nil {
				b.Fatalf("batched evaluate failed: res=%+v err=%v", res, err)
			}
		}
		b.StopTimer()
		if n > 0 {
			b.ReportMetric(float64(st.txs.Load())/float64(n), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(n), "queries/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(n), "rtts/op")
		}
	})

	b.Run("after-ro-fallback", func(b *testing.B) {
		db := makeDB()
		st := &mgPolicyEvalBenchBaseStore{db: db}
		svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))
		b.ReportAllocs()
		b.ResetTimer()
		var n int64
		for b.Loop() {
			n++
			res, err := svc.Evaluate(ctx, in)
			if err != nil || res.Result.InjectSystemPrompt == nil {
				b.Fatalf("fallback evaluate failed: res=%+v err=%v", res, err)
			}
		}
		b.StopTimer()
		if n > 0 {
			b.ReportMetric(float64(st.txs.Load())/float64(n), "txs/op")
			b.ReportMetric(float64(db.queries.Load())/float64(n), "queries/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(n), "rtts/op")
		}
	})
}
