package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const ClientVersionHeader = "X-OpenGent-Client-Version"

type clientVersionCtxKey struct{}

func WithClientVersion(ctx context.Context, version string) context.Context {
	version = strings.TrimSpace(version)
	if version == "" {
		return ctx
	}
	return context.WithValue(ctx, clientVersionCtxKey{}, version)
}

func ClientVersionFromContext(ctx context.Context) string {
	v, _ := ctx.Value(clientVersionCtxKey{}).(string)
	return strings.TrimSpace(v)
}

func checkClientVersionForInstance(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	clientVersion := ClientVersionFromContext(ctx)
	if clientVersion == "" {
		return nil
	}
	rtID := effectiveInstanceRuntimeVersionID(inst)
	if rtID == "" {
		return nil
	}
	rv, err := q.GetRuntimeVersionByID(ctx, rtID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load runtime %s for client version check: %w", rtID, err)
	}
	return checkClientVersionMeetsRuntime(clientVersion, rv.MinClientVersion)
}

func checkClientVersionMeetsRuntime(clientVersion, minClientVersion string) error {
	ok, err := domain.ClientVersionMeetsMinimum(clientVersion, minClientVersion)
	if err != nil {
		return invalidArgument("client_version", err)
	}
	if !ok {
		return errs.New(errs.CodeClientUpgradeRequired, "client version is below the minimum required by this instance's runtime").
			WithDetails(map[string]any{
				"client_version":     strings.TrimSpace(clientVersion),
				"min_client_version": strings.TrimSpace(minClientVersion),
			})
	}
	return nil
}

const GatewayTicketTTL = 60 * time.Second

const GatewayTicketPrefix = "ogt_"

const freshWakeRenewSkipWindow = 60 * time.Second

func skipFreshSandboxRenew(inst sqlc.AgentInstance, now time.Time) bool {
	return inst.State == string(domain.StateRunning) &&
		inst.StateChangedAt.Valid &&
		now.Sub(inst.StateChangedAt.Time) >= 0 &&
		now.Sub(inst.StateChangedAt.Time) < freshWakeRenewSkipWindow
}

type ConnectResult struct {
	EnvironmentURL string
	PairingURL     string
	Credential     string
	ExpiresAt      string
}

type GatewayTicket struct {
	Ticket    string
	ExpiresAt time.Time
}

func ownedInstance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, p authz.Principal) (sqlc.AgentInstance, error) {
	inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		return inst, notFoundOr(err, "instance")
	}
	if _, err := instanceAccess(ctx, q, inst, p); err != nil {
		return inst, err
	}
	if inst.OwnerID != p.UserID {
		return inst, errs.New(errs.CodePermissionDenied, "only the owner can enter the instance")
	}
	row, err := q.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		return inst, notFoundOr(err, "instance")
	}
	switch {
	case row.TenantStatus != "active":
		return inst, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	case row.ProjectStatus != "active":
		return inst, errs.New(errs.CodePermissionDenied, "project is archived")
	case row.MembershipStatus != "active" || !row.OwnerInProject:
		return inst, errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	return inst, nil
}

func (s *InstanceService) Connect(ctx context.Context, instanceID string, wake bool) (*ConnectResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var inst sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if inst, err = ownedInstance(ctx, q, sc.TenantID, instanceID, p); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
			return err
		}
		if inst.State == string(domain.StateHibernated) {
			if !wake {
				return errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").
					WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
			}
			return nil
		}
		if err := wakeFailure(ctx, q, inst); err != nil {
			return err
		}
		return connectStateErr(inst)
	})
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", instanceID, err)
	}
	if inst.State == string(domain.StateHibernated) {
		return nil, s.WakeForAccess(ctx, sc.TenantID, instanceID, p.UserID)
	}
	if inst.State == string(domain.StateRunning) && s.conn.SandboxRenew != nil && inst.TargetID.Valid && !inst.NodeID.Valid &&
		!skipFreshSandboxRenew(inst, s.clock.Now()) {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		perr := s.conn.SandboxRenew(pctx, provider.Instance{
			ID:        inst.ID,
			TenantID:  inst.TenantID,
			ProjectID: inst.ProjectID,
			TargetID:  inst.TargetID.String,
			DataClass: inst.DataClass,
		})
		cancel()
		if errors.Is(perr, sandbox.ErrSandboxPaused) {
			if changed, curState, herr := markSandboxHibernated(ctx, s.store, sc.TenantID, instanceID); herr == nil && (changed || curState == string(domain.StateHibernated)) {
				if !wake {
					return nil, errs.New(errs.CodeInstanceUnavailable, "the instance is hibernated").
						WithDetails(map[string]any{"instance_id": inst.ID, "state": string(domain.StateHibernated)})
				}
				return nil, s.WakeForAccess(ctx, sc.TenantID, instanceID, p.UserID)
			}
		}
	}
	if inst.State == string(domain.StateRunning) && s.conn.TunnelProbe != nil && inst.TargetID.Valid && !inst.NodeID.Valid {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		perr := s.conn.TunnelProbe(pctx, inst)
		cancel()
		if perr != nil {
			return nil, errs.Wrap(errs.CodeUnavailable, "the instance tunnel is not reachable", perr).
				WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
		}
	}
	if s.conn.Pairing == nil {
		return nil, errs.New(errs.CodeUnavailable, "instance access is not configured")
	}
	pairing, err := s.conn.Pairing.IssuePairing(ctx, inst)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInstanceUnavailable, "the instance could not issue a pairing credential", err).
			WithDetails(map[string]any{"instance_id": inst.ID, "state": inst.State})
	}
	env := s.environmentURL(inst.ID)
	pair, _ := url.Parse(env)
	pair.Path = "/pair"
	pair.Fragment = url.Values{"token": {pairing.Credential}}.Encode()
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "connectInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"pairing_id": pairing.ID, "scopes": len(pairing.Scopes)},
		})
	}); err != nil {
		return nil, fmt.Errorf("audit connect %s: %w", instanceID, err)
	}
	return &ConnectResult{EnvironmentURL: env, PairingURL: pair.String(), Credential: pairing.Credential, ExpiresAt: pairing.ExpiresAt}, nil
}

