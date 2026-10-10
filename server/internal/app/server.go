// Package app 负责各组件的依赖组装与启动（手动注入，不使用 DI 框架）。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/opengent7/opengent/server/internal/config"
	apphttp "github.com/opengent7/opengent/server/internal/http"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/store"
)

// RunServer 启动控制面，阻塞直到 ctx 取消后完成优雅关闭。
func RunServer(ctx context.Context, cfg *config.Server, logger *slog.Logger) error {
	// 应用角色由迁移创建，必须先迁移再打开切换到该角色的连接池。
	if cfg.Database.MigrateOnStart {
		if err := store.Migrate(ctx, cfg.Database.URL, logger); err != nil {
			return err
		}
	}
	db, err := store.Open(ctx, cfg.Database.URL, cfg.Database.MaxConns, cfg.Database.AppRole)
	if err != nil {
		return err
	}
	defer db.Close()

	srv := &http.Server{
		Addr:              cfg.HTTP.Addr,
		Handler:           apphttp.NewHandler(logger, &handler.API{DB: db}),
		ReadHeaderTimeout: cfg.HTTP.ReadTimeout,
	}
	errCh := make(chan error, 1)
	go func() {
		logger.InfoContext(ctx, "http server listening", "addr", cfg.HTTP.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.HTTP.ShutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
