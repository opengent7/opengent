package http

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type fakeIdempotencyStore struct {
	cached      *service.CachedHTTPResponse
	reserveErr  error
	completeErr error
	completed   *service.CachedHTTPResponse
	completeCtx error
	replays     int
	reserves    int
}

func (f *fakeIdempotencyStore) Reserve(context.Context, string, string, string, string) (*service.CachedHTTPResponse, error) {
	f.reserves++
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
	engine.Use(idempotencyWrites(store, logger, ops, writeError))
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
