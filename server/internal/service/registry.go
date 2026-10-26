package service

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// RegistryConfig 是平台仓库在控制面的参数（config.Registry 的子集）。
type RegistryConfig struct {
	Enabled           bool
	Host              string
	Namespace         string
	PullTokenTTL      time.Duration
	RobotTokenTTL     time.Duration
	RobotTTL          time.Duration
	RobotRotateBefore time.Duration
}

// ImageGCRetention 是构建产物不再被保留规则引用后到回收的时间（plan 5.3）。
const ImageGCRetention = 7 * 24 * time.Hour

// imageGCBatch 是一次回收任务处理的构建数上限。
const imageGCBatch = 100

// RegistryService 是平台镜像仓库的控制面侧（自定义镜像 CI2，plan-custom-images.md 第五节）：
//   - token 接口（Docker Registry v2 token 协议）：机器人凭据换取本租户仓库与平台仓库的 pull 令牌，从不授予 push；
//   - 实例拉取凭据：Docker / SSH 节点每次 Ensure 一个单仓库短期令牌，K8s（与之后的沙箱平台）用按"目标 × 租户"
//     签发、Secret Box 加密保存的机器人凭据；
//   - 构建推送令牌（只供 CI3 / CI4 的 publish 步骤，单个仓库）、镜像存储配额与产物回收。
type RegistryService struct {
	store  Store
	box    *secret.Box
	audit  *audit.Recorder
	clk    clock.Clock
	cfg    RegistryConfig
	signer *registry.Signer
	client *registry.Client
	logger *slog.Logger
	// templates 删除已回收构建在沙箱目标上留下的模板（M7-8，TargetService.SweepSandboxTemplates）；为空时不清理。
	templates func(ctx context.Context, now time.Time) error
}

// SetSandboxTemplateCleaner 设置回收后清理沙箱目标上模板的函数（应用组装时注入）。
func (s *RegistryService) SetSandboxTemplateCleaner(fn func(ctx context.Context, now time.Time) error) {
	s.templates = fn
}

