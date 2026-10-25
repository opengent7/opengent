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

// InstanceTunnelTokenTTL 是实例引导令牌的有效期：只需覆盖实例启动到 Runtime Agent 注册的时间（含拉取镜像）。
const InstanceTunnelTokenTTL = 30 * time.Minute

// tunnelClosedStates 是不再接受实例隧道的状态：删除流程中的实例的证书视为已吊销。
var tunnelClosedStates = []string{string(domain.StateDeletePending), string(domain.StateDeleting), string(domain.StatePurged)}

// 实例 Runtime Agent 的引导环境变量（实例主动隧道）。
const (
	// EnvTunnelEnroll 指定实例兑换引导令牌的注册服务地址。
	EnvTunnelEnroll = sandbox.EnrollEnv
	// EnvTunnelHub 指定实例主动隧道的 Hub 地址。
	EnvTunnelHub = sandbox.HubEnv
	// EnvTunnelServerName 指定校验隧道服务端证书时使用的名称。
	EnvTunnelServerName = "OPENGENT_TUNNEL_SERVER_NAME"
	// EnvTunnelCAFingerprint 指定注册时固定信任的平台 CA 指纹。
	EnvTunnelCAFingerprint = "OPENGENT_TUNNEL_CA_FINGERPRINT"
	// EnvTunnelToken 传递用于兑换实例证书的一次性引导令牌。
	EnvTunnelToken = "OPENGENT_TUNNEL_TOKEN" //nolint:gosec // 环境变量名，不是凭据
	// EnvCredentialEndpoint 是模型凭据代换端点的 host:port（D-057，M2 V2）。
	EnvCredentialEndpoint = sandbox.CredentialEnv
	// EnvInstanceTunnel 为 "1" 时 Runtime Agent 以实例证书建立实例主动隧道（没有节点的目标）。
	EnvInstanceTunnel = "OPENGENT_INSTANCE_TUNNEL"
	// EnvEgressMode 是沙箱目标的出站方式（M7-6）：platform 时 Runtime Agent 不给 Agent 进程设置代理、不启用回环 DNS 与透明
	// 入口（出站由沙箱平台的原生策略执行、直连互联网）。其余情况不设置（tunnel）。
	EnvEgressMode = "OPENGENT_EGRESS_MODE"
)

// errInstanceTunnelClosed 表示实例已删除或证书已被取代。
var errInstanceTunnelClosed = errors.New("instance tunnel is closed")

// InstanceTunnelService 管理实例主动隧道的身份（需求文档 §8.8.3；M2 U3）：为启动中的实例签发一次性引导令牌，在注册服务中
// 兑换令牌并登记证书序列号，在 Tunnel Hub 中校验连接、心跳与证书续期。实现 tunnel.InstanceRedeemer 与
// tunnel.InstanceHandler。
type InstanceTunnelService struct {
	store   Store
	clock   clock.Clock
	install InstallInfo
	logger  *slog.Logger
	// egressSync 在实例隧道连上后立即触发一次出站策略同步（D-061；收到策略之前出站全部拒绝）。
	egressSync func(ctx context.Context) error
}

// SetEgressSync 设置实例隧道连上后触发出站策略同步的函数（Gateway 组装时注入）。
func (s *InstanceTunnelService) SetEgressSync(f func(ctx context.Context) error) { s.egressSync = f }

// RecordEgressBlocks 保存 Gateway 在实例主动隧道上拦截的出站记录（D-061）：只接受没有节点的实例。
func (s *InstanceTunnelService) RecordEgressBlocks(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	return storeEgressBlocks(ctx, s.store, msg.GetEgressBlocks(), func(q *sqlc.Queries, tenantID, instanceID string) (blockInstance, error) {
		r, err := q.GetTunnelInstanceForBlock(ctx, sqlc.GetTunnelInstanceForBlockParams{TenantID: tenantID, ID: instanceID})
		return blockInstance(r), err
	})
}

// NewInstanceTunnelService 创建 InstanceTunnelService。install 给出实例访问注册服务与 Tunnel Hub 的地址（与节点安装命令
// 相同）；只在注册服务与 Hub 中使用时可以为零值。
func NewInstanceTunnelService(st Store, clk clock.Clock, install InstallInfo, logger *slog.Logger) *InstanceTunnelService {
	return &InstanceTunnelService{store: st, clock: clk, install: install, logger: logger}
}

var (
	_ tunnel.InstanceRedeemer = (*InstanceTunnelService)(nil)
	_ tunnel.InstanceHandler  = (*InstanceTunnelService)(nil)
)

// BootstrapEnv 为一次启动签发引导令牌，返回注入实例的环境变量（生命周期控制器每次下发 Ensure 时调用；M2 U3、V1）。
// tunneled 为 true（access=instance-tunnel）时还要求 Tunnel Hub 地址，并让 Runtime Agent 建立实例主动隧道。令牌只保存
// 哈希。
//
// 沙箱目标上的实例按平台入口（D-080）选择地址：实例记录了沙箱创建时的入口时沿用（沙箱的出站放行在创建时确定，暂停后
// 恢复不变），否则取目标当前的入口并记录；重建与恢复归档清除放置时一并清除记录，新沙箱按目标当前的入口创建。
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

// instancePlatformEntry 返回实例本次启动使用的平台入口（D-080）：不在沙箱目标上时为 direct（不记录）；否则沿用实例记录的
// 入口，没有记录时取目标当前的入口并记录。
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

// RedeemInstance 实现 tunnel.InstanceRedeemer：令牌必须存在、未过期、未使用，实例不在删除流程中；在同一事务中签发证书、
// 登记序列号并标记令牌已用。
func (s *InstanceTunnelService) RedeemInstance(ctx context.Context, token string, sign func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
	if !strings.HasPrefix(token, tunnel.InstanceTokenPrefix) || len(token) > 256 {
		return "", "", nil, tunnel.ErrInvalidToken
	}
	var (
		instanceID, targetID string
		cert                 *x509.Certificate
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
		instanceID, targetID = inst.ID, inst.TargetID.String
		return nil
	})
	if err != nil {
		return "", "", nil, err
	}
	return instanceID, targetID, cert, nil
}

// InstanceConnected 实现 tunnel.InstanceHandler：只接受实例当前的证书，删除流程中的实例被拒绝。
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
	return nil
}

// InstanceMessage 实现 tunnel.InstanceHandler。心跳时确认实例仍存在：删除后结束会话（ErrNodeRemoved）。状态与对账由
// API 型 Provider 以平台接口为准，这里只记录调试日志。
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

// InstanceDisconnected 实现 tunnel.InstanceHandler。
func (s *InstanceTunnelService) InstanceDisconnected(ctx context.Context, instanceID string) {
	s.logger.InfoContext(ctx, "instance tunnel disconnected", "instance_id", instanceID)
}

// InstanceCertificateRenewed 实现 tunnel.InstanceHandler：只有当前证书可以续期。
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

// identity 读取实例的隧道身份；实例不存在或在删除流程中返回 errInstanceTunnelClosed。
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
