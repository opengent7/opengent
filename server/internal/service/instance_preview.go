package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type InstancePreview struct {
	URL       string
	ExpiresAt time.Time
}

// 仅实例所有者可用，受控访问与只读分享禁止访问任意端口。
func (s *InstanceService) OpenPreview(ctx context.Context, instanceID string, port int) (*InstancePreview, error) {
	if s.conn.PreviewDomain == "" {
		return nil, errs.New(errs.CodeUnavailable, "port previews are not enabled on this platform").
			WithDetails(map[string]any{"reason": "previews_disabled"})
	}
	if port < runtimeagent.MinPreviewPort || port > runtimeagent.MaxPreviewPort {
		return nil, invalidArgument("port", errors.New("port must be between 1024 and 65535"))
	}
	out, err := s.issuePreview(ctx, instanceID, port, "openInstancePreview", nil)
	if err != nil {
		return nil, fmt.Errorf("preview %s:%d: %w", instanceID, port, err)
	}
	return out, nil
}

func (s *InstanceService) issuePreview(ctx context.Context, instanceID string, port int, action string, params map[string]any) (*InstancePreview, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	id, ok := auth.FromContext(ctx)
	if !ok || id.SessionID == "" {
		return nil, errs.New(errs.CodeUnauthenticated, "a login session is required")
	}
	token, hash, err := auth.NewOpaqueToken(GatewayTicketPrefix)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	out := &InstancePreview{ExpiresAt: now.Add(GatewayTicketTTL)}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		inst, err := ownedInstance(ctx, q, sc.TenantID, instanceID, p)
		if err != nil {
			return err
		}
		if err := connectStateErr(inst); err != nil {
			return err
		}
		ticketID := ids.New(ids.GatewayTicket)
		if err := q.CreateGatewayTicket(ctx, sqlc.CreateGatewayTicketParams{
			ID: ticketID, TenantID: sc.TenantID, InstanceID: inst.ID, UserID: p.UserID, SessionID: id.SessionID,
			TokenHash: hash, Purpose: GatewayTicketPurposePreview, Port: int32(port), ExpiresAt: ts(out.ExpiresAt), //nolint:gosec // port 已校验 1-65535
		}); err != nil {
			return err
		}
		auditParams := map[string]any{"port": port, "ticket_id": ticketID}
		for k, v := range params {
			auditParams[k] = v
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "instance", ResourceID: inst.ID, Params: auditParams,
		})
	})
	if err != nil {
		return nil, err
	}
	host := strconv.Itoa(port) + "-" + instanceID + "." + s.conn.PreviewDomain
	if s.conn.EnvPort != 0 {
		host += ":" + strconv.Itoa(s.conn.EnvPort)
	}
	u := url.URL{
		Scheme: s.conn.EnvScheme, Host: host, Path: "/_og/preview-session",
		RawQuery: url.Values{"og_ticket": {token}, "return_to": {"/"}}.Encode(),
	}
	out.URL = u.String()
	return out, nil
}
