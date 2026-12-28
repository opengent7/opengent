package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/oginit"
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

func clientVersionEvidenceFromContext(ctx context.Context) domain.ClientVersionEvidence {
	if a := gateway.RequestAccess(ctx); a.Version.State != "" {
		return a.Version
	}
	return domain.ParseClientVersionEvidence(ClientVersionFromContext(ctx))
}

func prepareClientVersionEvidence(ctx context.Context) (domain.ClientVersionEvidence, domain.ClientVersionEvidence, bool, error) {
	request := gateway.RequestAccess(ctx)
	if request.Ambiguous || strings.Contains(ClientVersionFromContext(ctx), ",") {
		return domain.ClientVersionEvidence{}, domain.ClientVersionEvidence{}, false, invalidArgument("client_version", errors.New("expected one client version"))
	}
	current := clientVersionEvidenceFromContext(ctx)
	original := current
	if request.Binding != nil {
		original = request.Binding.Version
	}
	if original.Validate() != nil || current.Validate() != nil {
		return domain.ClientVersionEvidence{}, domain.ClientVersionEvidence{}, false, errs.New(errs.CodeUnauthenticated, "invalid gateway version binding")
	}
	if current.State == "absent" && original.State == "absent" {
		return original, current, false, nil
	}
	return original, current, true, nil
}

func verifyClientVersionMinimum(minClientVersion string, original, current domain.ClientVersionEvidence) error {
	if domain.ParseClientVersionEvidence(minClientVersion).State != "valid" {
		return nil
	}
	for _, evidence := range []domain.ClientVersionEvidence{original, current} {
		ok, err := evidence.MeetsMinimum(minClientVersion)
		if err != nil {
			return invalidArgument("client_version", errors.New("invalid client version"))
		}
		if !ok {
			version := strings.Join(evidence.Parts[:3], ".")
			if evidence.Parts[3] != "" {
				version += "-" + evidence.Parts[3]
			}
			return errs.New(errs.CodeClientUpgradeRequired, "client version is below the minimum required by this instance's runtime").
				WithDetails(map[string]any{"client_version": version, "min_client_version": strings.TrimSpace(minClientVersion)})
		}
		if original == current {
			break
		}
	}
	return nil
}

func checkClientVersionForInstance(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if err := checkInstanceRemotePolicy(ctx, q, inst.TenantID, inst.PolicyRemotePending); err != nil {
		return err
	}
	original, current, needRuntimeVersion, err := prepareClientVersionEvidence(ctx)
	if err != nil || !needRuntimeVersion {
		return err
	}
	rtID := effectiveInstanceRuntimeVersionID(inst)
	rv, err := q.GetRuntimeVersionByID(ctx, rtID)
	if err != nil {
		return fmt.Errorf("load runtime %s for client version check: %w", rtID, err)
	}
	return verifyClientVersionMinimum(rv.MinClientVersion, original, current)
}

func instanceRunGeneration(inst sqlc.AgentInstance) gateway.RunGeneration {
	return gateway.RunGeneration{
		OperationID: inst.RuntimeRunOpID.String, RuntimeID: effectiveInstanceRuntimeVersionID(inst),
		MutationSeq: inst.RuntimeVersionMutationSeq, PolicyGeneration: inst.PolicyGeneration,
	}
}

func sameInstanceRun(before, after sqlc.AgentInstance) bool {
	return before.ID == after.ID && before.TenantID == after.TenantID && before.OwnerID == after.OwnerID &&
		before.ProjectID == after.ProjectID && before.NodeID == after.NodeID && before.TargetID == after.TargetID &&
		instanceRunGeneration(before) == instanceRunGeneration(after)
}

func checkLoginSession(ctx context.Context, q *sqlc.Queries, now time.Time) error {
	id, ok := auth.FromContext(ctx)
	if !ok || id.SessionID == "" || id.TokenID != "" {
		return errInvalidSession
	}
	user, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{FamilyID: id.SessionID, UserID: id.UserID, Now: ts(now)})
	return validateSessionUser(user, err, id.SessionID)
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

type gatewayTicketBinding struct {
	TenantID   string
	InstanceID string
	UserID     string
	SessionID  string
	Purpose    string
	Port       int32
	AccessKind instanceAccessKind
	GrantID    string
	Scopes     []string
	Version    domain.ClientVersionEvidence
	Run        gateway.RunGeneration
}

func accessGrantID(grant *sqlc.BreakGlassGrant) string {
	if grant == nil {
		return ""
	}
	return grant.ID
}

func accessScopesForDecision(dec instanceAccessDecision) []string {
	if dec.Kind == instanceAccessOwner {
		return slices.Clone(oginit.MemberScopes)
	}
	if dec.Grant == nil {
		return nil
	}
	return domain.BreakGlassScopes(dec.Grant.IncludeFilesystem)
}

