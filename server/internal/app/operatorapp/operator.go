package operatorapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/operator"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	"github.com/opengent7/opengent/server/internal/tunnel"
	"github.com/opengent7/opengent/server/internal/version"
)

func RunOperator(ctx context.Context, opts config.OperatorEntrypoint, logger *slog.Logger) error {
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("load kubeconfig: %w", err)
	}
	return RunOperatorWithConfig(ctx, cfg, opts, logger)
}

func RunOperatorWithConfig(ctx context.Context, cfg *rest.Config, opts config.OperatorEntrypoint, logger *slog.Logger) error {
	ctrl.SetLogger(logr.FromSlogHandler(logger.Handler()))
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	managed := labels.SelectorFromSet(labels.Set{k8s.LabelManagedBy: k8s.ManagedBy})
	byObject := map[client.Object]cache.ByObject{
		&corev1.Pod{}: {Label: managed},
	}
	if !opts.TunnelOnly {
		byObject[&appsv1.StatefulSet{}] = cache.ByObject{Label: managed}
		byObject[&corev1.PersistentVolumeClaim{}] = cache.ByObject{Label: managed}
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                        scheme,
		LeaderElection:                opts.LeaderElection,
		LeaderElectionID:              k8s.OperatorLease,
		LeaderElectionNamespace:       opts.Namespace,
		LeaderElectionReleaseOnCancel: true,
		HealthProbeBindAddress:        opts.HealthAddr,
		Metrics:                       metricsserver.Options{BindAddress: opts.MetricsAddr},
		Cache: cache.Options{
			ByObject:         byObject,
			DefaultTransform: cache.TransformStripManagedFields(),
		},
		Client:     client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		Controller: ctrlconfig.Controller{SkipNameValidation: &skipControllerNameValidation},
	})
	if err != nil {
		return fmt.Errorf("create manager: %w", err)
	}
	if !opts.TunnelOnly {
		if err := (&k8s.Reconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ScheduleTimeout: opts.ScheduleTimeout}).SetupWithManager(mgr); err != nil {
			return err
		}
		if opts.Builds == config.OperatorBuildsOff {
			logger.Info("custom image builds are disabled on this cluster (builds.enabled=false)")
		} else if err := mgr.Add(&k8s.BuildController{
			Config: cfg, Scheme: scheme, Logger: logger.With("component", "image-build-reconciler"),
			Required: opts.Builds == config.OperatorBuildsOn,
		}); err != nil {
			return err
		}
	}
	egress := operator.NewEgress(mgr.GetClient(), opts.Namespace, logger.With("component", "egress-policy"))
	if err := egress.SetupWithManager(mgr); err != nil {
		return err
	}
	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("ping", healthz.Ping); err != nil {
		return err
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return err
	}
	info := &operator.ClusterInfo{
		Reader: mgr.GetAPIReader(), ClusterName: opts.ClusterName, AgentVersion: version.Version,
		Logger: logger.With("component", "cluster-info"),
		ServerVersion: func() (string, error) {
			v, err := disc.ServerVersion()
			if err != nil {
				return "", err
			}
			return v.GitVersion, nil
		},
	}
	if err := mgr.Add(&operatorTunnel{mgr: mgr, opts: opts, info: info, egress: egress, clientset: clientset, logger: logger}); err != nil {
		return err
	}
	logger.Info("operator starting", "namespace", opts.Namespace, "leader_election", opts.LeaderElection, "tunnel_only", opts.TunnelOnly,
		"builds", buildsMode(opts.Builds))
	return mgr.Start(ctx)
}

func buildsMode(b config.OperatorBuilds) string {
	if b == config.OperatorBuildsAuto {
		return "auto"
	}
	return string(b)
}

var skipControllerNameValidation = true

type operatorTunnel struct {
	mgr       ctrl.Manager
	opts      config.OperatorEntrypoint
	info      *operator.ClusterInfo
	egress    *operator.Egress
	clientset kubernetes.Interface
	logger    *slog.Logger
}

