package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 自定义镜像的构建流水线（CI3，plan-custom-images.md 第四节）：控制面排队、选择构建机、经隧道下发 RunImageBuild；
// 构建机回报阶段、结果与日志（NodeService 写库），清扫任务处理超时、取消宽限与构建机失联，并删除过期日志。

const (
	// imageBuildDispatchBatch 是一次派发最多检查的排队构建数。
	imageBuildDispatchBatch = 50
	// imageBuildLostAfter 是构建机多久没有回报某个进行中的构建（心跳中的进行中列表、阶段或日志）后按失联结束。
	imageBuildLostAfter = 3 * time.Minute
	// imageBuildCancelGrace 是取消请求后等待构建机回报的时间，过后直接标记 cancelled。
	imageBuildCancelGrace = 2 * time.Minute
	// imageBuildLogBatch 是一次清扫删除的过期日志分块数上限（每次清扫最多删除 10 批）。
	imageBuildLogBatch = 1000
	// maxBuildLogPage 是日志接口一页的分块数上限（每块 ≤ 64 KiB）。
	maxBuildLogPage = 64
)

// ImageBuildConfig 是构建服务的部署配置。
type ImageBuildConfig struct {
	// RequireSandbox 为真时构建容器只能在有 gVisor / Kata 的构建机上运行（多租户部署的默认，D-081）。
	RequireSandbox bool
	// AllowTenantBuilders 为真时 build_enabled 的租户机器可以构建本租户的镜像（单租户部署）。
	AllowTenantBuilders bool
	// ScanDBRepositories / ScanJavaDBRepositories 是漏洞库来源（CI4，下发给构建机；为空表示只用构建机上已有的库）。
	ScanDBRepositories, ScanJavaDBRepositories []string
}

// BuildEgressSource 返回构建容器的出站规则（*EgressService 满足）。
type BuildEgressSource interface {
	// BuildEgressRules 合并租户与项目的构建出站规则，供构建容器启动时使用。
	BuildEgressRules(ctx context.Context, tenantID, projectID string, now time.Time) (*tunnelv1.EgressRules, error)
}

// ImageBuildService 派发与清扫构建（River 任务 image_build_sweep）。
type ImageBuildService struct {
	store    Store
	audit    *audit.Recorder
	clk      clock.Clock
	cfg      ImageBuildConfig
	nodes    tunnel.NodeControl
	registry *RegistryService
	egress   BuildEgressSource
	logger   *slog.Logger
}

// NewImageBuildService 创建 ImageBuildService。registry 必须已启用（推送令牌与仓库地址）。
func NewImageBuildService(s Store, rec *audit.Recorder, clk clock.Clock, cfg ImageBuildConfig, nodes tunnel.NodeControl,
	registry *RegistryService, egress BuildEgressSource, logger *slog.Logger,
) *ImageBuildService {
	if clk == nil {
		clk = clock.Real{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ImageBuildService{store: s, audit: rec, clk: clk, cfg: cfg, nodes: nodes, registry: registry, egress: egress, logger: logger}
}

func imageBuildSettings(ctx context.Context, q *sqlc.Queries) (domain.ImageBuildSettings, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return domain.ImageBuildSettings{}, fmt.Errorf("get platform image build settings: %w", err)
	}
	settings, err := domain.ParseImageBuildSettings(ps.ImageBuild)
	if err != nil {
		return settings, fmt.Errorf("decode platform image build settings: %w", err)
	}
	return settings, nil
}

// SweepImageBuilds 结束超时、取消与失联的构建，派发排队中的构建，删除过期日志。
func (s *ImageBuildService) SweepImageBuilds(ctx context.Context, now time.Time) error {
	var (
		settings domain.ImageBuildSettings
		overdue  []sqlc.CustomImageBuild
	)
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if settings, err = imageBuildSettings(ctx, q); err != nil {
			return err
		}
		overdue, err = q.ListOverdueImageBuilds(ctx, sqlc.ListOverdueImageBuildsParams{
			Now: ts(now), CancelBefore: ts(now.Add(-imageBuildCancelGrace)), LostBefore: ts(now.Add(-imageBuildLostAfter)),
		})
		return err
	}); err != nil {
		return fmt.Errorf("list overdue image builds: %w", err)
	}
	for _, b := range overdue {
		if err := s.expire(ctx, b, now); err != nil {
			s.logger.WarnContext(ctx, "expire image build", "tenant_id", b.TenantID, "build_id", b.ID, "error", err)
		}
	}
	if err := s.dispatch(ctx, settings, now); err != nil {
		return err
	}
	s.tagSucceeded(ctx)
	return s.purgeLogs(ctx, settings.LogRetentionCutoff(now))
}

