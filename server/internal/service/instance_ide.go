package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// IDEStarter 经实例内 Runtime Agent 按需启动 code-server（*lifecycle.Controller 满足）。
type IDEStarter interface {
	StartIDE(ctx context.Context, inst sqlc.AgentInstance) (runtimeagent.IDEStatus, error)
}

// InstanceIDE 是 :open-ide 的结果：code-server 的端口预览地址（带一次性票据）。
type InstanceIDE struct {
	URL       string
	Port      int
	ExpiresAt time.Time
}

// OpenIDE 为实例所有者在浏览器中打开 IDE（M6 C17）：确认 Runtime 声明了 ide:code-server、实例在运行中，经 Runtime Agent
// 让 og-init 以 agent 身份启动 code-server（只监听回环），再按端口预览签发票据与地址。外部访问只经 Gateway 的端口预览，
// 只有所有者能打开，受控访问与只读分享的持有人不能（与端口预览一致）。
func (s *InstanceService) OpenIDE(ctx context.Context, instanceID string) (*InstanceIDE, error) {
	if s.conn.PreviewDomain == "" {
		return nil, errs.New(errs.CodeUnavailable, "the IDE is opened through port previews, which are not enabled on this platform")
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if id, ok := auth.FromContext(ctx); !ok || id.SessionID == "" {
		return nil, errs.New(errs.CodeUnauthenticated, "a login session is required")
	}
	var inst sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if inst, err = ownedInstance(ctx, q, sc.TenantID, instanceID, p); err != nil {
			return err
		}
		ok, err := runtimeSupportsIDE(ctx, q, inst)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.CodeInvalidState, "the instance runtime does not include an IDE").
				WithDetails(map[string]any{"reason": "runtime_unsupported", "instance_id": inst.ID})
		}
		return connectStateErr(inst)
	})
	if err != nil {
		return nil, fmt.Errorf("open ide %s: %w", instanceID, err)
	}
	if s.conn.IDE == nil {
		return nil, errs.New(errs.CodeUnavailable, "instance access is not configured")
	}
	st, err := s.conn.IDE.StartIDE(ctx, inst)
	if err == nil && (!st.Running || st.Port < runtimeagent.MinPreviewPort || st.Port > runtimeagent.MaxPreviewPort) {
		err = fmt.Errorf("the runtime reported an unusable IDE port %d", st.Port)
	}
	if err != nil {
		return nil, errs.Wrap(errs.CodeInstanceUnavailable, "the instance could not start the IDE", err).
			WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
	}
	pv, err := s.issuePreview(ctx, inst.ID, st.Port, "openInstanceIde", map[string]any{"started": st.Started})
	if err != nil {
		return nil, fmt.Errorf("open ide %s: %w", instanceID, err)
	}
	return &InstanceIDE{URL: pv.URL, Port: st.Port, ExpiresAt: pv.ExpiresAt}, nil
}

// runtimeSupportsIDE 判断实例当前的 Runtime 版本是否声明了 ide:code-server。
func runtimeSupportsIDE(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	if inst.RuntimeVersionID == "" {
		return false, nil
	}
	features, err := q.GetRuntimeVersionFeatures(ctx, inst.RuntimeVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return domain.RuntimeSupportsIDE(features), nil
}
