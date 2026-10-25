package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 自定义镜像的管理开关（产品负责人 2026-10-24，domain/image_switches.go）在服务层的执行：租户开关叠加平台下限、超级管理员
// 在租户视图中的只读（第 64 项）、修订发布的 when_idle 生效（第 78 项）、节点回收阈值的下发（第 78 项）。

// tenantImageSwitches 返回租户镜像策略与叠加平台下限后的开关。
func tenantImageSwitches(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.ImagePolicy, domain.ImageSwitches, error) {
	settings, err := imageBuildSettings(ctx, q)
	if err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	p, err := domain.ParseImagePolicy(t.ImagePolicy)
	if err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	return p, domain.EffectiveImageSwitches(settings, p), nil
}

// errSuperAdminReadOnly 是平台把超级管理员在租户视图中的镜像权限设为只读时的错误（第 64 项）。
func errSuperAdminReadOnly() error {
	return errs.New(errs.CodePermissionDenied, "super admins have read-only access to custom images in tenant view").
		WithDetails(map[string]any{"reason": "super_admin_read_only"})
}

// superAdminViewer 报告调用者是以超级管理员身份进入租户视图（自己不是该租户的租户管理员）。
func superAdminViewer(p authz.Principal) bool {
	return p.SuperAdmin && p.TenantRole != authz.TenantAdmin
}

// checkImageWritable 在平台设置 super_admin_tenant_image_access = read_only 时拒绝超级管理员在租户视图中的自定义镜像写操作
// （第 64 项）。本身是该租户管理员的超级管理员按租户管理员处理，不受影响。
func checkImageWritable(ctx context.Context, q *sqlc.Queries, p authz.Principal) error {
	if !superAdminViewer(p) {
		return nil
	}
	settings, err := imageBuildSettings(ctx, q)
	if err != nil {
		return err
	}
	if settings.SuperAdminTenantImageAccess == domain.SuperAdminImageAccessReadOnly {
		return errSuperAdminReadOnly()
	}
	return nil
}

// withWrite 与 withAccess 相同，并先执行 checkImageWritable（自定义镜像与租户镜像策略的写操作）。
func (s *CustomImageService) withWrite(ctx context.Context, fn func(q *sqlc.Queries, a imageAccess) error) error {
	return s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if err := checkImageWritable(ctx, q, a.p); err != nil {
			return err
		}
		return fn(q, a)
	})
}

// imagePolicyAuditParams 是租户镜像策略修改的审计参数（全部字段，便于对照修改前后）。
func imagePolicyAuditParams(p domain.ImagePolicy) map[string]any {
	return map[string]any{
		"require_project_approval": p.RequireProjectApproval, "scan_block_severity": p.ScanBlockSeverity,
		"scan_block_unfixed": p.ScanBlockUnfixed, "allow_scan_waiver": p.AllowScanWaiver,
		"build_before_approval": p.BuildBeforeApproval, "secret_scan_scope": p.SecretScanScope,
		"verification_mode": p.VerificationMode, "require_tenant_image_verification": p.RequireTenantImageVerification,
		"blocked_runtime_action": p.BlockedRuntimeAction, "blocked_runtime_grace_hours": p.BlockedRuntimeGraceHours,
		"upgrade_when_image_not_ready": p.UpgradeWhenImageNotReady, "revision_rollout": p.RevisionRollout,
	}
}

// ---------- 修订发布的 when_idle（第 78 项） ----------