func (t *operatorTunnel) Start(ctx context.Context) error {
	if !t.mgr.GetCache().WaitForCacheSync(ctx) {
		return errors.New("cache did not sync")
	}
	store := operator.NewSecretStore(t.mgr.GetClient(), t.opts.Namespace, t.opts.IdentitySecret)
	id, err := t.identity(ctx, store)
	if err != nil {
		return err
	}
	logger := t.logger.With("node_id", id.NodeID)
	agent := operator.New(
		k8s.NewCluster(t.mgr.GetClient()).WithAPIReader(t.mgr.GetAPIReader()).WithTunnelOnly(t.opts.TunnelOnly).WithLogger(logger),
		t.info.NodeInfo, logger,
	)
	agent.SetScheduleTimeout(t.opts.ScheduleTimeout)
	agent.SetL1UserNamespaces(t.opts.L1UserNamespaces)
	if err := agent.SetResultStore(ctx, operator.NewConfigMapResultStore(
		t.mgr.GetClient(), t.mgr.GetAPIReader(), t.opts.Namespace, operator.DefaultResultStoreConfigMap,
	).WithLeaderContext(ctx)); err != nil {
		return fmt.Errorf("load operator pending results: %w", err)
	}
	if err := agent.SetMigrationLeaseStore(ctx, operator.NewConfigMapMigrationLeaseWALStore(
		t.mgr.GetClient(), t.mgr.GetAPIReader(), t.opts.Namespace, operator.DefaultMigrationLeaseConfigMap,
	).WithLeaderContext(ctx)); err != nil {
		return fmt.Errorf("load operator migration leases: %w", err)
	}
	agent.SetMigrationHandlers(operator.NewK8sStorageSealProber(t.mgr.GetAPIReader(), t.clientset), nil)
	proxyIP := func(ctx context.Context) string { return t.egress.ProxyIP(ctx, t.mgr.GetAPIReader()) }
	agent.SetEgress(t.egress.SetPolicy, proxyIP)
	if t.opts.Builds != config.OperatorBuildsOff {
		agent.SetBuilds(operator.BuildOptions{
			Cluster:   &k8s.BuildClient{Client: t.mgr.GetClient(), Reader: t.mgr.GetAPIReader(), Clientset: t.clientset},
			StepImage: t.opts.Image, BuildKitImage: t.opts.BuildKitImage, TrivyImage: t.opts.TrivyImage, ScanJavaDB: t.opts.BuildJavaDB,
			BaseCacheClaim: t.opts.BuildBaseCacheClaim, TrivyCacheClaim: t.opts.BuildTrivyCacheClaim,
			Egress: t.egress, EgressProxy: proxyIP,
		})
		agent.CleanupOrphanBuilds(ctx)
	}
	tun := tunnel.NewAgent(tunnel.AgentConfig{
		Address: id.HubAddr, ServerName: id.ServerName, CA: id.CA, Certs: store,
		Node: agent.NodeInfo, NodeRefresh: tunnel.DefaultNodeRefresh, Reconcile: agent.Reconcile, ReconcileGuard: agent.ReconcileGuard(), Heartbeat: agent.Heartbeat,
		Handler: agent, Dial: agent.Dial, OnConnected: agent.OnConnected, Logger: logger,
	})
	agent.SetSender(tun)
	blocks := &operator.EgressBlocks{Client: t.clientset, Namespace: t.opts.Namespace, Send: tun.Send, Logger: logger.With("component", "egress-blocks")}
	go blocks.Run(ctx)
	logger.Info("operator tunnel started", "target_id", id.TargetID, "hub", id.HubAddr)
	err = tun.Run(ctx)
	agent.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (t *operatorTunnel) identity(ctx context.Context, store *operator.SecretStore) (*operator.Identity, error) {
	id, err := store.Load(ctx)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, operator.ErrNoIdentity) {
		return nil, err
	}
	o := t.opts
	if o.EnrollAddr == "" || o.HubAddr == "" || o.ServerName == "" || o.CAFingerprint == "" {
		return nil, errors.New("not registered yet: enroll address, hub address, server name and CA fingerprint are required")
	}
	raw, err := os.ReadFile(o.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("read registration token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, errors.New("registration token is empty")
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	e, err := tunnel.Enroll(rctx, o.EnrollAddr, o.ServerName, o.CAFingerprint, token, t.info.NodeInfo(rctx))
	if err != nil {
		return nil, err
	}
	id = &operator.Identity{NodeID: e.NodeID, TargetID: e.TargetID, HubAddr: o.HubAddr, ServerName: o.ServerName, CA: e.CA}
	if err := store.Save(ctx, *id, e.Cert); err != nil {
		return nil, fmt.Errorf("registered as %s but could not save the identity (generate a new registration token): %w", e.NodeID, err)
	}
	t.logger.Info("operator registered", "node_id", e.NodeID, "target_id", e.TargetID)
	return id, nil
}