// tagSucceeded 给成功的构建在仓库中打排查标签 r<修订>-<Runtime 版本>-<架构>（staging 标签之外；实例只按 digest 引用）。
// 失败只记日志，下一次清扫重试。
func (s *ImageBuildService) tagSucceeded(ctx context.Context) {
	if !s.registry.CanTag() {
		return
	}
	var rows []sqlc.ListUntaggedImageBuildsRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListUntaggedImageBuilds(ctx, 20)
		return err
	}); err != nil {
		s.logger.WarnContext(ctx, "list untagged image builds", "error", err)
		return
	}
	for _, r := range rows {
		tag := domain.ImageTag(r.Revision, r.RuntimeVersion, r.Platform)
		if err := s.registry.TagImage(ctx, r.TenantID, r.ImageRef, tag); err != nil {
			s.logger.WarnContext(ctx, "tag custom image build", "tenant_id", r.TenantID, "build_id", r.ID, "error", err)
			continue
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries) error {
			return q.SetImageBuildTag(ctx, sqlc.SetImageBuildTagParams{ImageTag: tag, TenantID: r.TenantID, ID: r.ID})
		}); err != nil {
			s.logger.WarnContext(ctx, "record custom image tag", "build_id", r.ID, "error", err)
		}
	}
}

// expire 结束一个超时、取消宽限已过或构建机失联的构建，并尽力通知构建机清理。
func (s *ImageBuildService) expire(ctx context.Context, b sqlc.CustomImageBuild, now time.Time) error {
	status, code, msg, reason := domain.BuildFailed, domain.BuildErrBuilderLost, "the build machine stopped reporting this build", "cancelled"
	switch {
	case b.DeadlineAt.Valid && b.DeadlineAt.Time.Before(now):
		code, msg, reason = domain.BuildErrTimeout, "the build exceeded its time limit", "timeout"
	case b.CancelRequestedAt.Valid:
		status, code, msg = domain.BuildCancelled, "", ""
	}
	if b.BuilderNodeID.Valid {
		s.sendCancel(ctx, b.BuilderNodeID.String, b.ID, reason)
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		_, err := finishImageBuild(ctx, q, s.audit, b, buildResult{Status: status, Code: code, Message: msg}, now)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // 已经结束
		}
		return err
	})
}

func (s *ImageBuildService) sendCancel(ctx context.Context, nodeID, buildID, reason string) {
	if s.nodes == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := s.nodes.Send(sctx, nodeID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_CancelImageBuild{
		CancelImageBuild: &tunnelv1.CancelImageBuild{BuildId: buildID, Reason: reason},
	}})
	if err != nil {
		s.logger.DebugContext(ctx, "cancel not delivered to build machine", "build_id", buildID, "node_id", nodeID, "error", err)
	}
}

