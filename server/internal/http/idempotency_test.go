package http

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var testFingerprintKey = []byte("0123456789abcdef0123456789abcdef")

type fakeIdempotencyStore struct {
	fingerprint string
	cached      *service.CachedHTTPResponse
	reserveErr  error
	completeErr error
	completed   *service.CachedHTTPResponse
	completeCtx error
	replays     int
	reserves    int
}

func (f *fakeIdempotencyStore) Reserve(_ context.Context, _, _, _, fingerprint string) (*service.CachedHTTPResponse, error) {
	f.reserves++
	f.fingerprint = fingerprint
	return f.cached, f.reserveErr
}

func (f *fakeIdempotencyStore) Complete(ctx context.Context, _, _, _, _ string, response service.CachedHTTPResponse) error {
	f.completed = &response
	f.completeCtx = ctx.Err()
	return f.completeErr
}

func (f *fakeIdempotencyStore) RecordReplay(context.Context, string, string, audit.Entry) error {
	f.replays++
	return nil
}

func TestRequestFingerprintIsKeyedHMAC(t *testing.T) {
	req := func(path, body string) (*http.Request, []byte) {
		return httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)), []byte(body)
	}
	r, body := req("/api/v1/targets?x=1", `{"ssh_password":"hunter2"}`)
	got := requestFingerprint(testFingerprintKey, r, body)

	plain := sha256.New()
	_, _ = io.WriteString(plain, "POST\n/api/v1/targets\nx=1\n")
	_, _ = plain.Write(body)
	if got == fmt.Sprintf("%x", plain.Sum(nil)) {
		t.Fatal("fingerprint must not be the unkeyed SHA-256 of the request")
	}
	mac := hmac.New(sha256.New, testFingerprintKey)
	_, _ = io.WriteString(mac, "POST\n/api/v1/targets\nx=1\n")
	_, _ = mac.Write(body)
	if want := fmt.Sprintf("%x", mac.Sum(nil)); got != want {
		t.Fatalf("fingerprint = %s, want HMAC-SHA256 %s", got, want)
	}
	if again := requestFingerprint(testFingerprintKey, r, body); again != got {
		t.Fatalf("fingerprint is not stable: %s != %s", again, got)
	}
	otherKey := bytes.Repeat([]byte{0x42}, 32)
	if other := requestFingerprint(otherKey, r, body); other == got {
		t.Fatal("different keys must yield different fingerprints")
	}
	for _, tc := range []struct{ path, body string }{
		{"/api/v1/targets?x=1", `{"ssh_password":"hunter3"}`},
		{"/api/v1/targets?x=2", `{"ssh_password":"hunter2"}`},
		{"/api/v1/projects?x=1", `{"ssh_password":"hunter2"}`},
	} {
		r2, b2 := req(tc.path, tc.body)
		if requestFingerprint(testFingerprintKey, r2, b2) == got {
			t.Fatalf("%s %s: different requests must yield different fingerprints", tc.path, tc.body)
		}
	}
}

func TestIdempotencyPassesKeyedFingerprintToStore(t *testing.T) {
	store := &fakeIdempotencyStore{}
	rec := serveIdempotentWrite(t, store)
	if rec.Code != http.StatusCreated {
		t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
	}
	r := httptest.NewRequest(http.MethodPost, "/widgets", nil)
	if want := requestFingerprint(testFingerprintKey, r, []byte(`{"name":"one"}`)); store.fingerprint != want {
		t.Fatalf("stored fingerprint = %q, want %q", store.fingerprint, want)
	}
}

func TestIdempotencyWithoutFingerprintKeyIsUnavailable(t *testing.T) {
	store := &fakeIdempotencyStore{}
	rec := serveIdempotentOperationKey(context.Background(), t, store, "CreateWidget", nil)
	if rec.Code != http.StatusServiceUnavailable || store.reserves != 0 {
		t.Fatalf("response = %d %q, reserves=%d", rec.Code, rec.Body.String(), store.reserves)
	}
}

