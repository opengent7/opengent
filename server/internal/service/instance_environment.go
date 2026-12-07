package service

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type InstanceEnvironment struct {
	ID      string
	URL     string
	Status  string
	Pending bool
}

type EnvironmentGate struct {
	rollout   string
	resyncSeq int64
	url       func(instanceID string) string
}

func (g EnvironmentGate) Complete() bool {
	return g.rollout == domain.EnvironmentIDRolloutComplete
}

// 比对状态与 environment_id_resync_seq，防止 complete → pending → complete ABA 误判。
func (g EnvironmentGate) Matches(after EnvironmentGate) bool {
	return g.Complete() && after.Complete() && g.resyncSeq == after.resyncSeq
}

func (g EnvironmentGate) Pending() EnvironmentGate {
	g.rollout = domain.EnvironmentIDRolloutPending
	return g
}

func (g EnvironmentGate) For(v InstanceView) InstanceEnvironment {
	status, pending := domain.EnvironmentIDStatusFor(g.rollout, v.row.EnvironmentIDStatus)
	out := InstanceEnvironment{ID: envid.ForInstance(v.ID), Status: status, Pending: pending}
	if g.url != nil {
		out.URL = g.url(v.ID)
	}
	return out
}

// 每次请求实时读库不缓存，确保发布闸门切换后各副本立即生效。
func (s *InstanceService) EnvironmentGate(ctx context.Context) (EnvironmentGate, error) {
	g := EnvironmentGate{}
	if s.conn.EnvDomain != "" {
		g.url = s.environmentURL
	}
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