// dispatch 按创建顺序派发排队中的构建：每租户进行中的构建不超过 max_concurrent_per_tenant；本月构建分钟用尽的构建以
// QUOTA_EXCEEDED 结束；没有空闲构建机时留在队列中。
func (s *ImageBuildService) dispatch(ctx context.Context, settings domain.ImageBuildSettings, now time.Time) error {
	var (
		queued []sqlc.CustomImageBuild
		active []sqlc.CountActiveImageBuildsByTenantRow
		rows   []sqlc.ListImageBuilderNodesRow
	)
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if queued, err = q.ListQueuedImageBuilds(ctx, imageBuildDispatchBatch); err != nil || len(queued) == 0 {
			return err
		}
		if active, err = q.CountActiveImageBuildsByTenant(ctx); err != nil {
			return err
		}
		rows, err = q.ListImageBuilderNodes(ctx, ts(now.Add(-nodeHeartbeatGrace)))
		return err
	}); err != nil {
		return fmt.Errorf("load image build queue: %w", err)
	}
	if len(queued) == 0 {
		return nil
	}
	perTenant := map[string]int{}
	for _, a := range active {
		perTenant[a.TenantID] = int(a.Active)
	}
	nodes := make([]domain.BuilderNode, 0, len(rows))
	for _, r := range rows {
		var capacity resourceJSON
		_ = json.Unmarshal(r.Capacity, &capacity) // 容量未知时按 1 个构建计
		nodes = append(nodes, domain.BuilderNode{
			ID: r.ID, TenantID: r.TenantID, TargetID: r.TargetID, TargetType: r.TargetType, Arch: r.Arch, SandboxRuntimes: r.SandboxRuntimes,
			CPUMillis: capacity.CPUMillis, MemoryBytes: capacity.MemoryBytes, Role: r.Role, BuildEnabled: r.BuildEnabled,
			ActiveBuilds: int(r.ActiveBuilds),
		})
	}
	for _, b := range queued {
		if perTenant[b.TenantID] >= settings.MaxConcurrentPerTenant {
			continue
		}
		req := domain.BuilderRequirements{
			TenantID: b.TenantID, PoolTenantID: ids.PoolTenant, Platform: b.Platform,
			CPUMillis: int64(settings.CPUCores) * 1000, MemoryBytes: int64(settings.MemoryGiB) << 30,
			RequireSandbox: s.cfg.RequireSandbox, AllowTenantBuilders: s.cfg.AllowTenantBuilders,
		}
		var (
			node    domain.BuilderNode
			started bool
		)
		// 指令没有送达的节点（刚断开、心跳尚未过期）在本轮中排除，改选其他构建机。
		candidates := slices.Clone(nodes)
		for range len(nodes) {
			var (
				runtime string
				ok      bool
				err     error
			)
			if node, runtime, ok = domain.SelectBuilder(candidates, req); !ok {
				break
			}
			if started, err = s.start(ctx, b, node, runtime, settings, now); err == nil {
				break
			}
			s.logger.WarnContext(ctx, "dispatch image build", "tenant_id", b.TenantID, "build_id", b.ID, "node_id", node.ID, "error", err)
			candidates = slices.DeleteFunc(candidates, func(n domain.BuilderNode) bool { return n.ID == node.ID })
		}
		if started {
			perTenant[b.TenantID]++
			for i := range nodes {
				if nodes[i].ID == node.ID {
					nodes[i].ActiveBuilds++
				}
			}
		}
	}
	return nil
}