// NewRegistryService 创建 RegistryService。cfg.Enabled 为 false 时 signer 可以为 nil（token 接口返回 503，实例不带
// 仓库凭据）；client 为 nil 时回收只标记、不删除仓库中的 manifest。
func NewRegistryService(s Store, box *secret.Box, rec *audit.Recorder, clk clock.Clock, cfg RegistryConfig,
	signer *registry.Signer, client *registry.Client, logger *slog.Logger,
) *RegistryService {
	if clk == nil {
		clk = clock.Real{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	if signer == nil {
		cfg.Enabled = false
	}
	return &RegistryService{store: s, box: box, audit: rec, clk: clk, cfg: cfg, signer: signer, client: client, logger: logger}
}

// Enabled 报告平台仓库是否启用。
func (s *RegistryService) Enabled() bool { return s != nil && s.cfg.Enabled }

// RegistryTokenRequest 是 token 接口的请求：Authorization 头（Basic）、service 与 scope 参数。
type RegistryTokenRequest struct {
	Authorization string
	Service       string
	Scopes        []string
}

// RegistryToken 是签发的令牌。
type RegistryToken struct {
	Token     string
	ExpiresIn int
	IssuedAt  time.Time
	Access    []domain.RegistryAccess
}

// errRegistryAuth 是机器人认证失败时的统一错误（不区分用户名不存在、密码错误、已吊销或过期）。
var errRegistryAuth = errs.New(errs.CodeUnauthenticated, "invalid registry credentials")

// IssueToken 实现 token 接口：校验机器人凭据，返回只含授予部分的令牌（请求了其他租户的仓库或 push 时，这些项被
// 省略，仓库随后返回 denied）。
func (s *RegistryService) IssueToken(ctx context.Context, in RegistryTokenRequest) (*RegistryToken, error) {
	if !s.Enabled() {
		return nil, errs.New(errs.CodeUnavailable, "the platform registry is not enabled")
	}
	if in.Service != "" && in.Service != s.signer.Service() {
		return nil, errs.New(errs.CodeInvalidArgument, "unknown registry service").WithDetails(map[string]any{"field": "service"})
	}
	requested, err := domain.ParseRegistryScopes(in.Scopes)
	if err != nil {
		return nil, errs.New(errs.CodeInvalidArgument, err.Error()).WithDetails(map[string]any{"field": "scope"})
	}
	user, pass, ok := parseBasic(in.Authorization)
	if !ok {
		return nil, errs.New(errs.CodeUnauthenticated, "registry credentials required")
	}
	tenantID, robotID, ok := strings.Cut(user, ".")
	if !ok || !ids.Valid(ids.Tenant, tenantID) || !ids.Valid(ids.RegistryRobotCredential, robotID) {
		return nil, errRegistryAuth
	}
	now := s.clk.Now()
	var (
		auditIssue bool
		targetID   string
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		robot, err := q.GetRegistryRobot(ctx, sqlc.GetRegistryRobotParams{TenantID: tenantID, ID: robotID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errRegistryAuth
		}
		if err != nil {
			return err
		}
		if robot.Username != user || robot.RevokedAt.Valid || !robot.ExpiresAt.Time.After(now) ||
			subtle.ConstantTimeCompare([]byte(robot.SecretHash), []byte(auth.HashToken(pass))) != 1 {
			return errRegistryAuth
		}
		t, err := q.GetTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		if t.Status != domain.TenantActive {
			// 租户停用后机器人凭据不再能换取令牌（凭据随租户删除级联删除）。
			return errRegistryAuth
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		auditIssue = settings.AuditRegistryTokens
		targetID = robot.TargetID
		return nil
	})
	if err != nil {
		return nil, err
	}
	granted := domain.GrantRegistryPull(s.cfg.Namespace, tenantID, requested)
	tok, exp, err := s.signer.Issue(user, granted, s.cfg.RobotTokenTTL)
	if err != nil {
		return nil, err
	}
	if auditIssue {
		// 平台设置要求逐次审计令牌签发（第 57 项，默认关闭：kubelet 每次拉取都会签发）。审计写不进去时不返回令牌。
		if err := s.auditTokenIssue(ctx, tenantID, robotID, targetID, granted); err != nil {
			return nil, err
		}
	}
	s.logger.DebugContext(ctx, "registry token issued", "tenant_id", tenantID, "robot_id", robotID,
		"requested", len(requested), "granted", len(granted))
	ttl := s.cfg.RobotTokenTTL
	return &RegistryToken{Token: tok, ExpiresIn: int(ttl.Seconds()), IssuedAt: exp.Add(-ttl), Access: granted}, nil
}

// auditTokenIssue 写一条令牌签发审计（issueRegistryToken）：主体是机器人凭据，参数只有授予的仓库与动作，不含令牌。
func (s *RegistryService) auditTokenIssue(ctx context.Context, tenantID, robotID, targetID string, granted []domain.RegistryAccess) error {
	access := make([]string, 0, len(granted))
	for _, g := range granted {
		access = append(access, g.Type+":"+g.Name+":"+strings.Join(g.Actions, ","))
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "registry-robot:" + robotID, Action: "issueRegistryToken",
			ResourceType: "registry_robot_credential", ResourceID: robotID,
			Params: map[string]any{"target_id": targetID, "access": access, "ttl_seconds": int(s.cfg.RobotTokenTTL.Seconds())},
		})
	})
}

