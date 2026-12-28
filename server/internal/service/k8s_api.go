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
	targets            *TargetService
	images             K8sComponentImages
	scheduleTimeout    time.Duration
	interval           time.Duration
	recheck            time.Duration
	driftReconcile     time.Duration
	deployTimeout      time.Duration
	logger             *slog.Logger
	now                func() time.Time
	reconcile          func(ctx context.Context, p *k8s.Parsed, logger *slog.Logger) error
	deployFn           func(ctx context.Context, row sqlc.ListK8sAPITargetsRow, p *k8s.Parsed) (bool, error)
	tunnelRegisteredFn func(ctx context.Context, row sqlc.ListK8sAPITargetsRow, p *k8s.Parsed) (bool, error)

	mu       sync.Mutex
	running  map[string]*apiCluster
	deployed map[string]k8sDeployedState
	clients  map[string]k8sCachedClient
	wg       sync.WaitGroup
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

type k8sDeployedState struct {
	credentialFingerprint string
	specHash              string
	tunnelRegistered      bool
	deployedAt            time.Time
}

type k8sCachedClient struct {
	credFP string
	client client.Client
}

const (
	registrationRetry         = 30 * time.Minute
	k8sDeployConcurrency      = 8
	k8sDeployTimeout          = 15 * time.Second
	k8sDriftReconcileInterval = 10 * time.Minute
)

func NewK8sAPIRunner(targets *TargetService, images K8sComponentImages, scheduleTimeout time.Duration, logger *slog.Logger) *K8sAPIRunner {
	r := &K8sAPIRunner{
		targets:         targets,
		images:          images,
		scheduleTimeout: scheduleTimeout,
		interval:        30 * time.Second,
		recheck:         2 * time.Minute,
		driftReconcile:  k8sDriftReconcileInterval,
		deployTimeout:   k8sDeployTimeout,
		logger:          logger,
		now:             time.Now,
		running:         map[string]*apiCluster{},
		deployed:        map[string]k8sDeployedState{},
		clients:         map[string]k8sCachedClient{},
		reconcile: func(ctx context.Context, p *k8s.Parsed, logger *slog.Logger) error {
			return k8s.RunPlatformReconciler(ctx, p.Config, "", scheduleTimeout, logger)
		},
	}
	r.deployFn = r.deployCluster
	r.tunnelRegisteredFn = r.checkTunnelRegistered
	return r
}

func k8sCredentialFingerprint(enc []byte) string {
	sum := sha256.Sum256(enc)
	return hex.EncodeToString(sum[:])
}

func (r *K8sAPIRunner) clientFor(targetID, credFP string, p *k8s.Parsed) (client.Client, error) {
	r.mu.Lock()
	if cached, ok := r.clients[targetID]; ok && cached.credFP == credFP && cached.client != nil {
		r.mu.Unlock()
		return cached.client, nil
	}
	r.mu.Unlock()

	scheme, err := k8s.ClientScheme()
	if err != nil {
		return nil, fmt.Errorf("register kubernetes api types: %w", err)
	}
	c, err := client.New(p.Config, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("create kubernetes client: %w", err)
	}
	r.mu.Lock()
	if r.clients == nil {
		r.clients = map[string]k8sCachedClient{}
	}
	r.clients[targetID] = k8sCachedClient{credFP: credFP, client: c}
	r.mu.Unlock()
	return c, nil
}

func (r *K8sAPIRunner) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *K8sAPIRunner) effectiveDeployTimeout() time.Duration {
	if r.deployTimeout > 0 {
		return r.deployTimeout
	}
	return k8sDeployTimeout
}

func (r *K8sAPIRunner) effectiveDriftReconcile() time.Duration {
	if r.driftReconcile > 0 {
		return r.driftReconcile
	}
	return k8sDriftReconcileInterval
}

