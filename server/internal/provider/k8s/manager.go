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

const PlatformReconcilerLease = "opengent-platform-reconciler"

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
		&corev1.Pod{}:                   {Label: managed},
		&corev1.PersistentVolumeClaim{}: {Label: managed},
		&appsv1.StatefulSet{}:           {Label: managed},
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
		Cache: cache.Options{
			ByObject:         byObject,
			DefaultTransform: cache.TransformStripManagedFields(),
		},
		Client:     client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
		Controller: ctrlconfig.Controller{SkipNameValidation: ptr(true)},
	})
	if err != nil {
		return fmt.Errorf("create manager: %w", err)
	}
	if err := (&Reconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ScheduleTimeout: scheduleTimeout}).SetupWithManager(mgr); err != nil {
		return err
	}
	if err := mgr.Add(&BuildController{Config: cfg, Scheme: scheme, Logger: logger.With("component", "image-build-reconciler")}); err != nil {
		return err
	}
	return mgr.Start(ctx)
}