func TestIdempotencyBuffersSuccessUntilCompletion(t *testing.T) {
	store := &fakeIdempotencyStore{completeErr: errors.New("database unavailable")}
	rec := serveIdempotentWrite(t, store)
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "created") {
		t.Fatalf("response = %d %q, want only 503 error", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Location") != "" {
		t.Fatalf("successful response header leaked after completion failure: %v", rec.Header())
	}
	if store.completed == nil || store.completed.Status != http.StatusCreated || string(store.completed.Body) != `{"result":"created"}` {
		t.Fatalf("captured response: %+v", store.completed)
	}
}

func TestIdempotencyReplaysCachedResponseAndAudits(t *testing.T) {
	store := &fakeIdempotencyStore{cached: &service.CachedHTTPResponse{
		Status: http.StatusCreated,
		Header: http.Header{"Content-Type": {"application/json"}, "Location": {"/created"}},
		Body:   []byte(`{"result":"created"}`),
	}}
	rec := serveIdempotentWrite(t, store)
	if rec.Code != http.StatusCreated || rec.Header().Get("Idempotent-Replayed") != "true" || rec.Header().Get("Location") != "/created" {
		t.Fatalf("response = %d %q, headers %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if store.replays != 1 || store.completed != nil {
		t.Fatalf("replays=%d completed=%v", store.replays, store.completed)
	}
}

func TestIdempotencyCompletionSurvivesClientCancellation(t *testing.T) {
	store := &fakeIdempotencyStore{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := serveIdempotentWriteContext(ctx, t, store)
	if rec.Code != http.StatusCreated || store.completed == nil {
		t.Fatalf("response = %d %q, completed=%v", rec.Code, rec.Body.String(), store.completed)
	}
	if store.completeCtx != nil {
		t.Fatalf("completion inherited client cancellation: %v", store.completeCtx)
	}
}

func TestIdempotencyNeverCachesCredentialResponses(t *testing.T) {
	for _, operation := range []string{
		"CreateTenant",
		"ConnectInstance",
		"CreateGatewayTicket",
		"CreateRegistrationToken",
		"CreateNativeAuthorization",
		"CreateMyAPIToken",
		"CreateServiceAccountKey",
		"ConnectBreakGlassGrant",
		"OpenInstancePreview",
		"OpenInstanceIde",
		"CreateMyModelKey",
		"RotateMyModelKey",
		"StartModelGatewayDeviceSignin",
		"RefreshModelGatewayAccountUsage",
		"CheckModelGatewayProviderManagement",
		"SyncModelGatewayProviderBackendCosts",
		"SyncModelGatewayProviderModels",
		"SyncAgentUpstreamVersions",
	} {
		t.Run(operation, func(t *testing.T) {
			store := &fakeIdempotencyStore{cached: &service.CachedHTTPResponse{
				Status: http.StatusCreated,
				Body:   []byte(`{"secret":"cached"}`),
			}}
			rec := serveIdempotentOperation(t, store, operation)
			if rec.Code != http.StatusCreated || rec.Header().Get("Idempotent-Replayed") != "" ||
				rec.Body.String() != `{"result":"created"}` {
				t.Fatalf("response = %d %q, headers %v", rec.Code, rec.Body.String(), rec.Header())
			}
			if store.reserves != 0 || store.completed != nil || store.replays != 0 {
				t.Fatalf("credential response touched idempotency store: reserves=%d completed=%v replays=%d",
					store.reserves, store.completed, store.replays)
			}
		})
	}
}

func serveIdempotentWrite(t *testing.T, store IdempotencyStore) *httptest.ResponseRecorder {
	return serveIdempotentWriteContext(context.Background(), t, store)
}

func serveIdempotentWriteContext(requestContext context.Context, t *testing.T, store IdempotencyStore) *httptest.ResponseRecorder {
	return serveIdempotentOperationContext(requestContext, t, store, "CreateWidget")
}

func serveIdempotentOperation(t *testing.T, store IdempotencyStore, operationName string) *httptest.ResponseRecorder {
	return serveIdempotentOperationContext(context.Background(), t, store, operationName)
}

func serveIdempotentOperationContext(
	requestContext context.Context,
	t *testing.T,
	store IdempotencyStore,
	operationName string,
) *httptest.ResponseRecorder {
	return serveIdempotentOperationKey(requestContext, t, store, operationName, testFingerprintKey)
}

func serveIdempotentOperationKey(
	requestContext context.Context,
	t *testing.T,
	store IdempotencyStore,
	operationName string,
	fingerprintKey []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		ctx := auth.WithIdentity(c.Request.Context(), auth.Identity{UserID: "usr_test"})
		ctx = tenant.With(ctx, tenant.Scope{TenantID: "tnt_test", Role: "tenant_admin"})
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	writeError := func(c *gin.Context, _ *slog.Logger, err *errs.Error) {
		c.AbortWithStatusJSON(err.Status(), err.ToBody("req_test"))
	}
	ops := map[string]operation{operationName: {
		id: "createWidget", route: http.MethodPost + " /widgets", write: true, resourceType: "widget",
	}}
	engine.Use(idempotencyWrites(store, fingerprintKey, logger, ops, writeError))
	engine.POST("/widgets", func(c *gin.Context) {
		c.Header("Location", "/created")
		c.Data(http.StatusCreated, "application/json", []byte(`{"result":"created"}`))
	})

	req := httptest.NewRequest(http.MethodPost, "/widgets", strings.NewReader(`{"name":"one"}`)).WithContext(requestContext)
	req.Header.Set(idempotencyHeader, "key-one")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func TestRegateEnvironmentOnReplay(t *testing.T) {
	decode := func(t *testing.T, body []byte) map[string]json.RawMessage {
		t.Helper()
		var doc map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(body, &doc))
		return doc
	}
	nested := `{"instance":{"id":"ins_1","desired_state":"running","disk_bytes":9007199254740993,"environment_id":"x",` +
		`"environment_id_status":"applied","environment_id_pending":false},"operation":{"id":"op_1"}}`
	got := regateEnvironment(service.CachedHTTPResponse{Status: http.StatusAccepted, Header: http.Header{"Content-Length": {"1"}}, Body: []byte(nested)})
	inst := decode(t, decode(t, got.Body)["instance"])
	require.JSONEq(t, `"confirming"`, string(inst["environment_id_status"]))
	require.JSONEq(t, `true`, string(inst["environment_id_pending"]))
	require.JSONEq(t, `"x"`, string(inst["environment_id"]))
	require.Equal(t, "9007199254740993", string(inst["disk_bytes"]))
	require.Empty(t, got.Header.Get("Content-Length"))

	legacy := `{"id":"ins_01j9z3k6x8q2w5e7r9t1y3u5i7","desired_state":"running","labels":{"environment_id_pending":"blue"}}`
	top := decode(t, regateEnvironment(service.CachedHTTPResponse{Status: http.StatusOK, Body: []byte(legacy)}).Body)
	require.JSONEq(t, `"ea59a095-3a71-56f1-bba3-3f5fb120672c"`, string(top["environment_id"]))
	require.JSONEq(t, `"confirming"`, string(top["environment_id_status"]))
	require.JSONEq(t, `true`, string(top["environment_id_pending"]))
	require.JSONEq(t, `{"environment_id_pending":"blue"}`, string(top["labels"]), "other maps must not be rewritten")

	for _, body := range []string{
		`{"id":"tgt_1","labels":{"environment_id_pending":"blue"},"note":"ins_x"}`,
		`{"items":[{"id":"ins_1","desired_state":"running","environment_id_pending":false}]}`,
	} {
		out := regateEnvironment(service.CachedHTTPResponse{Status: http.StatusOK, Body: []byte(body)})
		require.Equal(t, body, string(out.Body))
	}
}
