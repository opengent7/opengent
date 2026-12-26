package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/modelgateway/native/chatgpt"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestRebuildPreservesExistingTargetForCustomImageBuildSelection(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const gib = int64(1) << 30
	stopSentinel := errors.New("stop after platform check")
	var queriedTargetID string

	q := sqlc.New(mockExecQueryDB{
		exec: func(string, ...any) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, nil },
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockInstance "):
				inst := sqlc.AgentInstance{
					ID:               "ins_1",
					TenantID:         "tnt_1",
					ProjectID:        "prj_1",
					OwnerID:          "usr_owner",
					State:            string(domain.StateFailed),
					TargetID:         text("tgt_sandbox_existing"),
					RuntimeVersionID: "rtv_old",
					CustomImageID:    text("img_1"),
					CpuMillis:        1000,
					MemoryBytes:      2 * gib,
					DiskBytes:        10 * gib,
				}
				return rolloutStructRow{vals: rolloutStructValues(inst)}
			case strings.Contains(query, "-- name: GetProjectMemberRole "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			case strings.Contains(query, "-- name: GetProject "):
				proj := sqlc.Project{ID: "prj_1", TenantID: "tnt_1", Status: domain.ProjectActive}
				return rolloutStructRow{vals: rolloutStructValues(proj)}
			case strings.Contains(query, "-- name: GetInstanceRecovery "):
				rec := sqlc.InstanceRecovery{InstanceID: "ins_1", TenantID: "tnt_1", SnapshotID: text("snp_1")}
				return rolloutStructRow{vals: rolloutStructValues(rec)}
			case strings.Contains(query, "-- name: GetSnapshot "):
				snap := sqlc.Snapshot{ID: "snp_1", TenantID: "tnt_1", InstanceID: "ins_1", Status: SnapshotAvailable}
				return rolloutStructRow{vals: rolloutStructValues(snap)}
			case strings.Contains(query, "-- name: GetTenant "):
				tn := sqlc.Tenant{ID: "tnt_1", PlanID: "pln_default"}
				return rolloutStructRow{vals: rolloutStructValues(tn)}
			case strings.Contains(query, "-- name: GetPlan "):
				pl := sqlc.Plan{ID: "pln_default", DefaultQuotas: []byte(`{}`)}
				return rolloutStructRow{vals: rolloutStructValues(pl)}
			case strings.Contains(query, "-- name: GetMembershipQuota "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*[]byte) = []byte(`{}`); return nil }}
			case strings.Contains(query, "-- name: InstanceUsage "):
				return funcRow{scan: func(...any) error { return nil }}
			case strings.Contains(query, "-- name: GetRuntimeVersion "):
				rv := sqlc.RuntimeVersion{ID: "rtv_new", Status: domain.RuntimePublished, ImageRef: "reg.test/runtime:new"}
				return rolloutStructRow{vals: rolloutStructValues(rv)}
			case strings.Contains(query, "-- name: GetCustomImage "):
				img := sqlc.CustomImage{ID: "img_1", TenantID: "tnt_1", ProjectID: text("prj_1"), Status: domain.CustomImageActive}
				return rolloutStructRow{vals: rolloutStructValues(img)}
			case strings.Contains(query, "-- name: GetTargetType "):
				queriedTargetID = args[1].(string)
				return instanceErrorRow{err: stopSentinel}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
	})
	svc := &InstanceService{store: txMockStore{q: q}, snapshots: true, clock: fixedClock(now)}
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	_, err := svc.Rebuild(ctx, "ins_1", RebuildInput{RuntimeVersionID: "rtv_new"})
	if !errors.Is(err, stopSentinel) {
		t.Fatalf("Rebuild err = %v, want sentinel after GetTargetType check", err)
	}
	if queriedTargetID != "tgt_sandbox_existing" {
		t.Fatalf("GetTargetType queried target_id=%q, want tgt_sandbox_existing", queriedTargetID)
	}
}

