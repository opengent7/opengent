package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// Agent 制品（Agent Package，PRD §9.3，plan-execution-runtime.md 6.1）：超级管理员"拉取制品"或手动上传，制品按 SHA-256
// 内容寻址存放在对象存储的平台作用域。拉取由 River 周期任务 agent_artifact_sweep 在控制面进程内执行（AgentArtifactFetcher）。

// ArtifactObjects 是制品使用的对象存储操作（*objectstore.Store 满足）。
type ArtifactObjects interface {
	// Put 在指定作用域保存制品内容及其大小。
	Put(ctx context.Context, scope objectstore.Scope, key string, r io.Reader, size int64, contentType string) (objectstore.ObjectInfo, error)
	// Stat 读取制品元数据，用于避免重复上传。
	Stat(ctx context.Context, scope objectstore.Scope, key string) (objectstore.ObjectInfo, error)
	// PresignGet 为节点下载制品签发临时地址。
	PresignGet(ctx context.Context, scope objectstore.Scope, key string) (*url.URL, error)
	PresignGetFor(ctx context.Context, scope objectstore.Scope, key string, ttl time.Duration) (*url.URL, error)
}

// ArtifactBuilder 从 npm 源组装制品（*agentartifact.NPMBuilder 满足）。
type ArtifactBuilder interface {
	// Build 将完整制品写入 out，并返回清单与内容摘要。
	Build(ctx context.Context, req agentartifact.BuildRequest, out io.Writer) (agentartifact.BuildResult, error)
}

// errObjectStoreRequired 是未配置对象存储时拉取或上传制品的错误。
func errObjectStoreRequired() error {
	return errs.New(errs.CodeUnavailable, "object storage is not configured; agent artifacts need it").
		WithDetails(map[string]any{"reason": "object_storage_disabled"})
}

// SetArtifactStorage 设置制品的对象存储与"立即拉取"的回调（对象存储未配置时不调用，拉取与上传返回 UNAVAILABLE）。
func (s *CatalogService) SetArtifactStorage(objects ArtifactObjects, enqueue func(context.Context) error) {
	s.artifactObjects, s.enqueueArtifacts = objects, enqueue
}

// requireCatalogAdmin 校验调用者是超级管理员（在读取请求体之前调用）。
func requireCatalogAdmin(ctx context.Context) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, authz.PlatformManageCatalog)
}

func artifactRuleError(err error) error {
	switch {
	case errors.Is(err, domain.ErrInvalidArtifactPlatform):
		return invalidArgument("platform", err)
	case errors.Is(err, domain.ErrArtifactsBuiltinOnly), errors.Is(err, domain.ErrArtifactNoNPMSource), errors.Is(err, domain.ErrArtifactVersionBlocked):
		return errs.Wrap(errs.CodeInvalidState, err.Error(), err)
	}
	return err
}

