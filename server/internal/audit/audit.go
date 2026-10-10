// Package audit 记录审计日志（需求文档 §13，AGENTS.md §3.6）。
//
// 审计写入与业务写操作在同一个事务中完成；audit_logs 只追加，应用角色没有 UPDATE / DELETE 权限。
// 参数摘要中不得出现密钥、令牌、密码等明文。
package audit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 主体类型，与 audit_logs.actor_type 的 CHECK 约束一致。
const (
	ActorUser           = "user"
	ActorServiceAccount = "service_account"
	ActorSystem         = "system"
)

// 结果。
const (
	ResultSuccess = "success"
	ResultFailure = "failure"
)

// Writer 是写入审计记录所需的查询能力（sqlc.Queries 满足该接口）。
type Writer interface {
	InsertAuditLog(ctx context.Context, arg sqlc.InsertAuditLogParams) error
}

// Entry 是一条审计记录。ActorType / ActorID 为空时取 context 中的已认证用户。
type Entry struct {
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
		}
	}
	if e.Result == "" {
		e.Result = ResultSuccess
	}
	params := []byte("{}")
	if len(e.Params) > 0 {
		var err error
		if params, err = json.Marshal(e.Params); err != nil {
			return fmt.Errorf("encode audit params: %w", err)
		}
	}
	ci := clientinfo.From(ctx)
	err := w.InsertAuditLog(ctx, sqlc.InsertAuditLogParams{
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
	if err != nil {
		return fmt.Errorf("insert audit log %s: %w", e.Action, err)
	}
	return nil
}
