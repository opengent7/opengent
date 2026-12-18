package service

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	InstanceTunnelTokenTTL    = 30 * time.Minute
	defaultOperationWakeDelay = 40 * time.Millisecond
)

// 删除流程中的实例证书视为已吊销，拒绝隧道接入。
var tunnelClosedStates = []string{string(domain.StateDeletePending), string(domain.StateDeleting), string(domain.StatePurged)}

const (
	EnvTunnelEnroll        = sandbox.EnrollEnv
	EnvTunnelHub           = sandbox.HubEnv
	EnvTunnelServerName    = "OPENGENT_TUNNEL_SERVER_NAME"
	EnvTunnelCAFingerprint = "OPENGENT_TUNNEL_CA_FINGERPRINT"
	EnvTunnelToken         = "OPENGENT_TUNNEL_TOKEN" //nolint:gosec // 环境变量名，不是凭据
	EnvCredentialEndpoint  = sandbox.CredentialEnv
	EnvInstanceTunnel      = "OPENGENT_INSTANCE_TUNNEL"
	// 仅设为 platform 时注入，使 Runtime Agent 跳过本地代理/DNS 改由平台原生策略控制。
	EnvEgressMode = "OPENGENT_EGRESS_MODE"
)

var errInstanceTunnelClosed = errors.New("instance tunnel is closed")

type InstanceTunnelService struct {
	store   Store
	clock   clock.Clock
	install InstallInfo
	logger  *slog.Logger
	// 实例隧道连上后立即触发出站策略同步（收到策略前出站默认拒绝）。
	egressSync         func(ctx context.Context) error
	operationWake      func(ctx context.Context, operationID string)
	operationWakeDelay time.Duration
}

func (s *InstanceTunnelService) SetEgressSync(f func(ctx context.Context) error) { s.egressSync = f }

func (s *InstanceTunnelService) SetOperationWake(f func(ctx context.Context, operationID string)) {
	s.operationWake = f
}

func (s *InstanceTunnelService) RecordEgressBlocks(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	return storeEgressBlocks(ctx, s.store, msg.GetEgressBlocks(), func(q *sqlc.Queries, tenantID, instanceID string) (blockInstance, error) {
		r, err := q.GetTunnelInstanceForBlock(ctx, sqlc.GetTunnelInstanceForBlockParams{TenantID: tenantID, ID: instanceID})
		return blockInstance(r), err
	})
}

func NewInstanceTunnelService(st Store, clk clock.Clock, install InstallInfo, logger *slog.Logger) *InstanceTunnelService {
	return &InstanceTunnelService{store: st, clock: clk, install: install, logger: logger}
}

var (
	_ tunnel.InstanceRedeemer = (*InstanceTunnelService)(nil)
	_ tunnel.InstanceHandler  = (*InstanceTunnelService)(nil)
)

