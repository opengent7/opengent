package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// K8sAPIRunner 在控制面驱动模式 B 的集群（需求文档 §8.3.1；M2 B2、B3）：定期重新校验凭据，为每个凭据健康的集群运行 AgentInstance 的调和
// （与 Operator 共用 Reconciler，在集群中以 Lease 选主，多个控制面副本只有一个在调和），并部署 / 升级集群内组件
// （隧道组件与出站代理）。隧道组件尚未注册时为它签发注册令牌。
type K8sAPIRunner struct {
	targets         *TargetService
	images          K8sComponentImages
	scheduleTimeout time.Duration
	interval        time.Duration
	// recheck 是凭据健康检查的间隔（M2 B3：吊销后 5 分钟内 NotReady）。
	recheck time.Duration
	logger  *slog.Logger
	// reconcile 运行一个集群的调和直到 ctx 取消（默认 k8s.RunPlatformReconciler）。
	reconcile func(ctx context.Context, p *k8s.Parsed, logger *slog.Logger) error

	mu      sync.Mutex
	running map[string]*apiCluster
}

// K8sComponentImages 是集群内组件的镜像。
type K8sComponentImages struct {
	Operator string
	Egress   string
}

type apiCluster struct {
	fingerprint string
	cancel      context.CancelFunc
	done        chan struct{}
}

// registrationRetry 是隧道组件未能使用注册令牌（令牌过期、组件未能启动）时重新签发的间隔。
const registrationRetry = 30 * time.Minute

// NewK8sAPIRunner 创建 K8sAPIRunner。scheduleTimeout 是实例 Pod 无法调度时等待的时间（lifecycle.schedule_timeout）。
func NewK8sAPIRunner(targets *TargetService, images K8sComponentImages, scheduleTimeout time.Duration, logger *slog.Logger) *K8sAPIRunner {
	return &K8sAPIRunner{
		targets:         targets,
		images:          images,
		scheduleTimeout: scheduleTimeout,
		interval:        30 * time.Second,
		recheck:         2 * time.Minute,
		logger:          logger,
		running:         map[string]*apiCluster{},
		reconcile: func(ctx context.Context, p *k8s.Parsed, logger *slog.Logger) error {
			return k8s.RunPlatformReconciler(ctx, p.Config, "", scheduleTimeout, logger)
		},
	}
}

// SetIntervals 调整同步与凭据健康检查的间隔（在 Run 之前调用；测试用）。
func (r *K8sAPIRunner) SetIntervals(sync, recheck time.Duration) {
	r.interval, r.recheck = sync, recheck
}

// Run 定期同步直到 ctx 取消，退出前停止全部调和。
func (r *K8sAPIRunner) Run(ctx context.Context) {
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		if err := r.Sync(ctx); err != nil && ctx.Err() == nil {
			r.logger.WarnContext(ctx, "sync kubernetes api targets", "error", err)
		}
		select {
		case <-ctx.Done():
			r.stopAll()
			return
		case <-t.C:
		}
	}
}

// Sync 对齐正在调和的集群并部署集群内组件（导出供测试调用）。
func (r *K8sAPIRunner) Sync(ctx context.Context) error {
	var rows []sqlc.ListK8sAPITargetsRow
	if err := r.targets.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListK8sAPITargets(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("list kubernetes api targets: %w", err)
	}
	// 凭据到期重新校验（并发进行，每个集群最多 30 秒），再为健康的集群运行调和与部署组件。凭据失效时停止调和，
	// 已运行的 Pod 与隧道组件不受影响。
	parsed := make([]*k8s.Parsed, len(rows))
	healthy := make([]bool, len(rows))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for i, row := range rows {
		p, err := r.targets.openK8sCredential(sqlc.TargetK8sCredential{TargetID: row.ID, TenantID: row.TenantID, CredentialEnc: row.CredentialEnc})
		if err != nil {
			r.logger.WarnContext(ctx, "open kubernetes credential", "target_id", row.ID, "error", err)
			continue
		}
		parsed[i], healthy[i] = p, row.Healthy
		if row.CheckedAt.Valid && time.Since(row.CheckedAt.Time) < r.recheck {
			continue
		}
		g.Go(func() error {
			h, err := r.targets.RecheckK8sCredential(gctx, row, p)
			if err != nil {
				r.logger.WarnContext(gctx, "recheck kubernetes credential", "target_id", row.ID, "error", err)
			}
			healthy[i] = h
			return nil
		})
	}
	_ = g.Wait()
	desired := map[string]bool{}
	for i, row := range rows {
		if parsed[i] == nil || !healthy[i] {
			continue
		}
		desired[row.ID] = true
		sum := sha256.Sum256(row.CredentialEnc)
		r.ensureReconciling(row.ID, hex.EncodeToString(sum[:8]), parsed[i])
		if err := r.deploy(ctx, row, parsed[i]); err != nil {
			r.logger.WarnContext(ctx, "deploy in-cluster components", "target_id", row.ID, "error", err)
		}
	}
	r.mu.Lock()
	for id, c := range r.running {
		if !desired[id] {
			c.cancel()
			delete(r.running, id)
		}
	}
	r.mu.Unlock()
	return nil
}