func TestK8sAPIRunnerNoOverlapAndWaitsOnEvictionAndStop(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondStarted := make(chan struct{})
	evictedFinished := make(chan struct{})

	var (
		inFlight   atomic.Int32
		maxOverlap atomic.Int32
		calls      atomic.Int32
	)
	emptyQ := sqlc.New(mockQueryDB{
		query: func(string, ...any) (pgx.Rows, error) { return emptyRows{}, nil },
	})
	runner := NewK8sAPIRunner(&TargetService{store: fullMockStore{q: emptyQ}}, K8sComponentImages{}, time.Second, slog.New(slog.DiscardHandler))
	runner.reconcile = func(ctx context.Context, _ *k8s.Parsed, _ *slog.Logger) error {
		cur := inFlight.Add(1)
		for {
			prev := maxOverlap.Load()
			if cur <= prev || maxOverlap.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)
		switch calls.Add(1) {
		case 1:
			close(firstStarted)
			<-releaseFirst
			return ctx.Err()
		case 2:
			close(secondStarted)
			<-ctx.Done()
			close(evictedFinished)
			return ctx.Err()
		default:
			<-ctx.Done()
			return ctx.Err()
		}
	}

	runner.ensureReconciling("tgt_1", "fp_1", &k8s.Parsed{})
	<-firstStarted
	runner.ensureReconciling("tgt_1", "fp_2", &k8s.Parsed{})

	select {
	case <-secondStarted:
		t.Fatal("replacement reconciler started before previous goroutine exited")
	default:
	}

	close(releaseFirst)
	<-secondStarted
	if got := maxOverlap.Load(); got != 1 {
		t.Fatalf("max concurrent reconcilers = %d, want 1", got)
	}

	if err := runner.Sync(context.Background()); err != nil {
		t.Fatalf("Sync err = %v", err)
	}
	select {
	case <-evictedFinished:
	default:
		t.Fatal("Sync returned before evicted reconciler exited")
	}

	runner.ensureReconciling("tgt_2", "fp_3", &k8s.Parsed{})
	runner.stopAll()
	if got := inFlight.Load(); got != 0 {
		t.Fatalf("inFlight after stopAll = %d, want 0", got)
	}
}

func TestUpdateProviderRejectsInvalidOptionsOnPluginKeySwitch(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	newAPIProv := sqlc.ModelGatewayProvider{
		ID:                        "mgp_ext",
		TenantID:                  "tnt_1",
		PluginKey:                 domain.GatewayPluginNewAPI,
		ProviderKind:              domain.GatewayKindExternal,
		Name:                      "Corp New API",
		InferenceBaseUrl:          "https://proxy.example.com/v1",
		InferenceSecretID:         text("sec_inf"),
		ManagementBaseUrl:         "https://proxy.example.com",
		ManagementSecretID:        text("sec_mgmt"),
		Status:                    domain.GatewayStatusActive,
		Conversion:                domain.GatewayConversionOpenGent,
		ModelSync:                 domain.ModelSyncOff,
		EffortRounding:            domain.EffortRoundInherit,
		ManagementScope:           domain.GatewayManagementScopeNone,
		ReconcileQuotaPerUnit:     true,
		ReconcileScope:            domain.ReconcileScopeCurrentToken,
		RotationDeleteOriginalKey: true,
	}
	db := mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetModelGatewayProviderForUpdate "):
				return funcRow{scan: func(dest ...any) error { return scanProviderRow(newAPIProv, dest...) }}
			case strings.Contains(query, "-- name: GetTenantModelGatewayPluginState "):
				pluginKey := domain.GatewayPluginLiteLLM
				if len(args) > 1 {
					if pk, ok := args[1].(string); ok {
						pluginKey = pk
					}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = "mgpl_ext"
					*dest[1].(*string) = pluginKey
					*dest[2].(*string) = domain.GatewayPluginAllowed
					*dest[3].(*string) = domain.GatewayPluginEnabled
					*dest[4].(*bool) = false
					*dest[5].(*pgtype.Text) = text(domain.GatewayPluginEnabled)
					return nil
				}}
			default:
				return errRow{err: pgx.ErrNoRows}
			}
		},
		query: func(string, ...any) (pgx.Rows, error) { return &d150Rows{}, nil },
		exec:  func(string, ...any) (pgconn.CommandTag, error) { return pgconn.NewCommandTag("OK"), nil },
	}
	svc := NewModelGatewayService(fullMockStore{q: sqlc.New(db)}, audit.NewRecorder(clk), d150TestBox(t)).
		WithModelSync(nil, clk, 0, nil)
	ctx := auth.WithIdentity(gatewayCtx(authz.TenantAdmin), auth.Identity{UserID: "usr_1", SessionID: "ses_1"})

	reconcileQuota := true
	reconcileScope := domain.ReconcileScopeCurrentToken
	infKey := "sk-fresh-inference-key-1234"
	mgmtKey := "sk-fresh-mgmt-key-5678"
	_, err := svc.UpdateProvider(ctx, "mgp_ext", GatewayProviderInput{
		PluginKey:             domain.GatewayPluginLiteLLM,
		InferenceAPIKey:       &infKey,
		ManagementAPIKey:      &mgmtKey,
		ReconcileQuotaPerUnit: &reconcileQuota,
		ReconcileScope:        &reconcileScope,
	})
	if errCode(err) != errs.CodeInvalidArgument {
		t.Fatalf("UpdateProvider(new-api -> litellm with new-api options) err = %v, want INVALID_ARGUMENT", err)
	}
}

