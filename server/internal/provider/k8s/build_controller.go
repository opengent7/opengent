package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	authorizationv1client "k8s.io/client-go/kubernetes/typed/authorization/v1"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

var ErrBuildsNotEnabled = errors.New("image builds are not enabled on this cluster")

const BuildsEnableHint = "install or upgrade the Operator chart with --set builds.enabled=true (mode B: re-apply the RBAC manifest from Admin Web); see ops-image-build.md"

const BuildCheckInterval = 2 * time.Minute

type buildAccess struct {
	group, resource, subresource, verb string
}

func (a buildAccess) String() string {
	r := a.resource
	if a.subresource != "" {
		r += "/" + a.subresource
	}
	return a.verb + " " + r
}

var reconcilerBuildAccess = []buildAccess{
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "list"},
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "watch"},
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", subresource: "status", verb: "update"},
	{resource: "pods", verb: "list"},
	{resource: "pods", verb: "watch"},
	{resource: "pods", verb: "create"},
}

var tunnelBuildAccess = []buildAccess{
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "create"},
	{group: v1alpha1.GroupVersion.Group, resource: "imagebuilds", verb: "patch"},
	{resource: "secrets", verb: "create"},
	{resource: "secrets", verb: "patch"},
}

type buildAccessOutcome struct {
	done    bool
	allowed bool
	err     error
	primary bool
}

func missingBuildAccess(ctx context.Context, reviews authorizationv1client.SelfSubjectAccessReviewInterface, checks []buildAccess) (string, error) {
	if len(checks) == 0 {
		return "", nil
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("review %s in %s: %w", checks[0], BuildNamespace, err)
	}
	if len(checks) == 1 {
		a := checks[0]
		review, err := reviews.Create(ctx, &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: BuildNamespace, Group: a.group, Resource: a.resource, Subresource: a.subresource, Verb: a.verb,
			}},
		}, metav1.CreateOptions{})
		if err != nil {
			return "", fmt.Errorf("review %s in %s: %w", a, BuildNamespace, err)
		}
		if !review.Status.Allowed {
			return fmt.Sprintf("no permission to %s in namespace %s", a, BuildNamespace), nil
		}
		return "", nil
	}

	outcomes := make([]buildAccessOutcome, len(checks))
	checkCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var next atomic.Int64
	workers := min(len(checks), checkMaxConcurrency)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if checkCtx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= len(checks) {
					return
				}
				a := checks[idx]
				review, err := reviews.Create(checkCtx, &authorizationv1.SelfSubjectAccessReview{
					Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
						Namespace: BuildNamespace, Group: a.group, Resource: a.resource, Subresource: a.subresource, Verb: a.verb,
					}},
				}, metav1.CreateOptions{})
				if err != nil {
					primary := !errors.Is(context.Cause(checkCtx), errCheckAborted) || sanitizeK8sErrorCategory(err) != ""
					outcomes[idx] = buildAccessOutcome{done: true, err: err, primary: primary}
					cancel(errCheckAborted)
					return
				}
				outcomes[idx] = buildAccessOutcome{done: true, allowed: review.Status.Allowed}
			}
		}()
	}
	wg.Wait()

	sawIncomplete := false
	for i, o := range outcomes {
		if o.err != nil && o.primary && !errors.Is(o.err, context.Canceled) {
			return "", fmt.Errorf("review %s in %s: %w", checks[i], BuildNamespace, o.err)
		}
		if !o.done || o.err != nil {
			sawIncomplete = true
			continue
		}
		if !sawIncomplete && !o.allowed {
			return fmt.Sprintf("no permission to %s in namespace %s", checks[i], BuildNamespace), nil
		}
	}
	if sawIncomplete {
		for i, o := range outcomes {
			if o.err != nil && o.primary {
				return "", fmt.Errorf("review %s in %s: %w", checks[i], BuildNamespace, o.err)
			}
		}
		for i, o := range outcomes {
			if o.err != nil {
				return "", fmt.Errorf("review %s in %s: %w", checks[i], BuildNamespace, o.err)
			}
		}
		for i, o := range outcomes {
			if !o.done {
				if err := ctx.Err(); err != nil {
					return "", fmt.Errorf("review %s in %s: %w", checks[i], BuildNamespace, err)
				}
				return "", fmt.Errorf("review %s in %s: %w", checks[i], BuildNamespace, context.Canceled)
			}
		}
	}
	return "", nil
}

