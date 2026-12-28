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
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type RegistryConfig struct {
	Enabled           bool
	Host              string
	Namespace         string
	PullTokenTTL      time.Duration
	RobotTokenTTL     time.Duration
	RobotTTL          time.Duration
	RobotRotateBefore time.Duration
}

const ImageGCRetention = 7 * 24 * time.Hour

const imageGCBatch = 100

const (
	defaultRegistryTokenIPRateLimit   = 300
	defaultRegistryTokenAuthFailLimit = 20
)

type RegistryService struct {
	store       Store
	box         *secret.Box
	audit       *audit.Recorder
	clk         clock.Clock
	cfg         RegistryConfig
	signer      *registry.Signer
	client      *registry.Client
	ipLimiter   Limiter
	failLimiter FailureLimiter
	logger      *slog.Logger
	templates   func(ctx context.Context, now time.Time) error
}

func (s *RegistryService) SetSandboxTemplateCleaner(fn func(ctx context.Context, now time.Time) error) {
	s.templates = fn
}

func (s *RegistryService) SetLimiters(ip Limiter, fail FailureLimiter) {
	if ip != nil {
		s.ipLimiter = ip
	}
	if fail != nil {
		s.failLimiter = fail
	}
}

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
	return &RegistryService{
		store:       s,
		box:         box,
		audit:       rec,
		clk:         clk,
		cfg:         cfg,
		signer:      signer,
		client:      client,
		ipLimiter:   ratelimit.NewMemory(defaultRegistryTokenIPRateLimit, time.Minute, clk),
		failLimiter: ratelimit.NewMemory(defaultRegistryTokenAuthFailLimit, time.Minute, clk),
		logger:      logger,
	}
}

func (s *RegistryService) Enabled() bool { return s != nil && s.cfg.Enabled }

type RegistryTokenRequest struct {
	Authorization string
	Service       string
	Scopes        []string
}

type RegistryToken struct {
	Token     string
	ExpiresIn int
	IssuedAt  time.Time
	Access    []domain.RegistryAccess
}

var errRegistryAuth = errs.New(errs.CodeUnauthenticated, "invalid registry credentials")

