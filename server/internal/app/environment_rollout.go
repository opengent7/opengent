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

func RolloutEnvironmentID(ctx context.Context, cfg *config.Server, target, source string) (service.EnvironmentRolloutResult, error) {
	db, err := store.Open(ctx, cfg.Database.URL, 2, cfg.Database.AppRole)
	if err != nil {
		return service.EnvironmentRolloutResult{}, fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	return service.SetEnvironmentIDRollout(ctx, db, audit.NewRecorder(clock.Real{}), target, source)
}
