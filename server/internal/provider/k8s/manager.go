package k8s

import (
	"context"
	"errors"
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
// 共用 Reconciler；直到 ctx 取消。leaderNamespace 为空时使用 SystemNamespace。
func RunPlatformReconciler(ctx context.Context, cfg *rest.Config, leaderNamespace string, logger *slog.Logger) error {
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
	// 自定义镜像构建（CI7a）：集群安装了 ImageBuild CRD 时调和构建 Pod。
	builds, err := ImageBuildsInstalled(cfg)
	if err != nil {
		return err
	}
	byObject := map[client.Object]cache.ByObject{
		&corev1.Pod{}:         {Label: managed},
		&appsv1.StatefulSet{}: {Label: managed},
	}
	if builds {
		obj, opts := BuildCacheOptions()
		byObject[obj] = opts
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
	if err := (&Reconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return err
	}
	if builds {
		if err := SetupBuildReconciler(mgr); err != nil {
			return err
		}
		return mgr.Start(ctx)
	}
	logger.Debug("ImageBuild CRD not installed; image builds are not reconciled on this cluster")
	// 之后安装了 CRD 时返回 ErrBuildCRDInstalled，K8sAPIRunner 随即重新启动调和并注册构建调和器。
	wctx := WatchForBuildCRD(ctx, cfg, BuildCRDPollInterval)
	err = mgr.Start(wctx)
	if errors.Is(context.Cause(wctx), ErrBuildCRDInstalled) {
		return ErrBuildCRDInstalled
	}
	return err
}

// BuildCRDPollInterval 是没有 ImageBuild CRD 的集群上检查它是否已安装的间隔。
const BuildCRDPollInterval = 2 * time.Minute

// ErrBuildCRDInstalled 表示启动后集群安装了 ImageBuild CRD：调用方重新启动 manager 以缓存与调和 ImageBuild。
var ErrBuildCRDInstalled = errors.New("the ImageBuild CRD was installed; restarting to reconcile image builds")

// WatchForBuildCRD 返回一个在集群安装 ImageBuild CRD 后以 ErrBuildCRDInstalled 取消的 ctx（每 interval 经发现接口检查）。
func WatchForBuildCRD(ctx context.Context, cfg *rest.Config, interval time.Duration) context.Context {
	wctx, cancel := context.WithCancelCause(ctx)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-t.C:
				if ok, err := ImageBuildsInstalled(cfg); err == nil && ok {
					cancel(ErrBuildCRDInstalled)
					return
				}
			}
		}
	}()
	return wctx
}
