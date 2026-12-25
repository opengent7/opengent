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

func (s *InstanceService) environmentGateInTx(ctx context.Context, q *sqlc.Queries) (EnvironmentGate, error) {
	g := EnvironmentGate{}
	if s.conn.EnvDomain != "" {
		g.url = s.environmentURL
	}
	st, err := q.GetEnvironmentIDRolloutState(ctx)
	if err != nil {
		return EnvironmentGate{}, fmt.Errorf("read environment id rollout: %w", err)
	}
	g.rollout, g.resyncSeq = st.EnvironmentIDRollout, st.EnvironmentIDResyncSeq
	return g, nil
}

func (s *InstanceService) EnvironmentGate(ctx context.Context) (EnvironmentGate, error) {
	var g EnvironmentGate
	err := s.store.WithScope(ctx, store.Scope{ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		g, err = s.environmentGateInTx(ctx, q)
		return err
	})
	if err != nil {
		return EnvironmentGate{}, err
	}
	return g, nil
}