func TestRefreshChatGPTAccountTokenPropagatesAuditError(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	box := d150TestBox(t)
	curRaw, err := (chatgpt.Credentials{AccessToken: "at_old", RefreshToken: "rt_old", AccountID: "acct_1"}).MarshalSecretJSON()
	if err != nil {
		t.Fatal(err)
	}
	subBoundDest := "subscription:" + domain.UpstreamChatGPT
	enc, aadVer, err := sealSecretForDestination(box, "tnt_1", "sec_1", string(curRaw), subBoundDest)
	if err != nil {
		t.Fatal(err)
	}
	auditErr := errors.New("audit insert failed")
	now := clk.Now().UTC()
	exp := now.Add(time.Hour)
	q := sqlc.New(mockExecQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetSubscriptionAccountForUpdate "):
				row := sqlc.GetSubscriptionAccountForUpdateRow{
					ID:                     "acc_1",
					TenantID:               "tnt_1",
					ProviderID:             "mgp_1",
					SecretID:               text("sec_1"),
					ExternalAccountRef:     "acct_1",
					AccountLabel:           "main",
					AuthKind:               domain.AccountAuthOAuthSubscription,
					Status:                 domain.AccountStatusActive,
					UpstreamProvider:       domain.UpstreamChatGPT,
					SecretValueEnc:         enc,
					SecretBoundDestination: subBoundDest,
					SecretAadVersion:       aadVer,
				}
				return rolloutStructRow{vals: rolloutStructValues(row)}
			case strings.Contains(query, "-- name: UpdateSecret "):
				return rolloutStructRow{vals: rolloutStructValues(sqlc.Secret{ID: "sec_1", TenantID: "tnt_1"})}
			case strings.Contains(query, "-- name: UpdateSubscriptionAccountTokenMeta "):
				acc := sqlc.ModelGatewayAccount{
					ID: "acc_1", TenantID: "tnt_1", ProviderID: "mgp_1",
					AuthKind: domain.AccountAuthOAuthSubscription, ExternalAccountRef: "acct_1",
				}
				return rolloutStructRow{vals: rolloutStructValues(acc)}
			default:
				t.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: InsertAuditLog ") {
				return pgconn.CommandTag{}, auditErr
			}
			return pgconn.NewCommandTag("OK 1"), nil
		},
	})
	svc := &CredentialService{store: fullMockStore{q: q}, box: box, audit: audit.NewRecorder(clk)}
	_, _, _, err = svc.RefreshChatGPTAccountToken(context.Background(), "tnt_1", "mgp_1", "acc_1", "at_old", "expired",
		func(context.Context, chatgpt.Credentials, string) (chatgpt.Credentials, bool, error) {
			return chatgpt.Credentials{AccessToken: "at_new", RefreshToken: "rt_new", AccountID: "acct_1", ExpiresAt: &exp}, false, nil
		})
	if !errors.Is(err, auditErr) {
		t.Fatalf("RefreshChatGPTAccountToken err = %v, want %v", err, auditErr)
	}
}