// start 认领排队中的构建并下发 RunImageBuild。指令没有送达时放回队列。返回是否已派发。
func (s *ImageBuildService) start(ctx context.Context, b sqlc.CustomImageBuild, node domain.BuilderNode, runtime string,
	settings domain.ImageBuildSettings, now time.Time,
) (bool, error) {
	var msg *tunnelv1.RunImageBuild
	err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		used, limit, err := buildMinutesUsed(ctx, q, b.TenantID, now)
		if err != nil {
			return err
		}
		if domain.BuildCountsTowardQuota(b.Trigger) && domain.BuildMinutesExceeded(used, limit) {
			_, err := finishImageBuild(ctx, q, s.audit, b, buildResult{
				Status: domain.BuildFailed, Code: domain.BuildErrQuotaExceeded, Message: "the monthly build minutes quota is used up",
			}, now)
			return err
		}
		img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: b.TenantID, ID: b.CustomImageID})
		if err != nil {
			return err
		}
		rev, err := q.GetCustomImageRevision(ctx, sqlc.GetCustomImageRevisionParams{TenantID: b.TenantID, CustomImageID: b.CustomImageID, Revision: b.Revision})
		if err != nil {
			return err
		}
		repo, err := s.registry.Repository(b.TenantID, img.Key)
		if err != nil {
			return err
		}
		claimed, err := q.ClaimImageBuild(ctx, sqlc.ClaimImageBuildParams{
			BuilderTargetID: text(node.TargetID), BuilderNodeID: text(node.ID), Now: ts(now),
			DeadlineAt: ts(settings.BuildDeadline(now)), ImageRepository: repo, TenantID: b.TenantID, ID: b.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // 已被其他副本派发或取消
		}
		if err != nil {
			return err
		}
		ttl := time.Duration(settings.TotalTimeoutMinutes)*time.Minute + imageBuildCancelGrace
		baseToken, err := s.registry.BuildPullToken(b.TenantID, b.BaseImageRef, b.ID, ttl)
		if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(rev.Dockerfile))
		msg = &tunnelv1.RunImageBuild{
			BuildId: claimed.ID, TenantId: claimed.TenantID, Spec: rev.Spec, DockerfileSha256: hex.EncodeToString(sum[:]),
			BaseImage: claimed.BaseImageRef, Platform: claimed.Platform,
			Limits:         &tunnelv1.Resources{CpuMillis: int64(settings.CPUCores) * 1000, MemoryBytes: int64(settings.MemoryGiB) << 30, DiskBytes: int64(settings.DiskGiB) << 30},
			TimeoutSeconds: int32(settings.BuildStepTimeout() / time.Second), //nolint:gosec // 平台设置，分钟数有限
			LogLimitBytes:  settings.LogLimitBytes(), SandboxRuntime: runtime,
			MaxAddedBytes: int64(settings.MaxAddedGiB) << 30,
			Scan:          &tunnelv1.ImageScanConfig{DbRepositories: s.cfg.ScanDBRepositories, JavaDbRepositories: s.cfg.ScanJavaDBRepositories},
		}
		if baseToken != "" {
			msg.BaseAuth = &tunnelv1.RegistryAuth{Server: s.registry.Host(), Token: baseToken}
		}
		if dbToken, err := s.registry.ScanDBPullToken(append(slices.Clone(s.cfg.ScanDBRepositories), s.cfg.ScanJavaDBRepositories...), b.ID, ttl); err != nil {
			return err
		} else if dbToken != "" {
			msg.Scan.DbAuth = &tunnelv1.RegistryAuth{Server: s.registry.Host(), Token: dbToken}
		}
		if claimed.Trigger == domain.BuildTriggerRescan {
			// 重新扫描：只拉取已推送的产物（单仓库拉取令牌），不签发推送令牌。
			tok, err := s.registry.BuildPullToken(b.TenantID, claimed.ImageRef, b.ID, ttl)
			if err != nil {
				return err
			}
			msg.RescanImage, msg.RescanAuth = claimed.ImageRef, &tunnelv1.RegistryAuth{Server: s.registry.Host(), Token: tok}
		} else {
			push, _, err := s.registry.IssuePushToken(b.TenantID, img.Key, b.ID, ttl)
			if err != nil {
				return err
			}
			msg.PushRepository, msg.PushTag, msg.PushToken = repo, domain.StagingTag(claimed.ID), push
			// 镜像存储配额（plan 5.3）：构建机按已存放的层去重，新增部分超过剩余配额时在推送前拒绝。
			if limited, remaining, stored, err := imageStorageHeadroom(ctx, q, b.TenantID); err != nil {
				return err
			} else if limited {
				msg.StorageLimited, msg.StorageRemainingBytes, msg.StoredLayers = true, remaining, stored
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: b.TenantID, ActorType: audit.ActorSystem, ActorID: "image-build", Action: "dispatchCustomImageBuild",
			ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"builder_target_id": node.TargetID, "builder_node_id": node.ID, "sandbox_runtime": runtime},
		})
	})
	if err != nil || msg == nil {
		return false, err
	}
	// 出站规则在租户作用域内单独读取（规则与预设属于出站服务）。
	if s.egress != nil {
		projectID := ""
		if b.ProjectID.Valid {
			projectID = b.ProjectID.String
		}
		if msg.Egress, err = s.egress.BuildEgressRules(ctx, b.TenantID, projectID, now); err != nil {
			s.requeue(ctx, b, node.ID)
			return false, err
		}
	}
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.nodes.Send(sctx, node.ID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: msg}}); err != nil {
		s.requeue(ctx, b, node.ID)
		return false, fmt.Errorf("send build to %s: %w", node.ID, err)
	}
	s.logger.InfoContext(ctx, "image build dispatched", "tenant_id", b.TenantID, "build_id", b.ID, "node_id", node.ID, "sandbox_runtime", runtime)
	return true, nil
}

