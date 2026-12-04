package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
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

// GatewayTicketTTL 是 Gateway 一次性票据的有效期（需求文档 §7.3）。
const GatewayTicketTTL = 60 * time.Second

// GatewayTicketPrefix 是 Gateway 票据的前缀。
const GatewayTicketPrefix = "ogt_"

// ConnectResult 是 :connect 的结果：实例地址与一次性配对凭据（只在响应中出现，不写日志与审计）。
type ConnectResult struct {
	EnvironmentURL string
	PairingURL     string
	Credential     string
	ExpiresAt      string
}

// GatewayTicket 是签发的一次性票据。
type GatewayTicket struct {
	Ticket    string
	ExpiresAt time.Time
}

// ownedInstance 加载实例并要求调用者是所有者（需求文档 §3.2 成员私有）：看不到实例时 NOT_FOUND，
// 管理员能看到但不是所有者时 PERMISSION_DENIED（进入他人实例需要 Break-glass，P1）。
func ownedInstance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, p authz.Principal) (sqlc.AgentInstance, error) {
	inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return inst, errs.NotFound("instance")
	}
	if err != nil {
		return inst, err
	}
	if _, err := instanceAccess(ctx, q, inst, p); err != nil {
		return inst, err
	}
	if inst.OwnerID != p.UserID {
		return inst, errs.New(errs.CodePermissionDenied, "only the owner can enter the instance")
	}
	return inst, nil
}

// Connect 为实例所有者签发一次性配对凭据并返回实例地址（需求文档 §7.3"平台代签"）。
func (s *InstanceService) Connect(ctx context.Context, instanceID string) (*ConnectResult, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var inst sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if inst, err = ownedInstance(ctx, q, sc.TenantID, instanceID, p); err != nil {
			return err
		}
		if inst.State == string(domain.StateHibernated) {
			return nil // 在事务外唤醒（WakeForAccess 自己加锁）
		}
		if err := wakeFailure(ctx, q, inst); err != nil {
			return err
		}
		return connectStateErr(inst)
	})
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", instanceID, err)
	}
	// 需求文档 §5.2.1：对休眠的实例 :connect 触发唤醒并返回 INSTANCE_WAKING。
	if inst.State == string(domain.StateHibernated) {
		return nil, s.WakeForAccess(ctx, sc.TenantID, instanceID, p.UserID)
	}
	// 沙箱平台可能在后台续期间隔内自动暂停沙箱（例如到达平台单次运行上限）：进入时先核验，已暂停则立即同步为休眠并唤醒。
	if inst.State == string(domain.StateRunning) && s.conn.SandboxRenew != nil && inst.TargetID.Valid && !inst.NodeID.Valid {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		perr := s.conn.SandboxRenew(pctx, provider.Instance{ID: inst.ID, TenantID: inst.TenantID, TargetID: inst.TargetID.String})
		cancel()
		if errors.Is(perr, sandbox.ErrSandboxPaused) {
			if changed, curState, herr := markSandboxHibernated(ctx, s.store, sc.TenantID, instanceID); herr == nil && (changed || curState == string(domain.StateHibernated)) {
				return nil, s.WakeForAccess(ctx, sc.TenantID, instanceID, p.UserID)
			}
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

// connectStateErr 按 §5.2.1 的 :connect 列判断实例能否连接。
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

// IssueGatewayTicket 为实例所有者签发 WebSocket 升级用的一次性票据（60 秒，只能使用一次，绑定实例与当前登录会话）。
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
		inst, err := ownedInstance(ctx, q, sc.TenantID, instanceID, p)
		var denied *errs.Error
		if errors.As(err, &denied) && denied.Code == errs.CodePermissionDenied {
			// 持有生效中受控访问授权的申请人也可以取票（Gateway 按授权放行，M5 B1）。
			if _, gerr := q.GetActiveBreakGlassGrant(ctx, sqlc.GetActiveBreakGlassGrantParams{
				TenantID: sc.TenantID, InstanceID: instanceID, RequesterID: p.UserID, Now: ts(now),
			}); gerr == nil {
				err = nil
			} else if !errors.Is(gerr, pgx.ErrNoRows) {
				return fmt.Errorf("load active break-glass grant: %w", gerr)
			}
		}
		if err != nil {
			return err
		}
		if err := q.DeleteExpiredGatewayTickets(ctx, sqlc.DeleteExpiredGatewayTicketsParams{
			TenantID: sc.TenantID, Before: ts(now.Add(-time.Hour)),
		}); err != nil {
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
			Action: "createGatewayTicket", ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"ticket_id": ticketID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("gateway ticket for %s: %w", instanceID, err)
	}
	return out, nil
}