// FetchAgentArtifacts 让指定平台等待拉取（超级管理员），返回版本与其制品。已就绪或正在拉取的平台只有 force 时重新拉取。
func (s *CatalogService) FetchAgentArtifacts(ctx context.Context, ref, version string, platforms []string, force bool) (*AgentVersionView, error) {
	platforms, err := domain.NormalizeArtifactPlatforms(platforms)
	if err != nil {
		return nil, artifactRuleError(err)
	}
	if err := requireCatalogAdmin(ctx); err != nil {
		return nil, err
	}
	if s.artifactObjects == nil {
		return nil, errObjectStoreRequired()
	}
	var (
		row       sqlc.AgentVersion
		agentKey  string
		artifacts []sqlc.AgentArtifact
	)
	err = s.manage(ctx, func(q *sqlc.Queries) error {
		a, err := agentByRef(ctx, q, ref)
		if err != nil {
			return err
		}
		v, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: a.ID, Version: version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("agent version")
		}
		if err != nil {
			return err
		}
		src, err := domain.ParseAgentSource(a.Source)
		if err != nil {
			return err
		}
		if err := domain.CheckArtifactTarget(a.Kind, v.Status, src, true); err != nil {
			return artifactRuleError(err)
		}
		if err := checkArtifactVerified(ctx, q, v.Status); err != nil {
			return err
		}
		requestedBy := pgText(actorUserID(ctx))
		for _, p := range platforms {
			_, err := q.RequestAgentArtifactFetch(ctx, sqlc.RequestAgentArtifactFetchParams{
				ID: ids.New(ids.AgentArtifact), AgentVersionID: v.ID, Platform: p, RequestedBy: requestedBy, Force: force,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) { // 无变化（已就绪或正在拉取）
				return err
			}
		}
		if artifacts, err = q.ListAgentArtifacts(ctx, v.ID); err != nil {
			return err
		}
		row, agentKey = v, a.Key
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "fetchAgentArtifacts", ResourceType: "agent_version", ResourceID: v.ID,
			Params: map[string]any{"agent": a.Key, "version": version, "platforms": platforms, "force": force},
		})
	})
	if err != nil {
		return nil, err
	}
	if s.enqueueArtifacts != nil {
		if err := s.enqueueArtifacts(ctx); err != nil {
			// 周期任务每分钟兜底，入队失败只延后开始时间。
			slog.WarnContext(ctx, "enqueue agent artifact fetch", "error", err)
		}
	}
	return newAgentVersionView(row, agentKey, artifacts)
}

// actorUserID 返回调用者的用户 ID（服务账号返回空）。
func actorUserID(ctx context.Context) string {
	if id, ok := auth.FromContext(ctx); ok && !id.IsServiceAccount() {
		return id.UserID
	}
	return ""
}

