package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const httpIdempotencyWindow = 24 * time.Hour

// CachedHTTPResponse 是通用写接口可安全重放的完整响应。
type CachedHTTPResponse struct {
	Status int         `json:"status"`
	Header http.Header `json:"header"`
	Body   []byte      `json:"body"`
}

// HTTPIdempotencyService 持久化通用写接口的幂等预约与加密响应。
type HTTPIdempotencyService struct {
	store Store
	box   *secret.Box
	clock clock.Clock
	audit *audit.Recorder
}

// NewHTTPIdempotencyService 创建通用 HTTP 幂等服务。
func NewHTTPIdempotencyService(s Store, box *secret.Box, c clock.Clock, rec *audit.Recorder) *HTTPIdempotencyService {
	return &HTTPIdempotencyService{store: s, box: box, clock: c, audit: rec}
}

// Reserve 新建预约；已有完成记录时返回其响应，正在执行或请求内容不一致时返回 CONFLICT。
func (s *HTTPIdempotencyService) Reserve(ctx context.Context, tenantID, userID, key, fingerprint string) (*CachedHTTPResponse, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "idempotency response encryption is not configured")
	}
	var cached *CachedHTTPResponse
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		now := s.clock.Now()
		if err := q.DeleteExpiredHTTPIdempotency(ctx, sqlc.DeleteExpiredHTTPIdempotencyParams{
			TenantID: tenantID, UserID: userID, Now: ts(now),
		}); err != nil {
			return err
		}
		authorizationFingerprint, err := currentAuthorizationFingerprint(ctx, q, tenantID, userID)
		if err != nil {
			return err
		}
		n, err := q.CreateHTTPIdempotency(ctx, sqlc.CreateHTTPIdempotencyParams{
			TenantID: tenantID, UserID: userID, IdempotencyKey: key, RequestFingerprint: fingerprint,
			AuthorizationFingerprint: authorizationFingerprint, ExpiresAt: ts(now.Add(httpIdempotencyWindow)),
		})
		if err != nil || n == 1 {
			return err
		}
		r, err := q.GetHTTPIdempotency(ctx, sqlc.GetHTTPIdempotencyParams{TenantID: tenantID, UserID: userID, IdempotencyKey: key})
		if err != nil {
			return err
		}
		if r.RequestFingerprint != fingerprint {
			return errs.New(errs.CodeConflict, "Idempotency-Key was already used for a different request").WithDetails(map[string]any{"field": "Idempotency-Key"})
		}
		if r.AuthorizationFingerprint != authorizationFingerprint {
			return errs.New(errs.CodeConflict, "authorization changed since this Idempotency-Key was first used").
				WithDetails(map[string]any{"field": "Idempotency-Key", "status": "authorization_changed"})
		}
		if r.Status != "completed" {
			return errs.New(errs.CodeConflict, "a request with this Idempotency-Key is still in progress").WithDetails(map[string]any{"field": "Idempotency-Key", "status": "pending"})
		}
		plain, err := s.box.Open(r.ResponseCiphertext, idempotencyPurpose(tenantID, userID, key))
		if err != nil {
			return fmt.Errorf("decrypt idempotent response: %w", err)
		}
		var response CachedHTTPResponse
		if err := json.Unmarshal(plain, &response); err != nil {
			return fmt.Errorf("decode idempotent response: %w", err)
		}
		cached = &response
		return nil
	})
	return cached, err
}

func currentAuthorizationFingerprint(ctx context.Context, q *sqlc.Queries, tenantID, userID string) (string, error) {
	type projectRole struct {
		ProjectID string `json:"project_id"`
		Role      string `json:"role"`
	}
	snapshot := struct {
		SuperAdmin   bool          `json:"super_admin"`
		TenantRole   string        `json:"tenant_role"`
		ProjectRoles []projectRole `json:"project_roles"`
	}{}
	if identity, ok := auth.FromContext(ctx); ok {
		snapshot.SuperAdmin = identity.IsSuperAdmin
	}
	if scope, ok := tenant.FromContext(ctx); ok {
		snapshot.TenantRole = scope.ActorRole()
	}
	if tenantID != "" {
		rows, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: tenantID, UserID: userID})
		if err != nil {
			return "", err
		}
		for _, row := range rows {
			snapshot.ProjectRoles = append(snapshot.ProjectRoles, projectRole{ProjectID: row.ProjectID, Role: row.Role})
		}
		sort.Slice(snapshot.ProjectRoles, func(i, j int) bool {
			return snapshot.ProjectRoles[i].ProjectID < snapshot.ProjectRoles[j].ProjectID
		})
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

// Complete 加密并保存首次请求的响应。失败时预约保持 pending，避免客户端误判可以安全重试。
func (s *HTTPIdempotencyService) Complete(ctx context.Context, tenantID, userID, key, fingerprint string, response CachedHTTPResponse) error {
	raw, err := json.Marshal(response)
	if err != nil {
		return err
	}
	ciphertext, err := s.box.Seal(raw, idempotencyPurpose(tenantID, userID, key))
	if err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		n, err := q.CompleteHTTPIdempotency(ctx, sqlc.CompleteHTTPIdempotencyParams{
			ResponseCiphertext: ciphertext, TenantID: tenantID, UserID: userID,
			IdempotencyKey: key, RequestFingerprint: fingerprint,
		})
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("idempotency reservation is no longer pending")
		}
		return nil
	})
}

// RecordReplay 为重放请求写审计，避免把重放误报为未审计写操作。
func (s *HTTPIdempotencyService) RecordReplay(ctx context.Context, tenantID, userID string, entry audit.Entry) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		entry.Params = map[string]any{"idempotent_replay": true}
		return s.audit.Record(ctx, q, entry)
	})
}

func idempotencyPurpose(tenantID, userID, key string) string {
	return "http_idempotency:" + tenantID + ":" + userID + ":" + key
}
