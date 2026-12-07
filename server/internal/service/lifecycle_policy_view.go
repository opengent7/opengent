package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type LifecyclePolicyView struct {
	ID        string
	Level     string
	ScopeID   string
	Bounded   bool
	UpdatedBy string
	UpdatedAt time.Time
	Settings  domain.LifecycleSettings
}

func newLifecyclePolicyView(p sqlc.LifecyclePolicy, st domain.LifecycleSettings) LifecyclePolicyView {
	return LifecyclePolicyView{
		ID: p.ID, Level: p.Level, ScopeID: p.ScopeID, Bounded: p.Bounded, UpdatedBy: p.UpdatedBy,
		UpdatedAt: p.UpdatedAt.Time.UTC(), Settings: st,
	}
}
