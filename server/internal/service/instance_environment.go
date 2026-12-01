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

// EnvironmentGate 是一次请求读到的发布闸门；同一响应中的所有实例使用同一个值。
type EnvironmentGate struct {
	rollout string
	url     func(instanceID string) string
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

// EnvironmentGate 读取环境 ID 发布闸门（每次请求读行值，不缓存：发布命令切换后各副本立即生效）。
func (s *InstanceService) EnvironmentGate(ctx context.Context) (EnvironmentGate, error) {
	g := EnvironmentGate{}
	if s.conn.EnvDomain != "" {
		g.url = s.environmentURL
	}
	// platform_settings 没有租户 RLS，任何作用域都能读取。
	err := s.store.WithScope(ctx, store.Scope{ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		g.rollout, err = q.GetEnvironmentIDRollout(ctx)
		return err
	})
	if err != nil {
		return EnvironmentGate{}, fmt.Errorf("read environment id rollout: %w", err)
	}
	return g, nil
}
