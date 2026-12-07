package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

const (
	ActorUser           = "user"
	ActorServiceAccount = "service_account"
	ActorSystem         = "system"
)

const (
	ResultSuccess = "success"
	ResultFailure = "failure"
)

type Writer interface {
	InsertAuditLog(ctx context.Context, arg sqlc.InsertAuditLogParams) error
}

type idempotentWriter interface {
	InsertAuditLogIdempotent(ctx context.Context, arg sqlc.InsertAuditLogIdempotentParams) error
}

// 指定 ID 时经 ON CONFLICT (id) DO NOTHING 支持幂等重试；Params 严禁含凭证明文。
type Entry struct {
	ID           string
	TenantID     string
	ActorType    string
	ActorID      string
	ActorRole    string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
	Result       string
}

type Recorder struct {
	clock clock.Clock
}

func NewRecorder(c clock.Clock) *Recorder { return &Recorder{clock: c} }

func (r *Recorder) Record(ctx context.Context, w Writer, e Entry) error {
	if e.ActorType == "" {
		e.ActorType = ActorSystem
		e.ActorID = "system"
		if id, ok := auth.FromContext(ctx); ok {
			e.ActorType, e.ActorID = ActorUser, id.UserID
			if id.IsServiceAccount() {
				e.ActorType = ActorServiceAccount
			}
		}
	}
	if e.Result == "" {
		e.Result = ResultSuccess
	}
	if sc, ok := tenant.FromContext(ctx); ok {
		if e.TenantID == "" {
			e.TenantID = sc.TenantID
		}
		if e.ActorRole == "" && (e.ActorType == ActorUser || e.ActorType == ActorServiceAccount) {
			e.ActorRole = sc.ActorRole()
		}
	} else if id, ok := auth.FromContext(ctx); ok && id.IsSuperAdmin && e.ActorRole == "" && e.ActorType == ActorUser {
		e.ActorRole = "super_admin"
	}
	if id, ok := auth.FromContext(ctx); ok && id.TokenID != "" && e.ActorType != ActorSystem && e.ActorID == id.UserID {
		merged := make(map[string]any, len(e.Params)+1)
		for k, v := range e.Params {
			merged[k] = v
		}
		merged["api_token_id"] = id.TokenID
		e.Params = merged
	}
	params := []byte("{}")
	if len(e.Params) > 0 {
		var err error
		if params, err = json.Marshal(e.Params); err != nil {
			return fmt.Errorf("encode audit params: %w", err)
		}
	}
	ci := clientinfo.From(ctx)
	var err error
	if e.ID != "" {
		if iw, ok := w.(idempotentWriter); ok {
			err = iw.InsertAuditLogIdempotent(ctx, sqlc.InsertAuditLogIdempotentParams{
				ID:           e.ID,
				TenantID:     pgtype.Text{String: e.TenantID, Valid: e.TenantID != ""},
				ActorType:    e.ActorType,
				ActorID:      e.ActorID,
				ActorRole:    e.ActorRole,
				Ip:           ci.IP,
				UserAgent:    ci.UserAgent,
				Action:       e.Action,
				ResourceType: e.ResourceType,
				ResourceID:   e.ResourceID,
				ParamsDigest: params,
				Result:       e.Result,
				CreatedAt:    pgtype.Timestamptz{Time: r.clock.Now(), Valid: true},
			})
		} else {
			err = w.InsertAuditLog(ctx, sqlc.InsertAuditLogParams{
				ID:           e.ID,
				TenantID:     pgtype.Text{String: e.TenantID, Valid: e.TenantID != ""},
				ActorType:    e.ActorType,
				ActorID:      e.ActorID,
				ActorRole:    e.ActorRole,
				Ip:           ci.IP,
				UserAgent:    ci.UserAgent,
				Action:       e.Action,
				ResourceType: e.ResourceType,
				ResourceID:   e.ResourceID,
				ParamsDigest: params,
				Result:       e.Result,
				CreatedAt:    pgtype.Timestamptz{Time: r.clock.Now(), Valid: true},
			})
		}
	} else {
		err = w.InsertAuditLog(ctx, sqlc.InsertAuditLogParams{
			ID:           ids.New(ids.AuditLog),
			TenantID:     pgtype.Text{String: e.TenantID, Valid: e.TenantID != ""},
			ActorType:    e.ActorType,
			ActorID:      e.ActorID,
			ActorRole:    e.ActorRole,
			Ip:           ci.IP,
			UserAgent:    ci.UserAgent,
			Action:       e.Action,
			ResourceType: e.ResourceType,
			ResourceID:   e.ResourceID,
			ParamsDigest: params,
			Result:       e.Result,
			CreatedAt:    pgtype.Timestamptz{Time: r.clock.Now(), Valid: true},
		})
	}
	if err != nil {
		return fmt.Errorf("insert audit log %s: %w", e.Action, err)
	}
	if t, ok := ctx.Value(trackerKey{}).(*Tracker); ok {
		t.mark(e.Result)
	}
	return nil
}

type Tracker struct {
	mu      sync.Mutex
	success bool
	failure bool
}

type trackerKey struct{}

func WithTracker(ctx context.Context) (context.Context, *Tracker) {
	t := &Tracker{}
	return context.WithValue(ctx, trackerKey{}, t), t
}

func (t *Tracker) mark(result string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if result == ResultFailure {
		t.failure = true
	} else {
		t.success = true
	}
}

func (t *Tracker) Recorded() (success, failure bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.success, t.failure
}
