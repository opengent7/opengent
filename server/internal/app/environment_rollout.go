package app

import (
	"context"
	"fmt"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
)

// RolloutEnvironmentID 是 opengent-server rollout environment-id 的实现：连接数据库后切换发布闸门（不运行迁移，要求
// 数据库已由新版本迁移）。
func RolloutEnvironmentID(ctx context.Context, cfg *config.Server, target, source string) (service.EnvironmentRolloutResult, error) {
	db, err := store.Open(ctx, cfg.Database.URL, 2, cfg.Database.AppRole)
	if err != nil {
		return service.EnvironmentRolloutResult{}, fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	return service.SetEnvironmentIDRollout(ctx, db, audit.NewRecorder(clock.Real{}), target, source)
}
