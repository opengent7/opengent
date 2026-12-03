package k8s

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// PlatformReconcilerLease 是控制面调和模式 B 集群时选主用的 Lease（位于集群的 SystemNamespace）：多个控制面副本只有一个
// 调和同一个集群。
const PlatformReconcilerLease = "opengent-platform-reconciler"

// RunPlatformReconciler 在控制面以 API 直连调和一个模式 B 集群中的 AgentInstance（需求文档 §8.3.1；M2 B2），与 Operator
// 共用 Reconciler；直到 ctx 取消。leaderNamespace 为空时使用 SystemNamespace；scheduleTimeout 为 0 时使用 DefaultScheduleTimeout。
func RunPlatformReconciler(ctx context.Context, cfg *rest.Config, leaderNamespace string, scheduleTimeout time.Duration, logger *slog.Logger) error {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return err
	}
	if leaderNamespace == "" {
		leaderNamespace = SystemNamespace
	}
	managed := labels.SelectorFromSet(labels.Set{LabelManagedBy: ManagedBy})
	byObject := map[client.Object]cache.ByObject{
		&corev1.Pod{}:         {Label: managed},
		&appsv1.StatefulSet{}: {Label: managed},
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                        scheme,
		Logger:                        logr.FromSlogHandler(logger.Handler()),
		LeaderElection:                true,
		LeaderElectionID:              PlatformReconcilerLease,
		LeaderElectionNamespace:       leaderNamespace,
		LeaderElectionReleaseOnCancel: true,
		HealthProbeBindAddress:        "0",
		Metrics:                       metricsserver.Options{BindAddress: "0"},
		Cache:                         cache.Options{ByObject: byObject},
		Client:                        client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		// 同一进程中为多个集群各运行一个 manager：控制器名称不需要全局唯一。
		Controller: ctrlconfig.Controller{SkipNameValidation: ptr(true)},
	})
	if err != nil {
		return fmt.Errorf("create manager: %w", err)
	}
	if err := (&Reconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ScheduleTimeout: scheduleTimeout}).SetupWithManager(mgr); err != nil {
		return err
	}
	// 自定义镜像构建（CI7a）：可选，独立的缓存与控制器；集群没有 CRD、构建命名空间或权限时不监视 ImageBuild，具备后
	// 自动开始，失败只重试它自己（见 BuildController）。
	if err := mgr.Add(&BuildController{Config: cfg, Scheme: scheme, Logger: logger.With("component", "image-build-reconciler")}); err != nil {
		return err
	}
	return mgr.Start(ctx)
}