// external: BuildsReady runs against both trusted in-cluster configs (ctrl.GetConfig(), targeting ClusterIP/loopback like ctrl.NewManager)
// and untrusted BYOC configs parsed via ParseWithOptions; ephemeralHTTPClient preserves caller Dial/Proxy/noRedirectRoundTripper
// while enforcing CheckRedirect against 3xx redirects and closing uncached connections on return.
func BuildsReady(ctx context.Context, cfg *rest.Config) (string, error) {
	hc, cleanup, err := ephemeralHTTPClient(cfg)
	if err != nil {
		return "", err
	}
	defer cleanup()
	cs, err := kubernetes.NewForConfigAndClient(cfg, hc)
	if err != nil {
		return "", err
	}
	installed, err := imageBuildsInstalled(ctx, cs.DiscoveryClient)
	if err != nil {
		return "", err
	}
	if !installed {
		return ErrNoBuildCRD.Error(), nil
	}
	return missingBuildAccess(ctx, cs.AuthorizationV1().SelfSubjectAccessReviews(), reconcilerBuildAccess)
}

type BuildController struct {
	Config           *rest.Config
	Scheme           *runtime.Scheme
	Logger           *slog.Logger
	Required         bool
	Interval         time.Duration
	CacheSyncTimeout time.Duration
	Ready            func(ctx context.Context) (string, error)
}

var _ manager.LeaderElectionRunnable = (*BuildController)(nil)

func (c *BuildController) NeedLeaderElection() bool { return true }

func (c *BuildController) Start(ctx context.Context) error {
	interval := c.Interval
	if interval <= 0 {
		interval = BuildCheckInterval
	}
	ready := c.Ready
	if ready == nil {
		ready = func(ctx context.Context) (string, error) { return BuildsReady(ctx, c.Config) }
	}
	level := slog.LevelInfo
	if c.Required {
		level = slog.LevelWarn
	}
	lastReason := ""
	for {
		reason, err := ready(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			c.Logger.WarnContext(ctx, "check whether image builds can be reconciled", "error", err)
		case reason != "":
			if reason != lastReason {
				c.Logger.Log(ctx, level, "image builds are not reconciled on this cluster; checking again periodically",
					"reason", reason, "hint", BuildsEnableHint)
			}
			lastReason = reason
		default:
			lastReason = ""
			c.Logger.InfoContext(ctx, "reconciling image builds", "namespace", BuildNamespace)
			err := c.run(ctx)
			if ctx.Err() != nil {
				return nil
			}
			c.Logger.WarnContext(ctx, "image build reconciler stopped; retrying", "error", err, "retry_in", interval)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

func (c *BuildController) run(ctx context.Context) error {
	ctrlOpts := ctrlconfig.Controller{SkipNameValidation: ptr(true)}
	if c.CacheSyncTimeout > 0 {
		ctrlOpts.CacheSyncTimeout = c.CacheSyncTimeout
	}
	mgr, err := ctrl.NewManager(c.Config, ctrl.Options{
		Scheme:                 c.Scheme,
		Logger:                 logr.FromSlogHandler(c.Logger.Handler()),
		HealthProbeBindAddress: "0",
		Metrics:                metricsserver.Options{BindAddress: "0"},
		Cache: cache.Options{
			DefaultNamespaces: map[string]cache.Config{BuildNamespace: {}},
			DefaultTransform:  cache.TransformStripManagedFields(),
		},
		Client:     client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		Controller: ctrlOpts,
	})
	if err != nil {
		return fmt.Errorf("create image build manager: %w", err)
	}
	if err := SetupBuildReconciler(mgr); err != nil {
		return err
	}
	return mgr.Start(ctx)
}