// 一次性引导令牌仅存哈希；沙箱出站放行创建时固化，故沿用已记录入口直至重建或恢复归档。
func (s *InstanceTunnelService) BootstrapEnv(ctx context.Context, inst sqlc.AgentInstance, tunneled bool) (map[string]string, error) {
	i := s.install
	if i.EnrollAddr == "" || i.ServerName == "" || i.CAFingerprint == "" {
		return nil, fmt.Errorf("%w: set tunnel.enroll_public_addr, tunnel.server_name and the platform CA", lifecycle.ErrIdentityUnconfigured)
	}
	raw, hash, err := auth.NewOpaqueToken(tunnel.InstanceTokenPrefix)
	if err != nil {
		return nil, err
	}
	var addrs PlatformAddrs
	egressMode := ""
	err = s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		entry, err := instancePlatformEntry(ctx, q, inst)
		if err != nil {
			return err
		}
		if tunneled && inst.TargetID.Valid {
			mode, err := q.GetSandboxTargetEgressMode(ctx, sqlc.GetSandboxTargetEgressModeParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("load egress mode of target %s: %w", inst.TargetID.String, err)
			}
			egressMode = mode
		}
		if addrs, err = i.PlatformEntry(entry); err != nil {
			return fmt.Errorf("%w: instance %s uses the public relay but tunnel.relay_entry is not set", lifecycle.ErrIdentityUnconfigured, inst.ID)
		}
		if tunneled && addrs.Hub == "" {
			return errors.New("instance tunnels need tunnel.hub_public_addr")
		}
		_, err = q.CreateInstanceTunnelToken(ctx, sqlc.CreateInstanceTunnelTokenParams{
			ID: ids.New(ids.InstanceTunnelToken), TenantID: inst.TenantID, InstanceID: inst.ID, TokenHash: hash,
			ExpiresAt: ts(s.clock.Now().Add(InstanceTunnelTokenTTL)),
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("issue instance tunnel token for %s: %w", inst.ID, err)
	}
	env := map[string]string{
		EnvTunnelEnroll: addrs.Enroll, EnvTunnelServerName: i.ServerName, EnvTunnelCAFingerprint: i.CAFingerprint, EnvTunnelToken: raw,
	}
	if tunneled {
		env[EnvTunnelHub], env[EnvInstanceTunnel] = addrs.Hub, "1"
		if egressMode == domain.SandboxEgressModePlatform {
			env[EnvEgressMode] = domain.SandboxEgressModePlatform
		}
	}
	if addrs.Credential != "" {
		env[EnvCredentialEndpoint] = addrs.Credential
	}
	return env, nil
}

func instancePlatformEntry(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (string, error) {
	if !inst.TargetID.Valid {
		return domain.PlatformEntryDirect, nil
	}
	current, err := q.GetSandboxTargetPlatformEntry(ctx, sqlc.GetSandboxTargetPlatformEntryParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlatformEntryDirect, nil
	}
	if err != nil {
		return "", fmt.Errorf("load platform entry of target %s: %w", inst.TargetID.String, err)
	}
	entry, err := q.ClaimInstancePlatformEntry(ctx, sqlc.ClaimInstancePlatformEntryParams{TenantID: inst.TenantID, ID: inst.ID, PlatformEntry: current})
	if err != nil {
		return "", fmt.Errorf("record platform entry of %s: %w", inst.ID, err)
	}
	return entry, nil
}

func (s *InstanceTunnelService) RedeemInstance(ctx context.Context, token string, sign func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
	if !strings.HasPrefix(token, tunnel.InstanceTokenPrefix) || len(token) > 256 {
		return "", "", nil, tunnel.ErrInvalidToken
	}
	var (
		tenantID, instanceID, targetID string
		cert                           *x509.Certificate
	)
	err := s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, _ pgx.Tx) error {
		t, err := q.LockInstanceTunnelTokenByHash(ctx, auth.HashToken(token))
		if errors.Is(err, pgx.ErrNoRows) {
			return tunnel.ErrInvalidToken
		}
		if err != nil {
			return err
		}
		if t.UsedAt.Valid || !t.ExpiresAt.Time.After(s.clock.Now()) {
			return tunnel.ErrInvalidToken
		}
		inst, err := q.GetInstanceTunnelIdentity(ctx, t.InstanceID)
		if err != nil {
			return err
		}
		if slices.Contains(tunnelClosedStates, inst.State) {
			return tunnel.ErrInvalidToken
		}
		if cert, err = sign(inst.ID); err != nil {
			return err
		}
		if err := q.SetInstanceTunnelCertSerial(ctx, sqlc.SetInstanceTunnelCertSerialParams{
			TenantID: inst.TenantID, ID: inst.ID, TunnelCertSerial: cert.SerialNumber.Text(16),
		}); err != nil {
			return err
		}
		if err := q.MarkInstanceTunnelTokenUsed(ctx, sqlc.MarkInstanceTunnelTokenUsedParams{ID: t.ID, UsedAt: ts(s.clock.Now())}); err != nil {
			return err
		}
		tenantID, instanceID, targetID = inst.TenantID, inst.ID, inst.TargetID.String
		return nil
	})
	if err != nil {
		return "", "", nil, err
	}
	// Docker/K8s 等直连实例不建立隧道（不回调 InstanceConnected），兑换证书后异步延迟唤醒等待中的 configure 操作，等待 runtime-agent 将证书落盘到 tmpfs。
	s.wakeActiveOperation(tenantID, instanceID, s.wakeDelay())
	return instanceID, targetID, cert, nil
}