func parseBasic(h string) (user, pass string, ok bool) {
	scheme, rest, found := strings.Cut(strings.TrimSpace(h), " ")
	if !found || !strings.EqualFold(scheme, "basic") {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	if err != nil {
		return "", "", false
	}
	user, pass, ok = strings.Cut(string(raw), ":")
	return user, pass, ok && user != "" && pass != ""
}

// PullAuthForInstance 返回实例镜像的拉取凭据（生命周期控制器每次下发 Ensure 前调用）：镜像不在平台仓库时返回 nil；
// 镜像在其他租户的仓库时返回错误。凭据形式按目标类型：Docker / SSH 为单仓库短期令牌，K8s 与沙箱平台为机器人凭据（沙箱
// 平台的用法见各驱动：Vercel 只在控制面使用，Daytona 登记为组织的镜像仓库，E2B / CubeSandbox 随模板构建请求，OpenSandbox
// 随创建请求的 image.auth；M7-8）。
func (s *RegistryService) PullAuthForInstance(ctx context.Context, inst sqlc.AgentInstance) (*provider.RegistryAuth, error) {
	if !s.Enabled() {
		return nil, nil
	}
	img, err := domain.ParsePlatformRegistryImage(inst.Image, s.cfg.Host, s.cfg.Namespace)
	if errors.Is(err, domain.ErrNotPlatformRegistryImage) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	access, err := domain.RegistryPullAccessFor(s.cfg.Namespace, inst.TenantID, img)
	if err != nil {
		return nil, err
	}
	if !inst.TargetID.Valid {
		return nil, fmt.Errorf("instance %s has no target", inst.ID)
	}
	var targetType string
	if err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		targetType, err = q.GetRegistryTargetType(ctx, sqlc.GetRegistryTargetTypeParams{
			ID: inst.TargetID.String, TenantID: inst.TenantID, PoolTenantID: ids.PoolTenant,
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("load target of %s: %w", inst.ID, err)
	}
	switch targetType {
	case "docker", "ssh":
		tok, _, err := s.signer.Issue("instance:"+inst.ID, []domain.RegistryAccess{access}, s.cfg.PullTokenTTL)
		if err != nil {
			return nil, err
		}
		return &provider.RegistryAuth{Server: s.cfg.Host, Token: tok}, nil
	default:
		user, pass, err := s.RobotCredential(ctx, inst.TenantID, inst.TargetID.String)
		if err != nil {
			return nil, err
		}
		prefix, err := domain.RegistryTenantPrefix(s.cfg.Namespace, inst.TenantID)
		if err != nil {
			return nil, err
		}
		// Scope：沙箱平台按前缀把凭据关联到该租户的镜像（Daytona 的组织镜像仓库条目，M7-8）。
		return &provider.RegistryAuth{
			Server: s.cfg.Host, Username: user, Password: pass, Scope: s.cfg.Host + "/" + strings.TrimSuffix(prefix, "/"),
		}, nil
	}
}

// registryRobotPurpose 是机器人凭据在 Secret Box 中的用途：绑定租户、目标与凭据 ID，密文不能挪用到其他记录。
func registryRobotPurpose(tenantID, targetID, robotID string) string {
	return "registry_robot:" + tenantID + ":" + targetID + ":" + robotID
}

// RobotCredential 返回（租户、目标）当前的机器人凭据，没有或即将过期（剩余不足 RobotRotateBefore）时签发新的。轮换
// 不吊销旧凭据：同一租户在该目标上的其他命名空间仍持有它，直到下一次 Ensure 更新，旧凭据在自身过期前继续有效。明文
// 只在内存中返回给下发路径（K8s 拉取 Secret、沙箱平台请求），数据库中只有哈希与 Secret Box 密文。
func (s *RegistryService) RobotCredential(ctx context.Context, tenantID, targetID string) (username, password string, err error) {
	if !s.Enabled() {
		return "", "", errs.New(errs.CodeUnavailable, "the platform registry is not enabled")
	}
	if s.box == nil || !s.box.Configured() {
		return "", "", errors.New("registry robot credentials require secrets.master_key")
	}
	now := s.clk.Now()
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if err := q.LockRegistryRobots(ctx, sqlc.LockRegistryRobotsParams{TenantID: tenantID, TargetID: targetID}); err != nil {
			return err
		}
		cur, err := q.GetActiveRegistryRobot(ctx, sqlc.GetActiveRegistryRobotParams{TenantID: tenantID, TargetID: targetID})
		switch {
		case err == nil && cur.ExpiresAt.Time.Sub(now) > s.cfg.RobotRotateBefore:
			plain, err := s.box.Open(cur.SecretEnc, registryRobotPurpose(tenantID, targetID, cur.ID))
			if err != nil {
				return fmt.Errorf("decrypt registry robot %s: %w", cur.ID, err)
			}
			username, password = cur.Username, string(plain)
			return nil
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		id := ids.New(ids.RegistryRobotCredential)
		token, hash, err := auth.NewOpaqueToken("ogr_")
		if err != nil {
			return err
		}
		enc, err := s.box.Seal([]byte(token), registryRobotPurpose(tenantID, targetID, id))
		if err != nil {
			return err
		}
		robot, err := q.CreateRegistryRobot(ctx, sqlc.CreateRegistryRobotParams{
			ID: id, TenantID: tenantID, TargetID: targetID, Username: tenantID + "." + id, SecretHash: hash, SecretEnc: enc,
			ExpiresAt: pgtype.Timestamptz{Time: now.Add(s.cfg.RobotTTL), Valid: true},
		})
		if err != nil {
			return err
		}
		params := map[string]any{"target_id": targetID, "expires_at": robot.ExpiresAt.Time}
		if cur.ID != "" {
			params["rotated"] = cur.ID
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, Action: "issueRegistryRobotCredential", ResourceType: "registry_robot_credential", ResourceID: id, Params: params,
		}); err != nil {
			return err
		}
		username, password = robot.Username, token
		return nil
	})
	return username, password, err
}