func (s *ImageBuildService) requeue(ctx context.Context, b sqlc.CustomImageBuild, nodeID string) {
	err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		_, err := q.RequeueImageBuild(ctx, sqlc.RequeueImageBuildParams{TenantID: b.TenantID, ID: b.ID, BuilderNodeID: text(nodeID)})
		return err
	})
	if err != nil {
		s.logger.WarnContext(ctx, "requeue image build", "build_id", b.ID, "error", err)
	}
}

func (s *ImageBuildService) purgeLogs(ctx context.Context, cutoff time.Time) error {
	for range 10 {
		var n int64
		if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			n, err = q.DeleteExpiredImageBuildLogs(ctx, sqlc.DeleteExpiredImageBuildLogsParams{Cutoff: ts(cutoff), MaxRows: imageBuildLogBatch})
			return err
		}); err != nil {
			return fmt.Errorf("delete expired image build logs: %w", err)
		}
		if n < imageBuildLogBatch {
			return nil
		}
	}
	return nil
}

// Cancel 通知构建机取消进行中的构建（CustomImageService.CancelBuild 在请求已记录后调用）。
func (s *ImageBuildService) Cancel(ctx context.Context, nodeID, buildID string) {
	if s != nil {
		s.sendCancel(ctx, nodeID, buildID, "cancelled")
	}
}

// buildMinutesUsed 返回租户本月计入配额的构建秒数与配额（分钟，nil 表示不限）。
func buildMinutesUsed(ctx context.Context, q *sqlc.Queries, tenantID string, now time.Time) (int64, *int64, error) {
	view, err := loadView(ctx, q, tenantID)
	if err != nil {
		return 0, nil, err
	}
	limit := view.Quotas.ImageBuildMinutes
	if limit == nil {
		return 0, nil, nil
	}
	used, err := q.TenantImageBuildSeconds(ctx, sqlc.TenantImageBuildSecondsParams{TenantID: tenantID, Since: ts(domain.QuotaMonthStart(now))})
	return used, limit, err
}

// buildResult 是构建的结束状态。
type buildResult struct {
	Status, Code, Message string
	ImageRef              string
	AddedBytes            int64
	Layers                []byteLayer
}

type byteLayer struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	Base   bool   `json:"base"`
}

