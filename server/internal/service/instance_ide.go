package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type IDEStarter interface {
	StartIDE(ctx context.Context, inst sqlc.AgentInstance, opts runtimeagent.IDEOptions) (runtimeagent.IDEStatus, error)
}

func ideOptions(p domain.SecurityPolicy) runtimeagent.IDEOptions {
	o := runtimeagent.IDEOptions{TerminalEnv: p.IDETerminalEnv, ExtensionMarketplace: p.IDEExtensionMarketplace}
	if o.ExtensionMarketplace == domain.IDEMarketplaceCustom {
		o.ExtensionGalleryURL = p.IDEExtensionGalleryURL
	}
	if o.Defaults() {
		return runtimeagent.IDEOptions{}
	}
	return o
}

type InstanceIDE struct {
	URL       string
	Port      int
	ExpiresAt time.Time
}

func (s *InstanceService) OpenIDE(ctx context.Context, instanceID string) (*InstanceIDE, error) {
	if s.conn.PreviewDomain == "" {
		return nil, errs.New(errs.CodeUnavailable, "the IDE is opened through port previews, which are not enabled on this platform").
			WithDetails(map[string]any{"reason": "previews_disabled"})
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if id, ok := auth.FromContext(ctx); !ok || id.SessionID == "" {
		return nil, errs.New(errs.CodeUnauthenticated, "a login session is required")
	}
	var inst sqlc.AgentInstance
	var opts runtimeagent.IDEOptions
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if inst, err = ownedInstance(ctx, q, sc.TenantID, instanceID, p); err != nil {
			return err
		}
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
			return err
		}
		raw, err := q.GetTenantSecurityPolicy(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		policy, err := domain.ParseSecurityPolicy(raw)
		if err != nil {
			return err
		}
		opts = ideOptions(policy)
		ok, err := runtimeSupportsIDE(ctx, q, inst)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.CodeInvalidState, "the instance runtime does not include an IDE").
				WithDetails(map[string]any{"reason": "runtime_unsupported", "instance_id": inst.ID})
		}
		return connectStateErr(inst)
	})
	if err != nil {
		return nil, fmt.Errorf("open ide %s: %w", instanceID, err)
	}
	if s.conn.IDE == nil {
		return nil, errs.New(errs.CodeUnavailable, "instance access is not configured")
	}
	st, err := s.conn.IDE.StartIDE(ctx, inst, opts)
	if errors.Is(err, lifecycle.ErrIDEOptionsUnsupported) {
		return nil, errs.New(errs.CodeInvalidState, "the instance runtime does not support the tenant's IDE settings; upgrade the instance runtime").
			WithDetails(map[string]any{"reason": "runtime_upgrade_required", "instance_id": inst.ID})
	}
	if err == nil && (!st.Running || st.Port < runtimeagent.MinPreviewPort || st.Port > runtimeagent.MaxPreviewPort) {
		err = fmt.Errorf("the runtime reported an unusable IDE port %d", st.Port)
	}
	if err != nil {
		return nil, errs.Wrap(errs.CodeInstanceUnavailable, "the instance could not start the IDE", err).
			WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
	}
	pv, err := s.issuePreview(ctx, inst.ID, st.Port, "openInstanceIde", map[string]any{
		"started": st.Started, "terminal_env": opts.TerminalEnv, "extension_marketplace": opts.ExtensionMarketplace,
	}, &inst)
	if err != nil {
		return nil, fmt.Errorf("open ide %s: %w", instanceID, err)
	}
	return &InstanceIDE{URL: pv.URL, Port: st.Port, ExpiresAt: pv.ExpiresAt}, nil
}

func runtimeSupportsIDE(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	rtID := effectiveInstanceRuntimeVersionID(inst)
	if rtID == "" {
		return false, nil
	}
	features, err := q.GetRuntimeVersionFeatures(ctx, rtID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return domain.RuntimeSupportsIDE(features), nil
}
