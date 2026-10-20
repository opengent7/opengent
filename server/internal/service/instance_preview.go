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

// InstancePreview 是打开端口预览的地址：带一次性票据，60 秒内打开后由 Gateway 建立预览 Cookie。
type InstancePreview struct {
	URL       string
	ExpiresAt time.Time
}

// OpenPreview 为实例所有者生成端口预览地址（需求文档 §7.2，M6 P）：https://{port}-{instanceId}.{preview_domain}/。
// 只有所有者可以预览；受控访问与只读分享不能打开实例内的任意服务。
func (s *InstanceService) OpenPreview(ctx context.Context, instanceID string, port int) (*InstancePreview, error) {
	if s.conn.PreviewDomain == "" {
		return nil, errs.New(errs.CodeUnavailable, "port previews are not enabled on this platform")
	}
	if port < runtimeagent.MinPreviewPort || port > runtimeagent.MaxPreviewPort {
		return nil, invalidArgument("port", errors.New("port must be between 1024 and 65535"))
	}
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
			TokenHash: hash, ExpiresAt: ts(out.ExpiresAt),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "openInstancePreview", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"port": port, "ticket_id": ticketID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("preview %s:%d: %w", instanceID, port, err)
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