// finishImageBuild 结束构建：写入结果与耗时、构建计量事件与审计。构建已经结束时返回 pgx.ErrNoRows。
func finishImageBuild(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, b sqlc.CustomImageBuild, r buildResult, now time.Time) (sqlc.CustomImageBuild, error) {
	layers := r.Layers
	if layers == nil {
		layers = []byteLayer{}
	}
	raw, err := json.Marshal(layers)
	if err != nil {
		return b, err
	}
	out, err := q.FinishImageBuild(ctx, sqlc.FinishImageBuildParams{
		Status: r.Status, ErrorCode: r.Code, Error: r.Message, ImageRef: r.ImageRef, AddedBytes: r.AddedBytes, Layers: raw,
		Now: ts(now), TenantID: b.TenantID, ID: b.ID,
	})
	if err != nil {
		return b, err
	}
	if out.StartedAt.Valid && out.BuildSeconds > 0 {
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return out, err
		}
		project, user, target := "", "", ""
		if out.ProjectID.Valid {
			project = out.ProjectID.String
		}
		if out.CreatedBy.Valid {
			user = out.CreatedBy.String
		}
		if out.BuilderTargetID.Valid {
			target = out.BuilderTargetID.String
		}
		if err := q.InsertImageBuildUsage(ctx, sqlc.InsertImageBuildUsageParams{
			TenantID: out.TenantID, ProjectID: project, UserID: user, BuildID: out.ID, TargetID: target,
			StartedAt: out.StartedAt, CpuMillis: int64(settings.CPUCores) * 1000, MemoryBytes: int64(settings.MemoryGiB) << 30,
			Seconds: float64(out.BuildSeconds),
		}); err != nil {
			return out, err
		}
	}
	params := map[string]any{"status": out.Status, "build_seconds": out.BuildSeconds}
	if r.Code != "" {
		params["error_code"] = r.Code
	}
	if r.ImageRef != "" {
		params["image_ref"] = r.ImageRef
	}
	return out, rec.Record(ctx, q, audit.Entry{
		TenantID: out.TenantID, ActorType: audit.ActorSystem, ActorID: "image-build", Action: "finishCustomImageBuild",
		ResourceType: "custom_image_build", ResourceID: out.ID, Params: params,
	})
}

// ---------- 构建机回报（NodeService 调用，Gateway 与控制面进程中都可能执行） ----------

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// recordImageBuildStatus 处理构建机回报的阶段或结果：只接受派发给该节点的构建，阶段只能前进（domain.NextBuildStatus）。
func recordImageBuildStatus(ctx context.Context, st Store, rec *audit.Recorder, now time.Time, nodeID string, m *tunnelv1.ImageBuildStatus) error {
	if !ids.Valid(ids.Tenant, m.GetTenantId()) || !ids.Valid(ids.CustomImageBuild, m.GetBuildId()) {
		return nil
	}
	return st.WithScope(ctx, store.Scope{TenantID: m.GetTenantId()}, func(q *sqlc.Queries) error {
		b, err := q.GetImageBuildOfNode(ctx, sqlc.GetImageBuildOfNodeParams{TenantID: m.GetTenantId(), ID: m.GetBuildId(), BuilderNodeID: text(nodeID)})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		next, err := domain.NextBuildStatus(b.Status, m.GetPhase())
		if err != nil {
			return nil // 重复或乱序的回报
		}
		if !domain.BuildFinished(next) {
			_, err := q.AdvanceImageBuild(ctx, sqlc.AdvanceImageBuildParams{Status: next, TenantID: b.TenantID, ID: b.ID})
			return err
		}
		r := buildResult{Status: next, Code: truncate(m.GetErrorCode(), 64), Message: truncate(m.GetMessage(), 500)}
		if next == domain.BuildBuilt {
			ref := b.ImageRepository + "@" + m.GetImageDigest()
			switch {
			case !digestPattern.MatchString(m.GetImageDigest()) || b.ImageRepository == "":
				r = buildResult{Status: domain.BuildFailed, Code: domain.BuildErrPublishFailed, Message: "the build machine reported an invalid image digest"}
			case b.Trigger == domain.BuildTriggerRescan && ref != b.ImageRef:
				r = buildResult{Status: domain.BuildFailed, Code: domain.BuildErrPublishFailed, Message: "the build machine scanned a different image"}
			default:
				r.ImageRef, r.AddedBytes = ref, max(m.GetAddedBytes(), 0)
				for i, l := range m.GetLayers() {
					if i >= 512 || !digestPattern.MatchString(l.GetDigest()) {
						break
					}
					r.Layers = append(r.Layers, byteLayer{Digest: l.GetDigest(), Size: max(l.GetSize(), 0), Base: l.GetBase()})
				}
			}
		}
		if next == domain.BuildCancelled && !b.CancelRequestedAt.Valid {
			// 构建机自行取消（例如节点退出）视为失败。
			r = buildResult{Status: domain.BuildFailed, Code: domain.BuildErrBuilderLost, Message: "the build was interrupted on the build machine"}
		}
		out, err := finishImageBuild(ctx, q, rec, b, r, now)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || out.Status != domain.BuildBuilt {
			return err
		}
		// 推送后在同一事务中判定：存储配额确认、扫描策略、在线验证（CI4）。
		return gateBuiltImage(ctx, q, rec, out, scanResultFromProto(m.GetScan()), m.GetStrippedFiles(), now)
	})
}

