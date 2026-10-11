// Package app 负责各组件的依赖组装与启动（手动注入，不使用 DI 框架）。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	apphttp "github.com/opengent7/opengent/server/internal/http"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/service"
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

	h, err := NewServerHandler(ctx, cfg, db, auth.DefaultArgon2Params, logger)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.HTTP.Addr,
		Handler:           h,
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

// NewServerHandler 组装控制面的服务与 HTTP 处理链，并在需要时创建首个超级管理员。
// 集成测试复用它以覆盖与生产一致的组装方式；argon 参数单独传入，便于测试降低开销。
func NewServerHandler(ctx context.Context, cfg *config.Server, db *store.Store,
	argon auth.Argon2Params, logger *slog.Logger,
) (http.Handler, error) {
	clk := clock.Real{}
	seed, err := cfg.Auth.SigningKeySeed()
	if err != nil {
		return nil, err
	}
	if seed == nil {
		logger.WarnContext(ctx, "auth.signing_key is not set; using an ephemeral key, tokens will not survive restarts")
		if seed, err = auth.GenerateSeed(); err != nil {
			return nil, err
		}
	}
	signer, err := auth.NewTokenSigner(seed, cfg.Auth.AccessTokenTTL, clk)
	if err != nil {
		return nil, err
	}
	hasher, err := auth.NewHasher(argon)
	if err != nil {
		return nil, err
	}
	rec := audit.NewRecorder(clk)
	authSvc := service.NewAuthService(db, hasher, signer,
		ratelimit.NewMemory(cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow, clk),
		rec, clk, service.AuthConfig{
			RefreshTokenTTL:   cfg.Auth.RefreshTokenTTL,
			LockoutThreshold:  cfg.Auth.LockoutThreshold,
			LockoutDuration:   cfg.Auth.LockoutDuration,
			RefreshReuseGrace: cfg.Auth.RefreshReuseGrace,
		})

	res, err := authSvc.EnsureSuperAdmin(ctx, service.BootstrapInput{
		Email: cfg.Bootstrap.AdminEmail, Name: cfg.Bootstrap.AdminName, Password: cfg.Bootstrap.AdminPassword,
	})
	if err != nil {
		return nil, err
	}
	if res.Created {
		attrs := []any{"user_id", res.UserID, "email", cfg.Bootstrap.AdminEmail}
		if res.GeneratedPassword != "" {
			// 需求文档 §14 要求首次启动在日志中输出初始密码；该密码首次登录后必须修改。
			attrs = append(attrs, "initial_password", res.GeneratedPassword)
		}
		logger.WarnContext(ctx, "super admin created", attrs...)
	}

	tr, err := i18n.New()
	if err != nil {
		return nil, err
	}
	var mailer notify.Mailer
	if cfg.Mail.SMTPAddr != "" {
		if mailer, err = notify.NewSMTPMailer(notify.SMTPConfig{
			Addr: cfg.Mail.SMTPAddr, From: cfg.Mail.From, Username: cfg.Mail.Username, Password: cfg.Mail.Password,
			RequireTLS: cfg.Mail.RequireTLS, Timeout: cfg.Mail.Timeout,
		}); err != nil {
			return nil, err
		}
	} else {
		logger.WarnContext(ctx, "mail.smtp_addr is not set; emails will not be sent")
	}
	notifier := notify.New(mailer, tr, cfg.HTTP.PublicURL, logger)
	tenants := service.NewTenantService(db, rec, hasher)
	api := &handler.API{
		DB: db, Auth: authSvc, Me: service.NewMeService(db), Clock: clk,
		Tenants: tenants, Projects: service.NewProjectService(db, rec),
		Members:       service.NewMemberService(db, rec, hasher, clk, notifier),
		Catalog:       service.NewCatalogService(db, rec, clk),
		Notifications: service.NewNotificationService(db, rec, clk),
	}
	return apphttp.NewHandler(logger, api, apphttp.Options{
		Authenticator: authSvc, Tenants: tenants, Audit: service.NewAuditService(db, rec), Translator: tr,
		TrustedProxies: cfg.HTTP.TrustedProxies,
	})
}