// IssuePushToken 为一次构建的 publish 步骤签发推送令牌：只对该租户该镜像的单个仓库 push + pull，有效期 ttl（= 构建
// 超时）。只由构建编排调用（CI3 / CI4），token 接口从不授予 push。
func (s *RegistryService) IssuePushToken(tenantID, imageKey, buildID string, ttl time.Duration) (string, time.Time, error) {
	if !s.Enabled() {
		return "", time.Time{}, errs.New(errs.CodeUnavailable, "the platform registry is not enabled")
	}
	access, err := domain.RegistryPushAccess(s.cfg.Namespace, tenantID, imageKey)
	if err != nil {
		return "", time.Time{}, err
	}
	return s.signer.Issue("build:"+buildID, []domain.RegistryAccess{access}, ttl)
}

// Repository 返回租户镜像的仓库引用前缀 <host>/<repo>（构建推送目标，镜像以 digest 引用）。
func (s *RegistryService) Repository(tenantID, imageKey string) (string, error) {
	repo, err := domain.RegistryTenantRepository(s.cfg.Namespace, tenantID, imageKey)
	if err != nil {
		return "", err
	}
	return s.cfg.Host + "/" + repo, nil
}

// CheckImageStorageQuota 检查租户镜像存储配额（image_storage_gib，只计新增层，按层 digest 去重）：追加 addBytes 后超出时
// 返回 QUOTA_EXCEEDED。构建机在推送前按 imageStorageHeadroom 预估，推送后控制面再以它确认（plan 5.3）。
func CheckImageStorageQuota(ctx context.Context, q *sqlc.Queries, tenantID string, addBytes int64) error {
	view, err := loadView(ctx, q, tenantID)
	if err != nil {
		return err
	}
	limit := view.Quotas.ImageStorageGiB
	if limit == nil {
		return nil
	}
	used, err := q.TenantImageStorageBytes(ctx, tenantID)
	if err != nil {
		return err
	}
	if domain.ImageStorageExceeded(used, addBytes, limit) {
		return errs.New(errs.CodeQuotaExceeded, "custom image storage limit reached").WithDetails(map[string]any{
			"scope": "tenant", "quota": "image_storage_gib", "limit": *limit, "used_bytes": used, "add_bytes": addBytes,
		})
	}
	return nil
}

