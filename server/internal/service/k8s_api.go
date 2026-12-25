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

type K8sAPIRunner struct {
	targets         *TargetService
	images          K8sComponentImages
	scheduleTimeout time.Duration
	interval        time.Duration
	recheck         time.Duration
	logger          *slog.Logger
	reconcile       func(ctx context.Context, p *k8s.Parsed, logger *slog.Logger) error

	mu      sync.Mutex
	running map[string]*apiCluster
	wg      sync.WaitGroup
}

type K8sComponentImages struct {
	Operator string
	Egress   string
}

type apiCluster struct {
	fingerprint string
	cancel      context.CancelFunc
	done        chan struct{}
}

const registrationRetry = 30 * time.Minute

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

func (r *K8sAPIRunner) SetIntervals(sync, recheck time.Duration) {
	r.interval, r.recheck = sync, recheck
}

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

func (r *K8sAPIRunner) Sync(ctx context.Context) error {
	var rows []sqlc.ListK8sAPITargetsRow
	if err := r.targets.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListK8sAPITargets(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("list kubernetes api targets: %w", err)
	}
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
	var stopped []*apiCluster
	r.mu.Lock()
	for id, c := range r.running {
		if !desired[id] {
			c.cancel()
			delete(r.running, id)
			stopped = append(stopped, c)
		}
	}
	r.mu.Unlock()
	for _, c := range stopped {
		<-c.done
	}
	return nil
}

func (r *K8sAPIRunner) ensureReconciling(targetID, fingerprint string, p *k8s.Parsed) {
	r.mu.Lock()
	var prev *apiCluster
	if c, ok := r.running[targetID]; ok {
		if c.fingerprint == fingerprint {
			r.mu.Unlock()
			return
		}
		prev = c
		prev.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &apiCluster{fingerprint: fingerprint, cancel: cancel, done: make(chan struct{})}
	r.running[targetID] = c
	r.wg.Add(1)
	r.mu.Unlock()
	logger := r.logger.With("target_id", targetID)
	go func() {
		defer r.wg.Done()
		defer close(c.done)
		if prev != nil {
			<-prev.done
		}
		if ctx.Err() != nil {
			return
		}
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
	}
	r.wg.Wait()
}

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