// appendImageBuildLog 保存构建机上报的日志分块（只追加）：只接受派发给该节点的构建；超过平台日志上限时丢弃并标记截断。
func appendImageBuildLog(ctx context.Context, st Store, nodeID string, m *tunnelv1.ImageBuildLog) error {
	if !ids.Valid(ids.Tenant, m.GetTenantId()) || !ids.Valid(ids.CustomImageBuild, m.GetBuildId()) || m.GetSeq() < 0 ||
		len(m.GetData()) > domain.MaxBuildLogChunk {
		return nil
	}
	return st.WithScope(ctx, store.Scope{TenantID: m.GetTenantId()}, func(q *sqlc.Queries) error {
		b, err := q.GetImageBuildOfNode(ctx, sqlc.GetImageBuildOfNodeParams{TenantID: m.GetTenantId(), ID: m.GetBuildId(), BuilderNodeID: text(nodeID)})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		size := int64(len(m.GetData()))
		if size == 0 || b.LogBytes+size > settings.LogLimitBytes() {
			if m.GetTruncated() || size > 0 {
				return q.RecordImageBuildLogBytes(ctx, sqlc.RecordImageBuildLogBytesParams{Bytes: 0, Truncated: true, TenantID: b.TenantID, ID: b.ID})
			}
			return nil
		}
		n, err := q.InsertImageBuildLog(ctx, sqlc.InsertImageBuildLogParams{TenantID: b.TenantID, BuildID: b.ID, Seq: m.GetSeq(), Chunk: m.GetData()})
		if err != nil || n == 0 {
			return err
		}
		return q.RecordImageBuildLogBytes(ctx, sqlc.RecordImageBuildLogBytesParams{Bytes: size, Truncated: m.GetTruncated(), TenantID: b.TenantID, ID: b.ID})
	})
}

// touchImageBuilds 记录构建机心跳中列出的进行中构建。
func touchImageBuilds(ctx context.Context, st Store, now time.Time, nodeID string, buildIDs []string) error {
	valid := make([]string, 0, len(buildIDs))
	for _, id := range buildIDs {
		if ids.Valid(ids.CustomImageBuild, id) && len(valid) < 256 {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	return st.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.TouchImageBuildsOfNode(ctx, sqlc.TouchImageBuildsOfNodeParams{Now: ts(now), BuilderNodeID: text(nodeID), Ids: valid})
		return err
	})
}

// ---------- 用户接口：取消与日志 ----------

// SetBuilds 注入构建派发服务（取消时通知构建机、新构建立即触发派发）。
func (s *CustomImageService) SetBuilds(b *ImageBuildService, enqueue func(context.Context) error) {
	s.builds, s.enqueueBuild = b, enqueue
}

func (s *CustomImageService) now() time.Time {
	if s.builds != nil {
		return s.builds.clk.Now()
	}
	return clock.Real{}.Now()
}

// loadManagedBuild 读取构建并校验调用者能管理所属镜像（看不到的返回 404）。
func (s *CustomImageService) loadManagedBuild(ctx context.Context, q *sqlc.Queries, a imageAccess, buildID string) (sqlc.CustomImageBuild, error) {
	b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: a.tenantID, ID: buildID})
	if errors.Is(err, pgx.ErrNoRows) {
		return b, errs.NotFound("custom image build")
	}
	if err != nil {
		return b, err
	}
	img, err := s.loadImage(ctx, q, a, b.CustomImageID, false)
	if err != nil {
		if errs.From(err).Code == errs.CodeNotFound {
			return b, errs.NotFound("custom image build")
		}
		return b, err
	}
	return b, a.canManage(img)
}