// sweepWhenIdleImages 重启带 when_idle 待生效镜像变更、构建已就绪且空闲的运行中实例（发布计划的周期任务中执行，与
// when_idle 发布计划使用同一个空闲判断与重启路径 restartIdle）。构建未就绪的实例等待下一轮。
func (s *RuntimeRolloutService) sweepWhenIdleImages(ctx context.Context, now time.Time) error {
	after := ""
	for {
		var rows []sqlc.AgentInstance
		err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListWhenIdleImageInstances(ctx, sqlc.ListWhenIdleImageInstancesParams{AfterID: after, MaxRows: runtimeRolloutBatch})
			return err
		})
		if err != nil {
			return fmt.Errorf("list when-idle image instances: %w", err)
		}
		for _, inst := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.restartForImage(ctx, inst, now); err != nil {
				return fmt.Errorf("restart instance %s for its image: %w", inst.ID, err)
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeRolloutService) restartForImage(ctx context.Context, candidate sqlc.AgentInstance, now time.Time) error {
	inUse := s.inUse(ctx, candidate, now)
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: candidate.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: candidate.TenantID, ID: candidate.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		pending, err := domain.ParsePendingImage(inst.PendingImage)
		if err != nil || pending == nil || !pending.WhenIdle || inst.State != string(domain.StateRunning) {
			return err
		}
		ready, err := pendingImageReady(ctx, q, inst, pending)
		if err != nil || !ready {
			return err
		}
		op, err := s.restartIdle(ctx, q, tx, inst, inUse, now)
		if err != nil || op == nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "applyCustomImageWhenIdle",
			ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "custom_image_id": inst.CustomImageID.String},
		})
	})
}

// pendingImageReady 报告实例的待生效镜像在（待生效或当前的）Runtime 版本上是否已有可用构建：没有时重启不会换镜像
// （lifecycle.ApplyPending 保留当前镜像），不必打断成员。
func pendingImageReady(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, pending *domain.PendingImage) (bool, error) {
	if pending.CustomImageID == nil {
		return true, nil
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: *pending.CustomImageID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	runtimeID := inst.RuntimeVersionID
	if inst.PendingRuntimeVersionID.Valid {
		runtimeID = inst.PendingRuntimeVersionID.String
	}
	_, _, ok, err := lifecycle.ImageBuildFor(ctx, q, inst, img, runtimeID)
	return ok, err
}

// ---------- 节点设置的下发（第 78 项） ----------

// NodeSettingsSyncer 把平台的节点设置（镜像回收阈值）下发到在线节点：每个节点记下最近一次下发的摘要，摘要变化或节点重连
// （UpdateNodeOnConnect 清空摘要）时重新下发。与出站策略同一个周期任务执行（30 秒）。
type NodeSettingsSyncer struct {
	store  Store
	nodes  NodeSender
	logger *slog.Logger
}

// NewNodeSettingsSyncer 创建 NodeSettingsSyncer。
func NewNodeSettingsSyncer(s Store, nodes NodeSender, logger *slog.Logger) *NodeSettingsSyncer {
	return &NodeSettingsSyncer{store: s, nodes: nodes, logger: logger}
}

// nodeSettingsMessage 返回节点设置消息与内容摘要。
func nodeSettingsMessage(s domain.ImageBuildSettings) (*tunnelv1.NodeSettings, string, error) {
	gc := s.NodeImageGC
	msg := &tunnelv1.NodeSettings{ImageGc: &tunnelv1.NodeImageGC{
		MinIdleSeconds: int64(gc.MinIdle().Seconds()), MaxIdleSeconds: int64(gc.MaxIdle().Seconds()),
		MaxCacheBytes: gc.MaxCacheBytes(), RootfsUnreferencedSeconds: int64(gc.RootfsTTL().Seconds()),
	}}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	msg.Version = hex.EncodeToString(sum[:16])
	return msg, msg.Version, nil
}

// SyncNodeSettings 向摘要不同的在线节点下发节点设置；单个节点发送失败只记日志，下一轮重试。
func (n *NodeSettingsSyncer) SyncNodeSettings(ctx context.Context, now time.Time) error {
	var (
		rows     []sqlc.ListNodeSettingsNodesRow
		settings domain.ImageBuildSettings
	)
	if err := n.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if settings, err = imageBuildSettings(ctx, q); err != nil {
			return err
		}
		rows, err = q.ListNodeSettingsNodes(ctx, ts(now.Add(-2*time.Minute)))
		return err
	}); err != nil {
		return fmt.Errorf("list nodes for settings: %w", err)
	}
	msg, version, err := nodeSettingsMessage(settings)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.NodeSettingsHash == version {
			continue
		}
		if err := n.nodes.SendControl(ctx, r.ID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_NodeSettings{NodeSettings: msg}}); err != nil {
			n.logger.DebugContext(ctx, "node settings not delivered", "node_id", r.ID, "error", err)
			continue
		}
		if err := n.store.WithScope(ctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries) error {
			return q.SetNodeSettingsHash(ctx, sqlc.SetNodeSettingsHashParams{TenantID: r.TenantID, ID: r.ID, NodeSettingsHash: version})
		}); err != nil {
			return fmt.Errorf("record node settings of %s: %w", r.ID, err)
		}
	}
	return nil
}