// UploadAgentArtifact 保存手动上传的制品（超级管理员，application/gzip，上限 agentartifact.MaxArchiveBytes）：先校验格式、
// 清单与路径一致，再写入对象存储并登记为就绪。
func (s *CatalogService) UploadAgentArtifact(ctx context.Context, ref, version, platform string, body io.Reader) (*AgentArtifactView, error) {
	if !agentartifact.ValidPlatform(platform) {
		return nil, invalidArgument("platform", domain.ErrInvalidArtifactPlatform)
	}
	if err := requireCatalogAdmin(ctx); err != nil {
		return nil, err
	}
	if s.artifactObjects == nil {
		return nil, errObjectStoreRequired()
	}
	a, err := agentByRef(ctx, s.store.Queries(), ref)
	if err != nil {
		return nil, err
	}
	if err := s.checkUploadTarget(ctx, a, version); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp("", "agent-artifact-*.tar.gz")
	if err != nil {
		return nil, fmt.Errorf("create temp file: %w", err)
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(body, agentartifact.MaxArchiveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read upload: %w", err)
	}
	if n > agentartifact.MaxArchiveBytes {
		return nil, errs.New(errs.CodePayloadTooLarge, "the package is larger than 1 GiB").WithDetails(map[string]any{"limit": agentartifact.MaxArchiveBytes})
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	m, err := agentartifact.Inspect(f)
	if err == nil {
		err = m.Expect(a.Key, version, platform)
	}
	if err != nil {
		return nil, invalidArgument("package", err)
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	if err := s.storeArtifactObject(ctx, f, digest, n); err != nil {
		return nil, err
	}
	var out sqlc.AgentArtifact
	err = s.manage(ctx, func(q *sqlc.Queries) error {
		v, err := s.lockArtifactVersion(ctx, q, a, version, false)
		if err != nil {
			return err
		}
		out, err = q.UpsertUploadedAgentArtifact(ctx, sqlc.UpsertUploadedAgentArtifactParams{
			ID: ids.New(ids.AgentArtifact), AgentVersionID: v.ID, Platform: platform, Sha256: digest, SizeBytes: n,
			Entry: m.Entry, RequestedBy: pgText(actorUserID(ctx)),
		})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "uploadAgentArtifact", ResourceType: "agent_version", ResourceID: v.ID,
			Params: map[string]any{"agent": a.Key, "version": version, "platform": platform, "sha256": digest, "size_bytes": n},
		})
	})
	if err != nil {
		return nil, err
	}
	view := newAgentArtifactView(out)
	return &view, nil
}

// checkUploadTarget 在读取请求体之前校验版本存在且可以有制品（短事务内加锁；写入前在事务中再次校验）。
func (s *CatalogService) checkUploadTarget(ctx context.Context, a sqlc.AgentDefinition, version string) error {
	return s.store.WithTx(ctx, func(q *sqlc.Queries) error {
		_, err := s.lockArtifactVersion(ctx, q, a, version, false)
		return err
	})
}

func (s *CatalogService) lockArtifactVersion(ctx context.Context, q *sqlc.Queries, a sqlc.AgentDefinition, version string, fetch bool) (sqlc.AgentVersion, error) {
	v, err := q.GetAgentVersion(ctx, sqlc.GetAgentVersionParams{AgentID: a.ID, Version: version})
	if errors.Is(err, pgx.ErrNoRows) {
		return v, errs.NotFound("agent version")
	}
	if err != nil {
		return v, err
	}
	src, err := domain.ParseAgentSource(a.Source)
	if err != nil {
		return v, err
	}
	if err := domain.CheckArtifactTarget(a.Kind, v.Status, src, fetch); err != nil {
		return v, artifactRuleError(err)
	}
	return v, checkArtifactVerified(ctx, q, v.Status)
}

// checkArtifactVerified 按平台开关 fetch_verified_only 校验版本已通过验证（待确认第 252 项，默认关）。
func checkArtifactVerified(ctx context.Context, q *sqlc.Queries, status string) error {
	raw, err := q.GetAgentPackageSettings(ctx)
	if err != nil {
		return err
	}
	settings, err := domain.ParseAgentPackageSettings(raw)
	if err != nil {
		return err
	}
	if err := domain.CheckArtifactVerified(status, settings.FetchVerifiedOnly); err != nil {
		return errs.Wrap(errs.CodeInvalidState, err.Error(), err).
			WithDetails(map[string]any{"reason": "version_not_verified", "status": status})
	}
	return nil
}

// storeArtifactObject 把制品写入对象存储（同一摘要已存在时跳过）。
func (s *CatalogService) storeArtifactObject(ctx context.Context, f *os.File, digest string, size int64) error {
	return putArtifactObject(ctx, s.store, s.clock.Now(), s.artifactObjects, f, digest, size)
}

// artifactHoldTTL 是写入对象存储前登记摘要的保留期（第 251 项）：覆盖一次上传或拉取（单个制品至多 25 分钟、租约 30 分钟）
// 到登记制品记录之间的时间，回收任务不删除保留期内的摘要。
const artifactHoldTTL = 2 * time.Hour

// holdArtifactObject 在写入对象存储之前登记摘要（与回收任务删除同一摘要互斥）：登记提交后，回收要么已经删除了旧对象（随后
// Stat 发现不存在而重新写入），要么看到登记而跳过。
func holdArtifactObject(ctx context.Context, st Store, now time.Time, digest string) error {
	err := st.WithTx(ctx, func(q *sqlc.Queries) error {
		if err := q.LockAgentArtifactObject(ctx, digest); err != nil {
			return err
		}
		return q.HoldAgentArtifactObject(ctx, sqlc.HoldAgentArtifactObjectParams{Sha256: digest, HeldUntil: ts(now.Add(artifactHoldTTL))})
	})
	if err != nil {
		return fmt.Errorf("hold artifact object: %w", err)
	}
	return nil
}

func putArtifactObject(ctx context.Context, st Store, now time.Time, objects ArtifactObjects, f *os.File, digest string, size int64) error {
	key, err := agentartifact.ObjectKey(digest)
	if err != nil {
		return err
	}
	if err := holdArtifactObject(ctx, st, now, digest); err != nil {
		return err
	}
	scope := objectstore.PlatformScope()
	if info, err := objects.Stat(ctx, scope, key); err == nil && info.Size == size {
		return nil
	} else if err != nil && !errors.Is(err, objectstore.ErrNotFound) {
		return fmt.Errorf("stat artifact: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := objects.Put(ctx, scope, key, f, size, "application/gzip"); err != nil {
		return fmt.Errorf("store artifact: %w", err)
	}
	return nil
}

// ---------- 拉取任务 ----------

// AgentArtifactFetcher 执行等待中的拉取（lifecycle.AgentArtifactSweeper）：领取一个制品（30 分钟租约）、从 npm 源组装、
// 写入对象存储并登记为就绪；失败时重试，次数用完后置为 failed。每次结束写一条系统审计。
type AgentArtifactFetcher struct {
	store   Store
	audit   *audit.Recorder
	clock   clock.Clock
	objects ArtifactObjects
	builder ArtifactBuilder
	logger  *slog.Logger
}

// 拉取任务的租约、单个制品与整轮的时间上限。
const (
	artifactLease        = 30 * time.Minute
	artifactBuildTimeout = 25 * time.Minute
	artifactSweepBudget  = 50 * time.Minute
)

// NewAgentArtifactFetcher 创建拉取任务。
func NewAgentArtifactFetcher(s Store, rec *audit.Recorder, c clock.Clock, objects ArtifactObjects, builder ArtifactBuilder, logger *slog.Logger) *AgentArtifactFetcher {
	return &AgentArtifactFetcher{store: s, audit: rec, clock: c, objects: objects, builder: builder, logger: logger}
}

// SweepAgentArtifacts 依次处理等待中的制品，直到没有等待的或超过本轮时间。
func (f *AgentArtifactFetcher) SweepAgentArtifacts(ctx context.Context) error {
	deadline := f.clock.Now().Add(artifactSweepBudget)
	for f.clock.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		now := f.clock.Now()
		a, err := f.store.Queries().ClaimAgentArtifact(ctx, sqlc.ClaimAgentArtifactParams{Lease: ts(now.Add(artifactLease)), Now: ts(now)})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim agent artifact: %w", err)
		}
		f.fetchOne(ctx, a)
	}
	return nil
}

