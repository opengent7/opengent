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
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type InstancePreview struct {
	URL       string
	ExpiresAt time.Time
}

func (s *InstanceService) OpenPreview(ctx context.Context, instanceID string, port int) (*InstancePreview, error) {
	if s.conn.PreviewDomain == "" {
		return nil, errs.New(errs.CodeUnavailable, "port previews are not enabled on this platform").
			WithDetails(map[string]any{"reason": "previews_disabled"})
	}
	if port < runtimeagent.MinPreviewPort || port > runtimeagent.MaxPreviewPort {
		return nil, invalidArgument("port", errors.New("port must be between 1024 and 65535"))
	}
	out, err := s.issuePreview(ctx, instanceID, port, "openInstancePreview", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("preview %s:%d: %w", instanceID, port, err)
	}
	return out, nil
}

func (s *InstanceService) issuePreview(ctx context.Context, instanceID string, port int, action string, params map[string]any, started *sqlc.AgentInstance) (*InstancePreview, error) {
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
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
			return err
		}
		if started != nil && !sameInstanceRun(*started, inst) {
			return errs.New(errs.CodeInstanceUnavailable, "instance changed during IDE startup")
		}
		if err := connectStateErr(inst); err != nil {
			return err
		}
		out.ExpiresAt = s.clock.Now().Add(GatewayTicketTTL)
		version := clientVersionEvidenceFromContext(ctx)
		ticketID, err := persistGatewayTicket(ctx, q, hash, out.ExpiresAt, gatewayTicketBinding{
			TenantID: sc.TenantID, InstanceID: inst.ID, UserID: p.UserID, SessionID: id.SessionID,
			Purpose: GatewayTicketPurposePreview, Port: int32(port), AccessKind: instanceAccessOwner, //nolint:gosec // port is range-checked before this conversion.
			Scopes: accessScopesForDecision(instanceAccessDecision{Kind: instanceAccessOwner}), Version: version,
		})
		if err != nil {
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
