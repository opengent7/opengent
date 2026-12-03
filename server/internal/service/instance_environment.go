package service

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// InstanceEnvironment 是实例响应中的环境 ID 字段（plan-client-instance-environment §6.2）。URL 为空表示部署没有实例域名。
type InstanceEnvironment struct {
	ID      string
	URL     string
	Status  string
	Pending bool
}

// EnvironmentGate 是一次请求读到的发布闸门与切换水位；同一响应中的所有实例使用同一个值。
type EnvironmentGate struct {
	rollout   string
	resyncSeq int64
	url       func(instanceID string) string
}

// Complete 报告当前读取到的发布闸门是否为 complete。
func (g EnvironmentGate) Complete() bool {
	return g.rollout == domain.EnvironmentIDRolloutComplete
}

// Matches 报告两次读取是否同属未发生切换的同一轮 complete 发布闸门（含 environment_id_resync_seq 比对，防 complete → pending → complete ABA）。
func (g EnvironmentGate) Matches(after EnvironmentGate) bool {
	return g.Complete() && after.Complete() && g.resyncSeq == after.resyncSeq
}

// Pending 返回共享 URL 生成器但状态强制为 pending 的闸门副本（用于切回 pending 或复核失败时 fail-closed）。
func (g EnvironmentGate) Pending() EnvironmentGate {
	g.rollout = domain.EnvironmentIDRolloutPending
	return g
}

// For 返回实例的环境 ID 字段：闸门不是 complete 时一律为 confirming / pending。
func (g EnvironmentGate) For(v InstanceView) InstanceEnvironment {
	status, pending := domain.EnvironmentIDStatusFor(g.rollout, v.row.EnvironmentIDStatus)
	out := InstanceEnvironment{ID: envid.ForInstance(v.ID), Status: status, Pending: pending}
	if g.url != nil {
		out.URL = g.url(v.ID)
	}
	return out
}

// EnvironmentGate 读取环境 ID 发布闸门与切换水位（每次请求读行值，不缓存：发布命令切换后各副本立即生效）。
func (s *InstanceService) EnvironmentGate(ctx context.Context) (EnvironmentGate, error) {
	g := EnvironmentGate{}
	if s.conn.EnvDomain != "" {
		g.url = s.environmentURL
	}
	// platform_settings 没有租户 RLS，任何作用域都能读取。
	err := s.store.WithScope(ctx, store.Scope{ReadOnly: true}, func(q *sqlc.Queries) error {
		st, err := q.GetEnvironmentIDRolloutState(ctx)
		if err != nil {
			return err
		}
		g.rollout, g.resyncSeq = st.EnvironmentIDRollout, st.EnvironmentIDResyncSeq
		return nil
	})
	if err != nil {
		return EnvironmentGate{}, fmt.Errorf("read environment id rollout: %w", err)
	}
	return g, nil
}