func (f *AgentArtifactFetcher) fetchOne(ctx context.Context, a sqlc.AgentArtifact) {
	bctx, cancel := context.WithTimeout(ctx, artifactBuildTimeout)
	defer cancel()
	res, agentKey, version, err := f.build(bctx, a)
	q := f.store.Queries()
	if err == nil {
		_, err = q.CompleteAgentArtifact(ctx, sqlc.CompleteAgentArtifactParams{
			ID: a.ID, Attempts: a.Attempts, Sha256: res.SHA256, SizeBytes: res.Size, Entry: res.Manifest.Entry,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return // 已被重新请求或租约被接管
		}
		if err == nil {
			f.logger.InfoContext(ctx, "agent artifact ready", "agent", agentKey, "version", version, "platform", a.Platform, "sha256", res.SHA256, "size_bytes", res.Size)
			f.record(ctx, a, "agentArtifactReady", map[string]any{"agent": agentKey, "version": version, "platform": a.Platform, "sha256": res.SHA256, "size_bytes": res.Size})
			return
		}
	}
	final := domain.ArtifactFailureFinal(a.Attempts)
	msg := shortArtifactError(err)
	// 重试间隔随次数增加（1、2 分钟），避免同一轮任务立即重复失败。
	retryAt := ts(f.clock.Now().Add(time.Duration(a.Attempts) * time.Minute))
	if _, ferr := q.FailAgentArtifact(ctx, sqlc.FailAgentArtifactParams{ID: a.ID, Attempts: a.Attempts, Final: final, Error: msg, RetryAt: retryAt}); ferr != nil && !errors.Is(ferr, pgx.ErrNoRows) {
		f.logger.ErrorContext(ctx, "record agent artifact failure", "artifact_id", a.ID, "error", ferr)
		return
	}
	f.logger.WarnContext(ctx, "agent artifact fetch failed", "agent", agentKey, "version", version, "platform", a.Platform, "attempt", a.Attempts, "final", final, "error", msg)
	if final {
		f.record(ctx, a, "agentArtifactFailed", map[string]any{"agent": agentKey, "version": version, "platform": a.Platform, "error": msg})
	}
}

func (f *AgentArtifactFetcher) record(ctx context.Context, a sqlc.AgentArtifact, action string, params map[string]any) {
	result := audit.ResultSuccess
	if action == "agentArtifactFailed" {
		result = audit.ResultFailure
	}
	err := f.store.WithTx(ctx, func(q *sqlc.Queries) error {
		return f.audit.Record(ctx, q, audit.Entry{
			ActorType: audit.ActorSystem, ActorID: "agent-artifacts", Action: action, ResourceType: "agent_version",
			ResourceID: a.AgentVersionID, Result: result, Params: params,
		})
	})
	if err != nil {
		f.logger.ErrorContext(ctx, "audit agent artifact", "artifact_id", a.ID, "error", err)
	}
}

// build 组装制品写入临时文件，再上传对象存储。
func (f *AgentArtifactFetcher) build(ctx context.Context, a sqlc.AgentArtifact) (agentartifact.BuildResult, string, string, error) {
	q := f.store.Queries()
	v, err := q.GetAgentVersionByID(ctx, a.AgentVersionID)
	if err != nil {
		return agentartifact.BuildResult{}, "", "", fmt.Errorf("load version: %w", err)
	}
	def, err := q.GetAgentDefinition(ctx, v.AgentID)
	if err != nil {
		return agentartifact.BuildResult{}, "", v.Version, fmt.Errorf("load agent: %w", err)
	}
	src, err := domain.ParseAgentSource(def.Source)
	if err != nil {
		return agentartifact.BuildResult{}, def.Key, v.Version, err
	}
	if err := domain.CheckArtifactTarget(def.Kind, v.Status, src, true); err != nil {
		return agentartifact.BuildResult{}, def.Key, v.Version, err
	}
	if f.objects == nil || f.builder == nil {
		return agentartifact.BuildResult{}, def.Key, v.Version, errors.New("object storage is not configured")
	}
	tmp, err := os.CreateTemp("", "agent-artifact-*.tar.gz")
	if err != nil {
		return agentartifact.BuildResult{}, def.Key, v.Version, err
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	res, err := f.builder.Build(ctx, agentartifact.BuildRequest{
		Agent: def.Key, Version: v.Version, Platform: a.Platform, Package: src.NPM, Executable: def.Executable, EntryTemplate: src.Entry,
	}, tmp)
	if err != nil {
		return res, def.Key, v.Version, err
	}
	if err := putArtifactObject(ctx, f.store, f.clock.Now(), f.objects, tmp, res.SHA256, res.Size); err != nil {
		return res, def.Key, v.Version, err
	}
	return res, def.Key, v.Version, nil
}

// shortArtifactError 返回不截断 UTF-8 字符的简短原因；HTTP 错误中的下载地址可能含签名或令牌，不能记录。
func shortArtifactError(err error) string {
	if err == nil {
		return "unknown error"
	}
	var requestErr *url.Error
	if errors.As(err, &requestErr) {
		// 不保留底层错误文本：重定向或代理错误也可能再次包含完整地址。
		switch {
		case errors.Is(err, context.Canceled):
			return "artifact HTTP request canceled"
		case errors.Is(err, context.DeadlineExceeded):
			return "artifact HTTP request deadline exceeded"
		case requestErr.Timeout():
			return "artifact HTTP request timed out"
		default:
			return "artifact HTTP request failed"
		}
	}
	msg := strings.ToValidUTF8(err.Error(), "�")
	if len(msg) > 500 {
		end := 500
		for !utf8.RuneStart(msg[end]) {
			end--
		}
		msg = msg[:end]
	}
	return msg
}
