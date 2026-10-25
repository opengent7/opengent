package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// RuntimeLogReader 经 Runtime Agent 读取运行中实例的系统日志缓冲（*lifecycle.Controller 满足）。
type RuntimeLogReader interface {
	// RuntimeLogs 返回最多 tail 行系统日志，不包含会话正文。
	RuntimeLogs(ctx context.Context, inst sqlc.AgentInstance, tail int) (runtimeagent.LogTail, error)
}

const (
	// DefaultInstanceLogTail 是未指定 tail 时读取的系统日志行数。
	DefaultInstanceLogTail = 200
	// MaxInstanceLogTail 限制单次日志响应的行数。
	MaxInstanceLogTail = 1000
)

// InstanceLogs 是实例最近的系统日志。
type InstanceLogs struct {
	Lines       []string
	Truncated   bool
	CollectedAt time.Time
	// Redactions 是替换掉的 Key / 令牌个数；平台设置 redact_secrets 关闭时为 nil（第 228 项）。
	Redactions *int
}

// Logs 返回运行中实例的 Runtime 系统日志（需求文档 §10.2.3）：只有项目管理员与租户管理员（Admin Web 的实例详情），
// 所有者 PERMISSION_DENIED，看不到实例的调用者 NOT_FOUND。日志是实例内 og-init、Runtime Agent 与 T3 写到标准输出的
// 系统日志（R12，不含会话内容），平台只转发、不保存；读取写审计 getInstanceLogs（参数只有行数）。
// requested 为 nil 时读取 DefaultInstanceLogTail 行。平台设置 redact_secrets 开启时返回前替换格式已知的 Key 与令牌（第 228 项）。
func (s *InstanceService) Logs(ctx context.Context, instanceID string, requested *int) (*InstanceLogs, error) {
	tail := DefaultInstanceLogTail
	if requested != nil {
		tail = *requested
	}
	if tail < 1 || tail > MaxInstanceLogTail {
		return nil, errs.New(errs.CodeInvalidArgument, "tail must be between 1 and 1000").WithDetails(map[string]any{"field": "tail"})
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	var (
		inst     sqlc.AgentInstance
		settings domain.InstanceLogSettings
	)
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if settings, err = instanceLogSettings(ctx, q); err != nil {
			return err
		}
		inst, err = q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		admin, err := instanceAccess(ctx, q, inst, p)
		if err != nil {
			return err
		}
		if !admin {
			return errs.New(errs.CodePermissionDenied, "only project and tenant administrators can read instance logs")
		}
		if inst.State != string(domain.StateRunning) {
			return errs.New(errs.CodeInvalidState, "the instance is not running").
				WithDetails(map[string]any{"reason": "not_running", "state": inst.State, "instance_id": inst.ID})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read logs of %s: %w", instanceID, err)
	}
	if s.conn.Logs == nil {
		return nil, errs.New(errs.CodeInstanceUnavailable, "instance access is not configured")
	}
	res, err := s.conn.Logs.RuntimeLogs(ctx, inst, tail)
	if se := (*runtimeagent.StatusError)(nil); errors.As(err, &se) && se.Code == http.StatusNotFound {
		return nil, errs.New(errs.CodeInvalidState, "the instance runtime does not provide logs; upgrade the instance runtime").
			WithDetails(map[string]any{"reason": "runtime_unsupported", "instance_id": inst.ID})
	}
	if err != nil {
		return nil, errs.Wrap(errs.CodeInstanceUnavailable, "the instance runtime could not be reached", err).
			WithDetails(map[string]any{"instance_id": inst.ID})
	}
	out := &InstanceLogs{Lines: res.Lines, Truncated: res.Truncated, CollectedAt: s.clock.Now().UTC()}
	if out.Lines == nil {
		out.Lines = []string{}
	}
	params := map[string]any{"tail": tail, "lines": len(out.Lines)}
	if settings.RedactSecrets {
		total := 0
		for i, line := range out.Lines {
			var n int
			out.Lines[i], n = domain.RedactSecrets(line)
			total += n
		}
		out.Redactions = &total
		params["redactions"] = total
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "getInstanceLogs", ResourceType: "instance", ResourceID: inst.ID, Params: params,
		})
	}); err != nil {
		return nil, fmt.Errorf("read logs of %s: %w", instanceID, err)
	}
	return out, nil
}