func persistGatewayTicket(ctx context.Context, q *sqlc.Queries, tokenHash string, expiresAt time.Time, binding gatewayTicketBinding) (string, error) {
	if binding.Purpose == GatewayTicketPurposePreview {
		current, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: binding.TenantID, ID: binding.InstanceID})
		if err != nil {
			return "", notFoundOr(err, "instance")
		}
		if current.OwnerID != binding.UserID || binding.AccessKind != instanceAccessOwner || current.State != string(domain.StateRunning) {
			return "", errs.NotFound("instance")
		}
		binding.Run = instanceRunGeneration(current)
	}
	if binding.Version.Validate() != nil || len(binding.Scopes) == 0 || binding.SessionID == "" || binding.Run.RuntimeID == "" {
		return "", errors.New("incomplete gateway ticket binding")
	}
	ticketID := ids.New(ids.GatewayTicket)
	accessKind := pgtype.Text{String: string(binding.AccessKind), Valid: true}
	grantID := pgtype.Text{String: binding.GrantID, Valid: binding.GrantID != ""}
	versionState := pgtype.Text{String: binding.Version.State, Valid: true}
	err := q.CreateGatewayTicket(ctx, sqlc.CreateGatewayTicketParams{
		ID: ticketID, TenantID: binding.TenantID, InstanceID: binding.InstanceID, UserID: binding.UserID,
		SessionID: binding.SessionID, TokenHash: tokenHash, Purpose: binding.Purpose, Port: binding.Port,
		ExpiresAt: ts(expiresAt), AccessKind: accessKind, GrantID: grantID, AccessScopes: binding.Scopes,
		ClientVersionState: versionState, ClientVersionParts: binding.Version.MarshalParts(),
		RunOpID:          pgtype.Text{String: binding.Run.OperationID, Valid: true},
		RuntimeID:        pgtype.Text{String: binding.Run.RuntimeID, Valid: true},
		MutationSeq:      pgtype.Int8{Int64: binding.Run.MutationSeq, Valid: true},
		PolicyGeneration: pgtype.Int8{Int64: binding.Run.PolicyGeneration, Valid: true},
	})
	if err != nil {
		return "", err
	}
	return ticketID, nil
}

func ownedInstance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, p authz.Principal) (sqlc.AgentInstance, error) {
	inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: tenantID, ID: instanceID})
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
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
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
		current, err := ownedInstance(ctx, q, sc.TenantID, instanceID, p)
		if err != nil {
			return err
		}
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, current); err != nil {
			return err
		}
		if !sameInstanceRun(inst, current) || current.State != string(domain.StateRunning) {
			return errs.New(errs.CodeInstanceUnavailable, "instance changed during pairing")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "connectInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"pairing_id": pairing.ID, "scopes": len(pairing.Scopes)},
		})
	}); err != nil {
		if aborter, ok := s.conn.Pairing.(interface {
			AbortBreakGlassPairing(context.Context, sqlc.AgentInstance, string) error
		}); ok && pairing.ID != "" {
			abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = aborter.AbortBreakGlassPairing(abortCtx, inst, pairing.ID)
		}
		return nil, fmt.Errorf("recheck connect %s: %w", instanceID, err)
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
		inst, err := q.GetInstanceForShare(ctx, sqlc.GetInstanceForShareParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		row, dec, err := loadAccessDecision(ctx, q, sc.TenantID, instanceID, p.UserID, s.clock.Now(), true)
		if err != nil {
			return err
		}
		if err := decisionError(dec); err != nil {
			return err
		}
		if err := checkLoginSession(ctx, q, s.clock.Now()); err != nil {
			return err
		}
		if err := checkClientVersionForInstance(ctx, q, inst); err != nil {
			return err
		}
		if err := q.DeleteExpiredGatewayTickets(ctx, sqlc.DeleteExpiredGatewayTicketsParams{
			TenantID: sc.TenantID, Before: ts(s.clock.Now().Add(-time.Hour)),
		}); err != nil {
			return err
		}
		out.ExpiresAt = s.clock.Now().Add(GatewayTicketTTL)
		version := clientVersionEvidenceFromContext(ctx)
		ticketID, err := persistGatewayTicket(ctx, q, hash, out.ExpiresAt, gatewayTicketBinding{
			TenantID: sc.TenantID, InstanceID: row.ID, UserID: p.UserID, SessionID: id.SessionID,
			Purpose: GatewayTicketPurposeInstance, AccessKind: dec.Kind, GrantID: accessGrantID(dec.Grant),
			Scopes: accessScopesForDecision(dec), Version: version, Run: instanceRunGeneration(inst),
		})
		if err != nil {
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