func connectStateErr(inst sqlc.AgentInstance) error {
	err := domain.CheckAction(domain.InstanceState(inst.State), domain.ActionConnect, false)
	details := map[string]any{"instance_id": inst.ID, "state": inst.State}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrInstanceWaking):
		return errs.New(errs.CodeInstanceWaking, "the instance is starting").WithDetails(details)
	case errors.Is(err, domain.ErrInstanceStopped):
		return errs.New(errs.CodeInstanceStopped, "the instance is stopped").WithDetails(details)
	}
	return errs.New(errs.CodeInvalidState, "the instance cannot be connected in its current state").WithDetails(details)
}

func (s *InstanceService) environmentURL(instanceID string) string {
	host := instanceID + "." + s.conn.EnvDomain
	if s.conn.EnvPort != 0 {
		host += ":" + strconv.Itoa(s.conn.EnvPort)
	}
	return s.conn.EnvScheme + "://" + host
}

func (s *InstanceService) IssueGatewayTicket(ctx context.Context, instanceID string) (*GatewayTicket, error) {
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
	out := &GatewayTicket{Ticket: token, ExpiresAt: now.Add(GatewayTicketTTL)}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		row, err := q.GetInstanceAccessRow(ctx, sqlc.GetInstanceAccessRowParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		accessRow := instanceAccessRow{
			ID: row.ID, TenantID: row.TenantID, ProjectID: row.ProjectID, OwnerID: row.OwnerID,
			State: row.State, NodeID: row.NodeID.String, EnvironmentIDStatus: row.EnvironmentIDStatus,
			TenantStatus: row.TenantStatus, ProjectStatus: row.ProjectStatus,
			MembershipStatus: row.MembershipStatus, OwnerInProject: row.OwnerInProject,
		}
		dec, err := evaluateInstanceAccess(ctx, q, accessRow, p.UserID, now, true)
		if err != nil {
			return fmt.Errorf("evaluate gateway ticket access: %w", err)
		}
		switch dec.Reason {
		case accessReasonNotFound:
			return errs.NotFound("instance")
		case accessReasonTenantSuspended:
			return errs.New(errs.CodeTenantSuspended, "tenant is suspended")
		case accessReasonProjectArchived:
			return errs.New(errs.CodePermissionDenied, "project is archived")
		case accessReasonOwnerRevoked:
			return errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
		}
		if err := q.DeleteExpiredGatewayTickets(ctx, sqlc.DeleteExpiredGatewayTicketsParams{
			TenantID: sc.TenantID, Before: ts(now.Add(-time.Hour)),
		}); err != nil {
			return err
		}
		ticketID := ids.New(ids.GatewayTicket)
		if err := q.CreateGatewayTicket(ctx, sqlc.CreateGatewayTicketParams{
			ID: ticketID, TenantID: sc.TenantID, InstanceID: row.ID, UserID: p.UserID, SessionID: id.SessionID,
			TokenHash: hash, Purpose: GatewayTicketPurposeInstance, Port: 0, ExpiresAt: ts(out.ExpiresAt),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createGatewayTicket", ResourceType: "instance", ResourceID: row.ID,
			Params: map[string]any{"ticket_id": ticketID, "access": string(dec.Kind)},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("gateway ticket for %s: %w", instanceID, err)
	}
	return out, nil
}