func (s *InstanceTunnelService) wakeDelay() time.Duration {
	if s.operationWakeDelay > 0 {
		return s.operationWakeDelay
	}
	return defaultOperationWakeDelay
}

func (s *InstanceTunnelService) wakeActiveOperation(tenantID, instanceID string, delay time.Duration) {
	if s.operationWake == nil || tenantID == "" || instanceID == "" {
		return
	}
	wake := s.operationWake
	if delay < 0 {
		delay = 0
	}
	time.AfterFunc(delay, func() {
		wctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var opID string
		if qerr := s.store.WithScope(wctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			ops, err := q.ListInstanceOperationsPage(wctx, sqlc.ListInstanceOperationsPageParams{
				TenantID: tenantID, InstanceID: instanceID, PageLimit: 1,
			})
			if err == nil && len(ops) > 0 && (ops[0].Status == lifecycle.OpStatusPending || ops[0].Status == lifecycle.OpStatusRunning) {
				opID = ops[0].ID
			}
			return nil
		}); qerr == nil && opID != "" {
			wake(wctx, opID)
		}
	})
}

func (s *InstanceTunnelService) InstanceConnected(ctx context.Context, instanceID, serial string) error {
	inst, err := s.identity(ctx, instanceID)
	if err != nil {
		return err
	}
	if inst.TunnelCertSerial == "" || inst.TunnelCertSerial != serial {
		return fmt.Errorf("%w: certificate of %s was replaced", errInstanceTunnelClosed, instanceID)
	}
	s.logger.InfoContext(ctx, "instance tunnel connected", "instance_id", instanceID, "tenant_id", inst.TenantID)
	if s.egressSync != nil {
		if err := s.egressSync(ctx); err != nil {
			s.logger.WarnContext(ctx, "trigger egress policy sync", "instance_id", instanceID, "error", err)
		}
	}
	// InstanceConnected 在 Hub 登记会话前瞬间回调，异步延迟查询并唤醒，既不阻塞会话注册又确保拨号时会话已就位。
	s.wakeActiveOperation(inst.TenantID, instanceID, s.wakeDelay())
	return nil
}

func (s *InstanceTunnelService) InstanceMessage(ctx context.Context, instanceID string, msg *tunnelv1.AgentMessage) error {
	if msg.GetHeartbeat() == nil {
		s.logger.DebugContext(ctx, "instance tunnel message", "instance_id", instanceID, "type", fmt.Sprintf("%T", msg.GetPayload()))
		return nil
	}
	if _, err := s.identity(ctx, instanceID); err != nil {
		if errors.Is(err, errInstanceTunnelClosed) {
			return fmt.Errorf("%w: %w", tunnel.ErrNodeRemoved, err)
		}
		return err
	}
	return nil
}

func (s *InstanceTunnelService) InstanceDisconnected(ctx context.Context, instanceID string) {
	s.logger.InfoContext(ctx, "instance tunnel disconnected", "instance_id", instanceID)
}

func (s *InstanceTunnelService) InstanceCertificateRenewed(ctx context.Context, instanceID, oldSerial, newSerial string) error {
	var rows int64
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.RenewInstanceTunnelCertSerial(ctx, sqlc.RenewInstanceTunnelCertSerialParams{
			ID: instanceID, OldSerial: oldSerial, NewSerial: newSerial, ClosedStates: tunnelClosedStates,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("renew instance tunnel certificate of %s: %w", instanceID, err)
	}
	if rows == 0 {
		return fmt.Errorf("%w: %s", errInstanceTunnelClosed, instanceID)
	}
	return nil
}

func (s *InstanceTunnelService) identity(ctx context.Context, instanceID string) (sqlc.GetInstanceTunnelIdentityRow, error) {
	var inst sqlc.GetInstanceTunnelIdentityRow
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstanceTunnelIdentity(ctx, instanceID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return inst, fmt.Errorf("%w: %s does not exist", errInstanceTunnelClosed, instanceID)
	}
	if err != nil {
		return inst, err
	}
	if slices.Contains(tunnelClosedStates, inst.State) {
		return inst, fmt.Errorf("%w: %s is being deleted", errInstanceTunnelClosed, instanceID)
	}
	return inst, nil
}
