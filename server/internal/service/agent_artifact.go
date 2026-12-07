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

type ArtifactObjects interface {
	Put(ctx context.Context, scope objectstore.Scope, key string, r io.Reader, size int64, contentType string) (objectstore.ObjectInfo, error)
	Stat(ctx context.Context, scope objectstore.Scope, key string) (objectstore.ObjectInfo, error)
	PresignGet(ctx context.Context, scope objectstore.Scope, key string) (*url.URL, error)
	PresignGetFor(ctx context.Context, scope objectstore.Scope, key string, ttl time.Duration) (*url.URL, error)
}

type ArtifactBuilder interface {
	Build(ctx context.Context, req agentartifact.BuildRequest, out io.Writer) (agentartifact.BuildResult, error)
}

func errObjectStoreRequired() error {
	return errs.New(errs.CodeUnavailable, "object storage is not configured; agent artifacts need it").
		WithDetails(map[string]any{"reason": "object_storage_disabled"})
}

func (s *CatalogService) SetArtifactStorage(objects ArtifactObjects, enqueue func(context.Context) error) {
	s.artifactObjects, s.enqueueArtifacts = objects, enqueue
}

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
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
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

func actorUserID(ctx context.Context) string {
	if id, ok := auth.FromContext(ctx); ok && !id.IsServiceAccount() {
		return id.UserID
	}
	return ""
}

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

// 在读取请求体前先校验版本，避免流式上传期间持有事务锁（落库前会复核）。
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

func (s *CatalogService) storeArtifactObject(ctx context.Context, f *os.File, digest string, size int64) error {
	return putArtifactObject(ctx, s.store, s.clock.Now(), s.artifactObjects, f, digest, size)
}

// 覆盖上传/拉取（至多 25 分钟、租约 30 分钟）到落库登记的窗口，GC 跳过保留期内摘要。
const artifactHoldTTL = 2 * time.Hour

// 写对象存储前在摘要锁下登记，与 GC 删除互斥：提交后 GC 要么已删旧对象（随后 Stat 重写），要么见登记跳过。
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

type AgentArtifactFetcher struct {
	store   Store
	audit   *audit.Recorder
	clock   clock.Clock
	objects ArtifactObjects
	builder ArtifactBuilder
	logger  *slog.Logger
}

const (
	artifactLease        = 30 * time.Minute
	artifactBuildTimeout = 25 * time.Minute
	artifactSweepBudget  = 50 * time.Minute
)

func NewAgentArtifactFetcher(s Store, rec *audit.Recorder, c clock.Clock, objects ArtifactObjects, builder ArtifactBuilder, logger *slog.Logger) *AgentArtifactFetcher {
	return &AgentArtifactFetcher{store: s, audit: rec, clock: c, objects: objects, builder: builder, logger: logger}
}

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
			return
		}
		if err == nil {
			f.logger.InfoContext(ctx, "agent artifact ready", "agent", agentKey, "version", version, "platform", a.Platform, "sha256", res.SHA256, "size_bytes", res.Size)
			f.record(ctx, a, "agentArtifactReady", map[string]any{"agent": agentKey, "version": version, "platform": a.Platform, "sha256": res.SHA256, "size_bytes": res.Size})
			return
		}
	}
	final := domain.ArtifactFailureFinal(a.Attempts)
	msg := shortArtifactError(err)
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

// HTTP 错误中的下载地址可能含签名或令牌，严禁记录底层错误文本。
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