// CancelBuild 取消构建：排队中的立即结束；进行中的通知构建机，构建机回报或宽限期过后结束。已结束的构建返回 INVALID_STATE。
func (s *CustomImageService) CancelBuild(ctx context.Context, buildID string) (CustomImageBuildView, error) {
	var (
		out    CustomImageBuildView
		notify string
	)
	now := s.now()
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		b, err := s.loadManagedBuild(ctx, q, a, buildID)
		if err != nil {
			return err
		}
		switch {
		case b.Status == domain.BuildQueued:
			b, err = finishImageBuild(ctx, q, s.audit, b, buildResult{Status: domain.BuildCancelled}, now)
		case domain.BuildDispatched(b.Status):
			b, err = q.RequestImageBuildCancel(ctx, sqlc.RequestImageBuildCancelParams{Now: ts(now), TenantID: b.TenantID, ID: b.ID})
			notify = b.BuilderNodeID.String
		default:
			return errs.New(errs.CodeInvalidState, "the build has already finished").WithDetails(map[string]any{"status": b.Status})
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.New(errs.CodeInvalidState, "the build has already finished")
		}
		if err != nil {
			return err
		}
		if out, err = imageBuildView(b); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "cancelCustomImageBuild", ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"custom_image_id": b.CustomImageID, "status": b.Status},
		})
	})
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("cancel build %s: %w", buildID, err)
	}
	if notify != "" {
		s.builds.Cancel(ctx, notify, buildID)
	}
	return out, nil
}

// BuildLogChunk 是一个日志分块。
type BuildLogChunk struct {
	Seq  int32
	Data []byte
}

// BuildLogPage 是一页日志。Complete 表示构建已结束且之后没有更多分块。
type BuildLogPage struct {
	Items     []BuildLogChunk
	NextSeq   int32
	Complete  bool
	Truncated bool
	Status    string
}

// BuildLogReader 读取一个已授权构建的日志（跟随时反复调用 Read）。
type BuildLogReader struct {
	store             Store
	tenantID, buildID string
}

// OpenBuildLogs 校验调用者能管理该构建所属的镜像并写审计，返回日志读取器。
func (s *CustomImageService) OpenBuildLogs(ctx context.Context, buildID string, follow bool) (*BuildLogReader, error) {
	var r *BuildLogReader
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		b, err := s.loadManagedBuild(ctx, q, a, buildID)
		if err != nil {
			return err
		}
		r = &BuildLogReader{store: s.store, tenantID: a.tenantID, buildID: b.ID}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "getCustomImageBuildLogs", ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"custom_image_id": b.CustomImageID, "follow": follow},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("open logs of %s: %w", buildID, err)
	}
	return r, nil
}

// Read 返回 afterSeq 之后的至多 limit 个分块。
func (r *BuildLogReader) Read(ctx context.Context, afterSeq int32, limit int) (BuildLogPage, error) {
	if limit <= 0 || limit > maxBuildLogPage {
		limit = maxBuildLogPage
	}
	page := BuildLogPage{Items: []BuildLogChunk{}, NextSeq: afterSeq}
	err := r.store.WithScope(ctx, store.Scope{TenantID: r.tenantID}, func(q *sqlc.Queries) error {
		// 先读状态再读日志：状态已结束时，之前写入的日志都能在随后的读取中看到。
		b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: r.tenantID, ID: r.buildID})
		if err != nil {
			return err
		}
		rows, err := q.ListImageBuildLogs(ctx, sqlc.ListImageBuildLogsParams{TenantID: r.tenantID, BuildID: r.buildID, AfterSeq: afterSeq, MaxRows: int32(limit)}) //nolint:gosec // limit <= 64
		if err != nil {
			return err
		}
		for _, row := range rows {
			page.Items = append(page.Items, BuildLogChunk{Seq: row.Seq, Data: row.Chunk})
			page.NextSeq = row.Seq
		}
		page.Status, page.Truncated = b.Status, b.LogTruncated
		page.Complete = !domain.BuildInProgress(b.Status) && len(rows) < limit
		return nil
	})
	if err != nil {
		return page, fmt.Errorf("read logs of build %s: %w", r.buildID, err)
	}
	return page, nil
}