func TestReconcileNonUpgradingRowMarksAppliedWithSucceededRolloutOp(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var updatedStatus, updatedReason string
	op := sqlc.Operation{
		ID:                "op_1",
		TenantID:          "tnt_1",
		InstanceID:        "ins_1",
		Type:              lifecycle.OpStart,
		Status:            lifecycle.OpStatusSucceeded,
		AppliedRolloutID:  text("rro_1"),
		AppliedRolloutSeq: pgtype.Int8{Int64: 3, Valid: true},
		EnsureDispatched:  true,
		CreatedAt:         ts(now),
		FinishedAt:        ts(now),
	}
	q := sqlc.New(mockExecQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetAppliedRolloutOperation ") {
				return rolloutStructRow{vals: rolloutStructValues(op)}
			}
			t.Fatalf("unexpected QueryRow: %s", query)
			return nil
		},
		exec: func(query string, args ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: UpdateRuntimeRolloutInstanceStateAndSeq ") {
				updatedStatus = args[0].(string)
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}
			if strings.Contains(query, "-- name: InsertAuditLog ") {
				var p map[string]any
				if raw, ok := args[10].([]byte); ok {
					_ = json.Unmarshal(raw, &p)
					if reason, ok := p["reason"].(string); ok {
						updatedReason = reason
					}
				}
				return pgconn.NewCommandTag("INSERT 1"), nil
			}
			t.Fatalf("unexpected Exec: %s", query)
			return pgconn.CommandTag{}, nil
		},
	})
	svc := &RuntimeRolloutService{audit: audit.NewRecorder(fixedClock(now))}
	r := sqlc.RuntimeRollout{ID: "rro_1", RuntimeVersionID: "rtv_target"}
	tr := sqlc.RuntimeRolloutInstance{
		TenantID: "tnt_1", RolloutID: "rro_1", InstanceID: "ins_1",
		Status: "waiting_image", AppliedMutationSeq: 3, OperationID: text("op_1"),
	}
	inst := sqlc.AgentInstance{
		ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateFailed),
		RuntimeVersionID: "rtv_target", LastRuntimeRolloutID: "rro_1",
		RuntimeVersionMutationSeq: 3, LastEnsureOpID: text("op_1"),
	}
	if err := svc.reconcileNonUpgradingRow(context.Background(), q, r, tr, inst); err != nil {
		t.Fatalf("reconcileNonUpgradingRow err = %v", err)
	}
	if updatedStatus != "applied" || updatedReason != "runtime_applied" {
		t.Fatalf("status=%q reason=%q, want applied/runtime_applied", updatedStatus, updatedReason)
	}
}

func TestBuildLogReaderReadRemapsLoadImageNotFoundAndPropagatesOtherErrors(t *testing.T) {
	dbErr := errors.New("db connection dropped")
	for _, tc := range []struct {
		name     string
		imageErr error
		wantCode errs.Code
		wantRes  string
		wantErr  error
	}{
		{name: "not found remapped to custom image build", imageErr: pgx.ErrNoRows, wantCode: errs.CodeNotFound, wantRes: "custom image build"},
		{name: "non-not-found error preserved", imageErr: dbErr, wantErr: dbErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sqlc.New(mockQueryDB{
				queryRow: func(query string, _ ...any) pgx.Row {
					switch {
					case strings.Contains(query, "-- name: GetActiveSessionUserWithExpiry "):
						row := sqlc.GetActiveSessionUserWithExpiryRow{
							ID:               "usr_1",
							Status:           "active",
							SessionExpiresAt: ts(time.Now().Add(time.Hour)),
						}
						return rolloutStructRow{vals: rolloutStructValues(row)}
					case strings.Contains(query, "-- name: GetCustomImageBuild "):
						b := sqlc.CustomImageBuild{ID: "cib_1", TenantID: "tnt_1", CustomImageID: "img_1"}
						return rolloutStructRow{vals: rolloutStructValues(b)}
					case strings.Contains(query, "-- name: GetCustomImage "):
						return instanceErrorRow{err: tc.imageErr}
					default:
						t.Fatalf("unexpected QueryRow: %s", query)
						return nil
					}
				},
			})
			id := auth.Identity{UserID: "usr_1", SessionID: "ses_1"}
			reader := &BuildLogReader{
				store: fullMockStore{q: q}, tenantID: "tnt_1", buildID: "cib_1", identity: id, hasIdentity: true,
			}
			ctx := auth.WithIdentity(context.Background(), id)
			ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

			_, err := reader.Read(ctx, 0, 10)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Read err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			e := errs.From(err)
			if e.Code != tc.wantCode || e.Details["resource"] != tc.wantRes {
				t.Fatalf("Read err = %v (code=%q details=%v), want %q / %q", err, e.Code, e.Details, tc.wantCode, tc.wantRes)
			}
		})
	}
}