// imageStorageHeadroom 返回派发构建时下发给构建机的存储配额：是否有限额、剩余字节数与租户已存放的新增层 digest。
func imageStorageHeadroom(ctx context.Context, q *sqlc.Queries, tenantID string) (bool, int64, []string, error) {
	view, err := loadView(ctx, q, tenantID)
	if err != nil {
		return false, 0, nil, err
	}
	limit := view.Quotas.ImageStorageGiB
	if limit == nil {
		return false, 0, nil, nil
	}
	used, err := q.TenantImageStorageBytes(ctx, tenantID)
	if err != nil {
		return false, 0, nil, err
	}
	stored, err := q.TenantImageStoredLayers(ctx, tenantID)
	if err != nil {
		return false, 0, nil, err
	}
	return true, domain.ImageStorageHeadroom(used, *limit), stored, nil
}

// CanTag 报告能否给构建打排查标签（需要仓库的内部地址）。
func (s *RegistryService) CanTag() bool { return s.Enabled() && s.client != nil }

// TagImage 给租户仓库中按 digest 引用的产物再打一个标签（排查用）。
func (s *RegistryService) TagImage(ctx context.Context, tenantID, imageRef, tag string) error {
	img, err := domain.ParsePlatformRegistryImage(imageRef, s.cfg.Host, s.cfg.Namespace)
	if err != nil {
		return err
	}
	prefix, err := domain.RegistryTenantPrefix(s.cfg.Namespace, tenantID)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(img.Repository, prefix) {
		return fmt.Errorf("repository %q is not in tenant %s", img.Repository, tenantID)
	}
	access := domain.RegistryAccess{Type: domain.RegistryResourceRepository, Name: img.Repository, Actions: []string{domain.RegistryActionPull, domain.RegistryActionPush}}
	tok, _, err := s.signer.Issue("tag", []domain.RegistryAccess{access}, time.Minute)
	if err != nil {
		return err
	}
	return s.client.TagManifest(ctx, img.Repository, img.Digest, tag, tok)
}

// ScanDBPullToken 为构建机下载漏洞库签发拉取令牌：只对位于平台仓库 <namespace>/platform/ 下的漏洞库仓库（离线部署的同步
// 副本）授予 pull；都不在平台仓库时返回空串（匿名下载）。
func (s *RegistryService) ScanDBPullToken(repos []string, buildID string, ttl time.Duration) (string, error) {
	if !s.Enabled() {
		return "", nil
	}
	var access []domain.RegistryAccess
	for _, r := range repos {
		h, rest, ok := strings.Cut(r, "/")
		if !ok || !strings.EqualFold(h, s.cfg.Host) {
			continue
		}
		repo := rest
		if i := strings.IndexAny(repo, ":@"); i >= 0 {
			repo = repo[:i]
		}
		if !strings.HasPrefix(repo, s.cfg.Namespace+"/"+domain.RegistryPlatformDir+"/") {
			continue
		}
		access = append(access, domain.RegistryAccess{Type: domain.RegistryResourceRepository, Name: repo, Actions: []string{domain.RegistryActionPull}})
	}
	if len(access) == 0 {
		return "", nil
	}
	tok, _, err := s.signer.Issue("build:"+buildID, access, ttl)
	return tok, err
}