func (r *K8sAPIRunner) componentSpecHash(clusterName string) string {
	i := r.targets.install
	h := sha256.New()
	for _, field := range []string{
		r.images.Operator,
		r.images.Egress,
		i.EnrollAddr,
		i.HubAddr,
		i.ServerName,
		i.CAFingerprint,
		clusterName,
		r.scheduleTimeout.String(),
	} {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(field), field)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (r *K8sAPIRunner) needsDeployLocked(targetID, credFP, specHash string, now time.Time) bool {
	prev, ok := r.deployed[targetID]
	if !ok {
		return true
	}
	if !prev.tunnelRegistered || prev.credentialFingerprint != credFP || prev.specHash != specHash {
		return true
	}
	return now.Sub(prev.deployedAt) >= r.effectiveDriftReconcile()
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
	if err := withScopeReadBatch(ctx, r.targets.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		listed, err := q.ListK8sAPITargets(ctx)
		if err != nil {
			return err
		}
		rows = listed
		return nil
	}); err != nil {
		return fmt.Errorf("list kubernetes api targets: %w", err)
	}
	parsed := make([]*k8s.Parsed, len(rows))
	healthy := make([]bool, len(rows))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	now := r.currentTime()
	for i, row := range rows {
		if ctx.Err() != nil {
			break
		}
		p, err := r.targets.openK8sCredential(sqlc.TargetK8sCredential{TargetID: row.ID, TenantID: row.TenantID, CredentialEnc: row.CredentialEnc})
		if err != nil {
			r.logger.WarnContext(ctx, "open kubernetes credential", "target_id", row.ID, "error", err)
			continue
		}
		parsed[i], healthy[i] = p, row.Healthy
		if row.CheckedAt.Valid && now.Sub(row.CheckedAt.Time) < r.recheck {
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
	if err := ctx.Err(); err != nil {
		return err
	}

	type syncTask struct {
		row         sqlc.ListK8sAPITargetsRow
		parsed      *k8s.Parsed
		credFP      string
		specHash    string
		needsDeploy bool
	}
	desired := make(map[string]bool, len(rows))
	tasks := make([]syncTask, 0, len(rows))
	deployNow := r.currentTime()
	for i, row := range rows {
		if parsed[i] == nil || !healthy[i] {
			continue
		}
		desired[row.ID] = true
		credFP := k8sCredentialFingerprint(row.CredentialEnc)
		reconcileFP := credFP[:16]
		specHash := r.componentSpecHash(row.Name)
		r.ensureReconciling(row.ID, reconcileFP, parsed[i])
		r.mu.Lock()
		need := r.needsDeployLocked(row.ID, credFP, specHash, deployNow)
		r.mu.Unlock()
		tasks = append(tasks, syncTask{
			row:         row,
			parsed:      parsed[i],
			credFP:      credFP,
			specHash:    specHash,
			needsDeploy: need,
		})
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
	for id := range r.deployed {
		if !desired[id] {
			delete(r.deployed, id)
		}
	}
	for id := range r.clients {
		if !desired[id] {
			delete(r.clients, id)
		}
	}
	r.mu.Unlock()
	for _, c := range stopped {
		<-c.done
	}

	if len(tasks) > 0 {
		deployFn := r.deployFn
		if deployFn == nil {
			deployFn = r.deployCluster
		}
		checkTunnelFn := r.tunnelRegisteredFn
		if checkTunnelFn == nil {
			checkTunnelFn = r.checkTunnelRegistered
		}
		var dg errgroup.Group
		dg.SetLimit(k8sDeployConcurrency)
		for _, task := range tasks {
			if ctx.Err() != nil {
				break
			}
			dg.Go(func() error {
				dctx, cancel := context.WithTimeout(ctx, r.effectiveDeployTimeout())
				defer cancel()
				if !task.needsDeploy {
					registered, err := checkTunnelFn(dctx, task.row, task.parsed)
					if err != nil {
						r.logger.WarnContext(ctx, "check tunnel registration", "target_id", task.row.ID, "error", err)
						return nil
					}
					if registered {
						return nil
					}
					r.mu.Lock()
					if cur, ok := r.deployed[task.row.ID]; ok && cur.credentialFingerprint == task.credFP && cur.specHash == task.specHash {
						cur.tunnelRegistered = false
						r.deployed[task.row.ID] = cur
					}
					r.mu.Unlock()
				}
				registered, err := deployFn(dctx, task.row, task.parsed)
				if err != nil {
					r.logger.WarnContext(ctx, "deploy in-cluster components", "target_id", task.row.ID, "error", err)
					return nil
				}
				r.mu.Lock()
				if r.deployed == nil {
					r.deployed = map[string]k8sDeployedState{}
				}
				r.deployed[task.row.ID] = k8sDeployedState{
					credentialFingerprint: task.credFP,
					specHash:              task.specHash,
					tunnelRegistered:      registered,
					deployedAt:            r.currentTime(),
				}
				r.mu.Unlock()
				return nil
			})
		}
		_ = dg.Wait()
	}
	return ctx.Err()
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
	r.deployed = map[string]k8sDeployedState{}
	r.clients = map[string]k8sCachedClient{}
	r.mu.Unlock()
	for _, c := range running {
		c.cancel()
	}
	r.wg.Wait()
}

func (r *K8sAPIRunner) checkTunnelRegistered(ctx context.Context, row sqlc.ListK8sAPITargetsRow, p *k8s.Parsed) (bool, error) {
	c, err := r.clientFor(row.ID, k8sCredentialFingerprint(row.CredentialEnc), p)
	if err != nil {
		return false, err
	}
	return k8s.TunnelRegistered(ctx, c)
}

func (r *K8sAPIRunner) deployCluster(ctx context.Context, row sqlc.ListK8sAPITargetsRow, p *k8s.Parsed) (bool, error) {
	c, err := r.clientFor(row.ID, k8sCredentialFingerprint(row.CredentialEnc), p)
	if err != nil {
		return false, err
	}
	i := r.targets.install
	spec := k8s.ComponentSpec{
		OperatorImage: r.images.Operator, EgressImage: r.images.Egress, EnrollAddr: i.EnrollAddr, HubAddr: i.HubAddr,
		ServerName: i.ServerName, CAFingerprint: i.CAFingerprint, ClusterName: row.Name, ScheduleTimeout: r.scheduleTimeout,
	}
	registered, err := k8s.TunnelRegistered(ctx, c)
	if err != nil {
		return false, err
	}
	if !registered {
		since, pending, err := k8s.RegistrationIssuedAt(ctx, c)
		if err != nil {
			return false, err
		}
		if !pending || r.currentTime().Sub(since) > registrationRetry {
			if spec.RegistrationToken, err = r.targets.issueSystemRegistrationToken(ctx, row.TenantID, row.ID); err != nil {
				return false, err
			}
			spec.IssuedAt = r.currentTime()
		}
	}
	if err := k8s.DeployComponents(ctx, c, spec); err != nil {
		return false, err
	}
	return registered, nil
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
