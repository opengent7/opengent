// Package audit 记录审计日志（需求文档 §13，AGENTS.md §3.6）。
//
// 约定：
//   - 成功的写操作由 service 在业务事务内调用 Record，审计与业务数据一起提交；
//   - 失败的写操作由 HTTP 层的审计中间件统一记录（业务事务已回滚）；
//   - 动作名取 openapi.yaml 中的 operationId（如 updateTenant），失败与成功记录因此可以对应；
//   - audit_logs 只追加，应用角色没有 UPDATE / DELETE 权限；参数摘要中不得出现密钥、令牌、密码等明文。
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
	// ActorUser 标识通过用户身份执行的操作。
	ActorUser = "user"
	// ActorServiceAccount 标识通过服务账号执行的操作。
	ActorServiceAccount = "service_account"
	// ActorSystem 标识没有用户身份的后台操作。
	ActorSystem = "system"
)

const (
	// ResultSuccess 表示操作成功，通常与业务写入在同一事务中记录。
	ResultSuccess = "success"
	// ResultFailure 表示操作失败，供审计中间件判断是否需要补记。
	ResultFailure = "failure"
)

// Writer 是写入审计记录所需的查询能力（sqlc.Queries 满足该接口）。
type Writer interface {
	// InsertAuditLog 在调用方的事务与租户作用域中追加审计记录。
	InsertAuditLog(ctx context.Context, arg sqlc.InsertAuditLogParams) error
}

type idempotentWriter interface {
	InsertAuditLogIdempotent(ctx context.Context, arg sqlc.InsertAuditLogIdempotentParams) error
}

// Entry 是一条审计记录。ID 为空时自动生成新 ULID（指定 ID 时通过 ON CONFLICT (id) DO NOTHING 支持幂等重试）；
// ActorType / ActorID 为空时取 context 中的已认证用户；TenantID / ActorRole 为空时取 context 中的租户作用域。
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

// Recorder 写入审计记录。
type Recorder struct {
	clock clock.Clock
}

// NewRecorder 创建 Recorder。
func NewRecorder(c clock.Clock) *Recorder { return &Recorder{clock: c} }

// Record 写入一条审计记录；来源 IP 与 User-Agent 取自 context。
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
	// 经个人 API Token 或服务账号 Key 发起的操作记录 Token ID（M5 A1、A2）。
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

// Tracker 记录一次请求中写入过哪些结果的审计，供审计中间件判断是否需要补记或漏记。
type Tracker struct {
	mu      sync.Mutex
	success bool
	failure bool
}

type trackerKey struct{}

// WithTracker 返回携带新 Tracker 的 context。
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

// Recorded 返回本次请求是否写过成功 / 失败的审计。
func (t *Tracker) Recorded() (success, failure bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.success, t.failure
}
