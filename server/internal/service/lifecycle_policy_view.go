package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// LifecyclePolicyView 是一层策略。未保存时 ID、UpdatedBy 为空，UpdatedAt 为零值。UpdatedAt 为 UTC。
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
