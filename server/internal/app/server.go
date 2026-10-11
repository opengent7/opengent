// Package app 负责各组件的依赖组装与启动（手动注入，不使用 DI 框架）。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	apphttp "github.com/opengent7/opengent/server/internal/http"
	"github.com/opengent7/opengent/server/internal/http/handler"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/secret"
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
		if !cfg.IsDevelopment() {
			return nil, errors.New("auth.signing_key is required outside development mode")
		}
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

	if err := bootstrapSuperAdmin(ctx, cfg, authSvc, logger); err != nil {
		return nil, err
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
	masterKey, err := secret.ParseMasterKey(cfg.Secrets.MasterKey)
	if err != nil {
		return nil, err
	}
	box, err := secret.New(masterKey)
	if err != nil {
		return nil, err
	}
	if !box.Configured() {
		logger.WarnContext(ctx, "secrets.master_key is not set; storing secrets (e.g. tenant SSO client secrets) is disabled")
	}
	tenants := service.NewTenantService(db, rec, hasher)
	api := &handler.API{
		DB: db, Auth: authSvc, Me: service.NewMeService(db), Clock: clk,
		Tenants: tenants, Projects: service.NewProjectService(db, rec),
		Members:       service.NewMemberService(db, rec, hasher, clk, notifier),
		Catalog:       service.NewCatalogService(db, rec, clk),
		Notifications: service.NewNotificationService(db, rec, clk),
		SSO: service.NewSSOService(db, rec, box, authSvc,
			ratelimit.NewMemory(cfg.Auth.LoginRateLimit, cfg.Auth.LoginRateWindow, clk), clk, cfg.HTTP.PublicURL, logger),
		PublicURL: cfg.HTTP.PublicURL,
	}
	return apphttp.NewHandler(logger, api, apphttp.Options{
		Authenticator: authSvc, Tenants: tenants, Audit: service.NewAuditService(db, rec), Translator: tr,
		TrustedProxies: cfg.HTTP.TrustedProxies,
	})
}

// bootstrapSuperAdmin 在首次启动时创建超级管理员。生成的初始密码只交付一次：写入配置的 0600 文件，
// 或仅在 development 模式下输出到日志；production 模式下密码不进入日志（需求文档 §14）。
func bootstrapSuperAdmin(ctx context.Context, cfg *config.Server, authSvc *service.AuthService, logger *slog.Logger) error {
	b := cfg.Bootstrap
	in := service.BootstrapInput{Email: b.AdminEmail, Name: b.AdminName, Password: b.AdminPassword}
	written := false
	switch {
	case b.InitialPasswordFile != "":
		in.DeliverPassword = func(password string) error {
			if err := writeSecretFile(b.InitialPasswordFile, password+"\n"); err != nil {
				return err
			}
			written = true
			return nil
		}
	case b.AdminPassword == "" && !cfg.IsDevelopment():
		return errors.New("bootstrap.admin_password or bootstrap.initial_password_file is required outside development mode")
	}
	res, err := authSvc.EnsureSuperAdmin(ctx, in)
	if err != nil {
		if written {
			// 事务未提交，文件中的密码不对应任何账号；删除后下次启动可重新生成。
			_ = os.Remove(b.InitialPasswordFile)
		}
		return err
	}
	if !res.Created {
		return nil
	}
	attrs := []any{"user_id", res.UserID, "email", b.AdminEmail}
	switch {
	case written:
		attrs = append(attrs, "initial_password_file", b.InitialPasswordFile)
	case res.GeneratedPassword != "":
		attrs = append(attrs, "initial_password", res.GeneratedPassword)
	}
	logger.WarnContext(ctx, "super admin created; the initial password must be changed at first login", attrs...)
	return nil
}

// writeSecretFile 以 0600 权限新建文件并写入内容；文件已存在时报错，不覆盖可能尚未被读取的旧密码。
func writeSecretFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: 路径来自运维配置而非用户输入
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return f.Close()
}