func TestSystemCreateActorIDMatchesEphemeralOwnerKind(t *testing.T) {
	if got := systemCreateActorID(CreateInstanceInput{ephemeralLease: &ephemeralLeaseSpec{ownerKind: domain.EphemeralOwnerAgentEval}}); got != "agent-eval" {
		t.Fatalf("agent_eval actorID = %q, want agent-eval", got)
	}
	if got := systemCreateActorID(CreateInstanceInput{ephemeralLease: &ephemeralLeaseSpec{ownerKind: domain.EphemeralOwnerRuntimeVerification}}); got != "runtime-verification" {
		t.Fatalf("runtime_verification actorID = %q, want runtime-verification", got)
	}
	if got := systemCreateActorID(CreateInstanceInput{}); got != "runtime-verification" {
		t.Fatalf("default system actorID = %q, want runtime-verification", got)
	}
}

func TestTestPIIMaskingChecksAuthzBeforeInputAndClientAvailability(t *testing.T) {
	svc := &ModelRouteGroupService{store: fullMockStore{q: sqlc.New(mockQueryDB{})}}
	memberCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_1"})
	memberCtx = tenant.With(memberCtx, tenant.Scope{TenantID: "tnt_1", Role: authz.Member})

	badCfg := &domain.PIIMaskingConfig{CustomTerms: []string{strings.Repeat("x", 500)}}
	for _, tc := range []struct {
		name string
		text string
		cfg  *domain.PIIMaskingConfig
	}{
		{name: "empty text", text: ""},
		{name: "oversized text", text: strings.Repeat("a", domain.MaxPIITestTextBytes+1)},
		{name: "invalid config", text: "hello", cfg: badCfg},
		{name: "nil pii client", text: "hello"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.TestPIIMasking(memberCtx, tc.text, tc.cfg)
			if errCode(err) != errs.CodePermissionDenied {
				t.Fatalf("TestPIIMasking(%s) err = %v (code=%q), want PERMISSION_DENIED", tc.name, err, errCode(err))
			}
		})
	}
}

type otlpAuditFailStore struct {
	q        *sqlc.Queries
	auditErr error
}

func (s otlpAuditFailStore) Queries() *sqlc.Queries { return s.q }
func (s otlpAuditFailStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
}

func (s otlpAuditFailStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
}

func (s otlpAuditFailStore) WithScopeTx(context.Context, store.Scope, func(*sqlc.Queries, pgx.Tx) error) error {
	return s.auditErr
}

func TestOTLPExporterTestPropagatesAuditError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	auditErr := errors.New("audit write failed")
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetTenantOTLPExporter ") {
				row := sqlc.TenantOtlpExporter{
					ID: "otx_1", TenantID: "tnt_1", Name: "test", Endpoint: srv.URL + "/v1/traces", Enabled: true,
				}
				return rolloutStructRow{vals: rolloutStructValues(row)}
			}
			t.Fatalf("unexpected QueryRow: %s", query)
			return nil
		},
	})
	svc := NewOTLPExporterService(otlpAuditFailStore{q: q, auditErr: auditErr}, audit.NewRecorder(clocktest.New(time.Unix(1_800_000_000, 0))), d150TestBox(t), slog.New(slog.DiscardHandler))
	svc.httpClient = srv.Client()

	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin"})
	ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin})

	_, err := svc.Test(ctx, "otx_1")
	if !errors.Is(err, auditErr) {
		t.Fatalf("OTLPExporterService.Test err = %v, want %v", err, auditErr)
	}
}