// SweepImageGC 是构建产物回收任务（plan 5.3；River 周期任务，只在 image_build.enabled 且仓库启用时注册）：维护
// 未被保留规则引用的起始时间，超过 7 天的构建先标记 pruned（之后不会再被实例选中），再经仓库 API 删除 manifest；
// blob 由仓库的 garbage-collect 回收（运维说明见 ops-deploy-*）。
func (s *RegistryService) SweepImageGC(ctx context.Context, now time.Time) error {
	if !s.Enabled() {
		return nil
	}
	cutoff := pgtype.Timestamptz{Time: now.Add(-ImageGCRetention), Valid: true}
	var due []sqlc.ListPrunableImageBuildsRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		if _, err := q.SweepImageBuildReferences(ctx, pgtype.Timestamptz{Time: now, Valid: true}); err != nil {
			return err
		}
		var err error
		due, err = q.ListPrunableImageBuilds(ctx, sqlc.ListPrunableImageBuildsParams{Cutoff: cutoff, MaxRows: imageGCBatch})
		return err
	}); err != nil {
		return fmt.Errorf("sweep image build references: %w", err)
	}
	for _, b := range due {
		if err := s.pruneBuild(ctx, b, cutoff); err != nil {
			s.logger.WarnContext(ctx, "prune custom image build", "tenant_id", b.TenantID, "build_id", b.ID, "error", err)
		}
	}
	if s.templates != nil {
		// 已回收构建在沙箱目标上的模板 / snapshot / 镜像副本（M7-8）：失败只记录，下一次回收任务重试。
		if err := s.templates(ctx, now); err != nil {
			s.logger.WarnContext(ctx, "clean up sandbox templates of pruned builds", "error", err)
		}
	}
	return nil
}

func (s *RegistryService) pruneBuild(ctx context.Context, b sqlc.ListPrunableImageBuildsRow, cutoff pgtype.Timestamptz) error {
	var marked int64
	if err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		var err error
		if marked, err = q.MarkImageBuildPruned(ctx, sqlc.MarkImageBuildPrunedParams{TenantID: b.TenantID, ID: b.ID, Cutoff: cutoff}); err != nil || marked == 0 {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: b.TenantID, Action: "pruneCustomImageBuild", ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"custom_image_id": b.CustomImageID},
		})
	}); err != nil || marked == 0 {
		return err
	}
	if s.client == nil {
		return nil
	}
	// 重新扫描的构建与源构建共用产物：仍有未回收的构建引用同一 manifest 时只标记，不删除。
	var live int64
	if err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		var err error
		live, err = q.CountLiveBuildsWithImageRef(ctx, sqlc.CountLiveBuildsWithImageRefParams{TenantID: b.TenantID, ImageRef: b.ImageRef, ID: b.ID})
		return err
	}); err != nil || live > 0 {
		return err
	}
	img, err := domain.ParsePlatformRegistryImage(b.ImageRef, s.cfg.Host, s.cfg.Namespace)
	if err != nil {
		return fmt.Errorf("parse image ref of %s: %w", b.ID, err)
	}
	access, err := domain.RegistryDeleteAccess(s.cfg.Namespace, b.TenantID, img.Repository)
	if err != nil {
		return err
	}
	tok, _, err := s.signer.Issue("gc", []domain.RegistryAccess{access}, time.Minute)
	if err != nil {
		return err
	}
	// 删除失败时构建已是 pruned，manifest 留在仓库中，需要运维按日志手动删除。
	return s.client.DeleteManifest(ctx, img.Repository, img.Digest, tok)
}

// BuildPullToken 为构建的 prepare 步骤签发基础镜像的拉取令牌（单仓库 pull，有效期 ttl）：基础镜像不在平台仓库时返回
// 空串（匿名拉取，例如公开的 Runtime 镜像仓库）。
func (s *RegistryService) BuildPullToken(tenantID, imageRef, buildID string, ttl time.Duration) (string, error) {
	if !s.Enabled() {
		return "", nil
	}
	img, err := domain.ParsePlatformRegistryImage(imageRef, s.cfg.Host, s.cfg.Namespace)
	if errors.Is(err, domain.ErrNotPlatformRegistryImage) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	access, err := domain.RegistryPullAccessFor(s.cfg.Namespace, tenantID, img)
	if err != nil {
		return "", err
	}
	tok, _, err := s.signer.Issue("build:"+buildID, []domain.RegistryAccess{access}, ttl)
	return tok, err
}

// Host 返回平台仓库地址（host[:port]）。
func (s *RegistryService) Host() string { return s.cfg.Host }
