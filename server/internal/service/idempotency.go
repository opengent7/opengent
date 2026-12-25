package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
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

type CachedHTTPResponse struct {
	Status int         `json:"status"`
	Header http.Header `json:"header"`
	Body   []byte      `json:"body"`
}

type HTTPIdempotencyService struct {
	store Store
	box   *secret.Box
	clock clock.Clock
	audit *audit.Recorder

	mu               sync.Mutex
	pendingSnapshots map[string]pendingAuthSnapshot
}

type pendingAuthSnapshot struct {
	snap      authorizationSnapshot
	createdAt time.Time
}

type projectRoleSnapshot struct {
	ProjectID string `json:"project_id"`
	Role      string `json:"role"`
}

type authorizationSnapshot struct {
	SuperAdmin   bool                  `json:"super_admin"`
	TenantRole   string                `json:"tenant_role"`
	ProjectRoles []projectRoleSnapshot `json:"project_roles"`
}

func (s authorizationSnapshot) fingerprint() (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func (s authorizationSnapshot) isMonotonicAdditionFrom(before authorizationSnapshot) bool {
	if s.SuperAdmin != before.SuperAdmin || s.TenantRole != before.TenantRole {
		return false
	}
	if len(s.ProjectRoles) < len(before.ProjectRoles) {
		return false
	}
	afterRoles := make(map[string]string, len(s.ProjectRoles))
	for _, r := range s.ProjectRoles {
		afterRoles[r.ProjectID] = r.Role
	}
	for _, r := range before.ProjectRoles {
		if afterRoles[r.ProjectID] != r.Role {
			return false
		}
	}
	return true
}

func NewHTTPIdempotencyService(s Store, box *secret.Box, c clock.Clock, rec *audit.Recorder) *HTTPIdempotencyService {
	return &HTTPIdempotencyService{
		store:            s,
		box:              box,
		clock:            c,
		audit:            rec,
		pendingSnapshots: map[string]pendingAuthSnapshot{},
	}
}

func (s *HTTPIdempotencyService) savePendingSnapshot(key string, snap authorizationSnapshot, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pendingSnapshots == nil {
		s.pendingSnapshots = map[string]pendingAuthSnapshot{}
	}
	if len(s.pendingSnapshots) >= 1024 {
		cutoff := now.Add(-10 * time.Minute)
		for k, v := range s.pendingSnapshots {
			if v.createdAt.Before(cutoff) {
				delete(s.pendingSnapshots, k)
			}
		}
	}
	s.pendingSnapshots[key] = pendingAuthSnapshot{snap: snap, createdAt: now}
}

func (s *HTTPIdempotencyService) takePendingSnapshot(key string) (authorizationSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.pendingSnapshots[key]
	if ok {
		delete(s.pendingSnapshots, key)
	}
	return entry.snap, ok
}

func (s *HTTPIdempotencyService) Reserve(ctx context.Context, tenantID, userID, key, fingerprint string) (*CachedHTTPResponse, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "idempotency response encryption is not configured")
	}
	var cached *CachedHTTPResponse
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		now := s.clock.Now()
		if err := q.DeleteExpiredHTTPIdempotency(ctx, sqlc.DeleteExpiredHTTPIdempotencyParams{
			TenantID: tenantID, UserID: userID, IdempotencyKey: key, Now: ts(now),
		}); err != nil {
			return err
		}
		snap, err := captureAuthorizationSnapshot(ctx, q, tenantID, userID)
		if err != nil {
			return err
		}
		authorizationFingerprint, err := snap.fingerprint()
		if err != nil {
			return err
		}
		n, err := q.CreateHTTPIdempotency(ctx, sqlc.CreateHTTPIdempotencyParams{
			TenantID: tenantID, UserID: userID, IdempotencyKey: key, RequestFingerprint: fingerprint,
			AuthorizationFingerprint: authorizationFingerprint, ExpiresAt: ts(now.Add(httpIdempotencyWindow)),
		})
		if err != nil {
			return err
		}
		if n == 1 {
			s.savePendingSnapshot(idempotencyPurpose(tenantID, userID, key), snap, now)
			return nil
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

func captureAuthorizationSnapshot(ctx context.Context, q *sqlc.Queries, tenantID, userID string) (authorizationSnapshot, error) {
	var snapshot authorizationSnapshot
	if identity, ok := auth.FromContext(ctx); ok {
		snapshot.SuperAdmin = identity.IsSuperAdmin
	}
	if scope, ok := tenant.FromContext(ctx); ok {
		snapshot.TenantRole = scope.ActorRole()
	}
	if tenantID != "" {
		rows, err := q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: tenantID, UserID: userID})
		if err != nil {
			return authorizationSnapshot{}, err
		}
		for _, row := range rows {
			snapshot.ProjectRoles = append(snapshot.ProjectRoles, projectRoleSnapshot{ProjectID: row.ProjectID, Role: row.Role})
		}
		sort.Slice(snapshot.ProjectRoles, func(i, j int) bool {
			return snapshot.ProjectRoles[i].ProjectID < snapshot.ProjectRoles[j].ProjectID
		})
	}
	return snapshot, nil
}

func (s *HTTPIdempotencyService) Complete(ctx context.Context, tenantID, userID, key, fingerprint string, response CachedHTTPResponse) error {
	purpose := idempotencyPurpose(tenantID, userID, key)
	beforeSnap, hasBefore := s.takePendingSnapshot(purpose)
	raw, err := json.Marshal(response)
	if err != nil {
		return err
	}
	ciphertext, err := s.box.Seal(raw, purpose)
	if err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		updatedAuthFingerprint := ""
		if hasBefore && response.Status >= http.StatusOK && response.Status < http.StatusMultipleChoices {
			afterSnap, err := captureAuthorizationSnapshot(ctx, q, tenantID, userID)
			if err != nil {
				return err
			}
			if afterSnap.isMonotonicAdditionFrom(beforeSnap) {
				updatedAuthFingerprint, err = afterSnap.fingerprint()
				if err != nil {
					return err
				}
			}
		}
		n, err := q.CompleteHTTPIdempotency(ctx, sqlc.CompleteHTTPIdempotencyParams{
			ResponseCiphertext:       ciphertext,
			AuthorizationFingerprint: updatedAuthFingerprint,
			TenantID:                 tenantID,
			UserID:                   userID,
			IdempotencyKey:           key,
			RequestFingerprint:       fingerprint,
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

func (s *HTTPIdempotencyService) RecordReplay(ctx context.Context, tenantID, userID string, entry audit.Entry) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		entry.Params = map[string]any{"idempotent_replay": true}
		return s.audit.Record(ctx, q, entry)
	})
}

func idempotencyPurpose(tenantID, userID, key string) string {
	return "http_idempotency:" + tenantID + ":" + userID + ":" + key
}