// checkBuildBeforeApproval 在租户关闭"审批前可构建"（第 50 项）时拒绝待审批修订的构建与重新扫描。
func checkBuildBeforeApproval(ctx context.Context, q *sqlc.Queries, tenantID string, rev sqlc.CustomImageRevision) error {
	if rev.ApprovalStatus != domain.ApprovalPending {
		return nil
	}
	policy, _, err := tenantImageSwitches(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if domain.RevisionBuildBlockedByApproval(rev.ApprovalStatus, policy.BuildBeforeApproval) {
		return errs.New(errs.CodeImageApprovalRequired, "the revision must be approved by a tenant admin before it can be built").
			WithDetails(map[string]any{"revision": rev.Revision, "approval_status": rev.ApprovalStatus, "reason": "build_before_approval_disabled"})
	}
	return nil
}

// tenantSecretScanScope 返回租户的疑似密钥检测范围（第 52 项）。
func tenantSecretScanScope(ctx context.Context, q *sqlc.Queries, tenantID string) (string, error) {
	policy, _, err := tenantImageSwitches(ctx, q, tenantID)
	if err != nil {
		return "", err
	}
	return policy.SecretScanScope, nil
}

// ---------- 构建服务开启后补发 K8s 凭据告警通知（第 88 项） ----------

// RecordImageBuildService 在启动时记录构建服务是否开启（buildOn = image_build.enabled 且启用平台仓库）。构建服务由关闭
// 变为开启、且平台设置 notify_existing_k8s_warnings 开启时，对已存在的 custom_image_pull_secret 告警（凭据健康的模式 B
// 集群）给租户管理员补发一次通知（默认不补发：通知只在告警新出现时发送）。多个副本同时启动时只有更新了记录的副本补发。
// 返回补发的集群数。
func (s *TargetService) RecordImageBuildService(ctx context.Context, buildOn bool) (int, error) {
	var (
		mails    []pendingMail
		notified int
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		changed, err := q.SetImageBuildServiceOn(ctx, buildOn)
		if err != nil || changed == 0 || !buildOn {
			return err
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil || !settings.NotifyExistingK8sWarnings {
			return err
		}
		rows, err := q.ListK8sAPITargets(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if !row.Healthy || len(row.CheckResult) == 0 {
				continue // 凭据不健康时已有失效通知；恢复健康后告警按新出现通知
			}
			var res k8s.CheckResult
			if err := json.Unmarshal(row.CheckResult, &res); err != nil {
				return fmt.Errorf("decode check result of %s: %w", row.ID, err)
			}
			for _, w := range res.Warnings {
				if w.Code != k8s.WarningCustomImagePullSecret {
					continue
				}
				m, err := s.notifyK8sCredential(ctx, q, row, "k8s_custom_image_permission_missing", truncate(w.Message, 300))
				if err != nil {
					return err
				}
				mails = append(mails, m...)
				notified++
				if err := s.audit.Record(ctx, q, audit.Entry{
					TenantID: row.TenantID, ActorType: audit.ActorSystem, ActorID: "k8s-api", Action: "notifyExistingK8sCredentialWarning",
					ResourceType: "target", ResourceID: row.ID, Params: map[string]any{"warning": w.Code, "reason": "image_build_enabled"},
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("record image build service state: %w", err)
	}
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil && s.logger != nil {
			s.logger.DebugContext(ctx, "kubernetes credential mail not sent", "template", m.key, "error", err)
		}
	}
	return notified, nil
}