// ensureReconciling 为集群运行调和；凭据变化时以新凭据重启。
func (r *K8sAPIRunner) ensureReconciling(targetID, fingerprint string, p *k8s.Parsed) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.running[targetID]; ok {
		if c.fingerprint == fingerprint {
			return
		}
		c.cancel()
	}
	// 调和跨越单次 Sync，由目标移除、凭据更新或 Run 退出时主动取消。
	ctx, cancel := context.WithCancel(context.Background())
	c := &apiCluster{fingerprint: fingerprint, cancel: cancel, done: make(chan struct{})}
	r.running[targetID] = c
	logger := r.logger.With("target_id", targetID)
	go func() {
		defer close(c.done)
		for {
			err := r.reconcile(ctx, p, logger)
			if ctx.Err() != nil {
				return
			}
			logger.Warn("kubernetes reconciler stopped; restarting", "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
	}()
}

func (r *K8sAPIRunner) stopAll() {
	r.mu.Lock()
	running := r.running
	r.running = map[string]*apiCluster{}
	r.mu.Unlock()
	for _, c := range running {
		c.cancel()
		<-c.done
	}
}

// deploy 部署或升级集群内组件；隧道组件尚未注册且没有有效的注册令牌时签发一个。
func (r *K8sAPIRunner) deploy(ctx context.Context, row sqlc.ListK8sAPITargetsRow, p *k8s.Parsed) error {
	scheme, err := k8s.ClientScheme()
	if err != nil {
		return fmt.Errorf("register kubernetes api types: %w", err)
	}
	c, err := client.New(p.Config, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create kubernetes client: %w", err)
	}
	i := r.targets.install
	spec := k8s.ComponentSpec{
		OperatorImage: r.images.Operator, EgressImage: r.images.Egress, EnrollAddr: i.EnrollAddr, HubAddr: i.HubAddr,
		ServerName: i.ServerName, CAFingerprint: i.CAFingerprint, ClusterName: row.Name, ScheduleTimeout: r.scheduleTimeout,
	}
	registered, err := k8s.TunnelRegistered(ctx, c)
	if err != nil {
		return err
	}
	if !registered {
		since, pending, err := k8s.RegistrationIssuedAt(ctx, c)
		if err != nil {
			return err
		}
		if !pending || time.Since(since) > registrationRetry {
			if spec.RegistrationToken, err = r.targets.issueSystemRegistrationToken(ctx, row.TenantID, row.ID); err != nil {
				return err
			}
			spec.IssuedAt = time.Now()
		}
	}
	return k8s.DeployComponents(ctx, c, spec)
}

// issueSystemRegistrationToken 为模式 B 的隧道组件签发注册令牌（平台自身发起，写审计）。
func (s *TargetService) issueSystemRegistrationToken(ctx context.Context, tenantID, targetID string) (string, error) {
	if s.install.CAFingerprint == "" {
		return "", errors.New("node enrollment is not configured on this platform")
	}
	token, hash, err := auth.NewOpaqueToken(NodeTokenPrefix)
	if err != nil {
		return "", fmt.Errorf("generate registration token: %w", err)
	}
	exp := s.clock.Now().Add(s.install.RegistrationTTL)
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rec, err := q.CreateRegistrationToken(ctx, sqlc.CreateRegistrationTokenParams{
			ID: ids.New(ids.RegistrationToken), TenantID: tenantID, TargetID: targetID, TokenHash: hash, ExpiresAt: ts(exp),
		})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "k8s-api", Action: "createRegistrationToken",
			ResourceType: "target", ResourceID: targetID, Params: map[string]any{"token_id": rec.ID, "expires_at": exp, "mode": "api"},
		})
	})
	if err != nil {
		return "", fmt.Errorf("issue registration token for %s: %w", targetID, err)
	}
	return token, nil
}