func (s *RegistryService) IssueToken(ctx context.Context, in RegistryTokenRequest) (*RegistryToken, error) {
	ip := clientinfo.From(ctx).IP
	if s.ipLimiter != nil {
		if ok, retry := s.ipLimiter.Allow("registry:ip:" + ip); !ok {
			return nil, rateLimited(retry)
		}
	}
	ipFailKey := "registry:fail:ip:" + ip
	if s.failLimiter != nil {
		if blocked, retry := s.failLimiter.Blocked(ipFailKey); blocked {
			return nil, rateLimited(retry)
		}
	}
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
		if s.failLimiter != nil {
			s.failLimiter.Allow(ipFailKey)
		}
		return nil, errs.New(errs.CodeUnauthenticated, "registry credentials required")
	}
	tenantID, robotID, ok := strings.Cut(user, ".")
	if !ok || !ids.Valid(ids.Tenant, tenantID) || !ids.Valid(ids.RegistryRobotCredential, robotID) {
		if s.failLimiter != nil {
			s.failLimiter.Allow(ipFailKey)
		}
		return nil, errRegistryAuth
	}
	credFailKey := "registry:fail:cred:" + auth.HashToken(tenantID+"."+robotID)
	if s.failLimiter != nil {
		if blocked, retry := s.failLimiter.Blocked(credFailKey); blocked {
			return nil, rateLimited(retry)
		}
	}
	now := s.clk.Now()
	readScope := store.Scope{TenantID: tenantID, ReadOnly: true}
	recordAuthFail := func() {
		if s.failLimiter != nil {
			s.failLimiter.Allow(ipFailKey)
			s.failLimiter.Allow(credFailKey)
		}
	}
	var robot sqlc.RegistryRobotCredential
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		r, err := q.GetRegistryRobot(ctx, sqlc.GetRegistryRobotParams{TenantID: tenantID, ID: robotID})
		if err != nil {
			return err
		}
		robot = r
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		recordAuthFail()
		return nil, errRegistryAuth
	}
	if err != nil {
		return nil, err
	}
	if robot.Username != user || robot.RevokedAt.Valid || !robot.ExpiresAt.Time.After(now) ||
		subtle.ConstantTimeCompare([]byte(robot.SecretHash), []byte(auth.HashToken(pass))) != 1 {
		recordAuthFail()
		return nil, errRegistryAuth
	}
	var tenantRow sqlc.Tenant
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		t, err := q.GetTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		tenantRow = t
		return nil
	})
	if err != nil {
		return nil, err
	}
	if tenantRow.Status != domain.TenantActive {
		recordAuthFail()
		return nil, errRegistryAuth
	}
	var settings domain.ImageBuildSettings
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		cfg, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		settings = cfg
		return nil
	})
	if err != nil {
		return nil, err
	}
	auditIssue := settings.AuditRegistryTokens
	targetID := robot.TargetID
	granted := domain.GrantRegistryPull(s.cfg.Namespace, tenantID, requested)
	tok, exp, err := s.signer.Issue(user, granted, s.cfg.RobotTokenTTL)
	if err != nil {
		return nil, err
	}
	if auditIssue {
		if err := s.auditTokenIssue(ctx, tenantID, robotID, targetID, granted); err != nil {
			return nil, err
		}
	}
	s.logger.DebugContext(ctx, "registry token issued", "tenant_id", tenantID, "robot_id", robotID,
		"requested", len(requested), "granted", len(granted))
	ttl := s.cfg.RobotTokenTTL
	return &RegistryToken{Token: tok, ExpiresIn: int(ttl.Seconds()), IssuedAt: exp.Add(-ttl), Access: granted}, nil
}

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
	if err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		tt, err := q.GetRegistryTargetType(ctx, sqlc.GetRegistryTargetTypeParams{
			ID: inst.TargetID.String, TenantID: inst.TenantID, PoolTenantID: ids.PoolTenant,
		})
		if err != nil {
			return err
		}
		targetType = tt
		return nil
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
		return &provider.RegistryAuth{
			Server: s.cfg.Host, Username: user, Password: pass, Scope: s.cfg.Host + "/" + strings.TrimSuffix(prefix, "/"),
		}, nil
	}
}

func registryRobotPurpose(tenantID, targetID, robotID string) string {
	return "registry_robot:" + tenantID + ":" + targetID + ":" + robotID
}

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

func (s *RegistryService) Repository(tenantID, imageKey string) (string, error) {
	repo, err := domain.RegistryTenantRepository(s.cfg.Namespace, tenantID, imageKey)
	if err != nil {
		return "", err
	}
	return s.cfg.Host + "/" + repo, nil
}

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

func (s *RegistryService) CanTag() bool { return s.Enabled() && s.client != nil }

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
		if err := s.templates(ctx, now); err != nil {
			s.logger.WarnContext(ctx, "clean up sandbox templates of pruned builds", "error", err)
		}
	}
	return nil
}

func (s *RegistryService) pruneBuild(ctx context.Context, b sqlc.ListPrunableImageBuildsRow, cutoff pgtype.Timestamptz) error {
	var marked int64
	if err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		_, err := q.GetCustomImageBuildForUpdate(ctx, sqlc.GetCustomImageBuildForUpdateParams{TenantID: b.TenantID, ID: b.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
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
	return s.client.DeleteManifest(ctx, img.Repository, img.Digest, tok)
}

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

func (s *RegistryService) Host() string { return s.cfg.Host }

func (s *RegistryService) PlatformVariantRepository() string {
	if !s.Enabled() {
		return ""
	}
	return s.cfg.Namespace + "/" + domain.RegistryPlatformDir + "/runtime-variants"
}
