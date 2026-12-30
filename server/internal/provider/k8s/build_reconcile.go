package k8s

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

type BuildReconciler struct {
	Client client.Client
	Reader client.Reader
	Now    func() time.Time
}

// external: ImageBuildsInstalled runs against both trusted in-cluster configs (ctrl.GetConfig(), targeting ClusterIP/loopback like ctrl.NewManager)
// and untrusted BYOC configs parsed via ParseWithOptions; ephemeralHTTPClient preserves caller Dial/Proxy/noRedirectRoundTripper
// while enforcing CheckRedirect against 3xx redirects and closing uncached connections on return.
func ImageBuildsInstalled(cfg *rest.Config) (bool, error) {
	hc, cleanup, err := ephemeralHTTPClient(cfg)
	if err != nil {
		return false, err
	}
	defer cleanup()
	dc, err := discovery.NewDiscoveryClientForConfigAndClient(cfg, hc)
	if err != nil {
		return false, err
	}
	return imageBuildsInstalled(context.Background(), dc)
}

func imageBuildsInstalled(ctx context.Context, dc *discovery.DiscoveryClient) (bool, error) {
	res, err := dc.ServerResourcesForGroupVersionWithContext(ctx, v1alpha1.GroupVersion.String())
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("discover %s: %w", v1alpha1.GroupVersion, err)
	}
	for _, r := range res.APIResources {
		if r.Name == "imagebuilds" {
			return true, nil
		}
	}
	return false, nil
}

func SetupBuildReconciler(mgr ctrl.Manager) error {
	r := &BuildReconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader()}
	return ctrl.NewControllerManagedBy(mgr).
		Named("imagebuild").
		For(&v1alpha1.ImageBuild{}).
		Owns(&corev1.Pod{}).
		Complete(r)
}

func (r *BuildReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *BuildReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ib := &v1alpha1.ImageBuild{}
	if err := r.Client.Get(ctx, req.NamespacedName, ib); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if !ib.DeletionTimestamp.IsZero() {
		return reconcile.Result{}, nil
	}
	now := r.now()
	if buildFinishedLongAgo(ib, now) {
		err := r.Client.Delete(ctx, ib, client.PropagationPolicy(metav1.DeletePropagationBackground))
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	if domain.BuildFinished(ib.Status.Phase) {
		return reconcile.Result{RequeueAfter: buildRetention}, nil
	}
	pod, err := r.pod(ctx, ib)
	if err != nil {
		return reconcile.Result{}, err
	}
	podUID := ib.Status.PodUID
	if pod == nil {
		if podUID != "" {
			return reconcile.Result{}, r.setStatus(ctx, ib, buildFailed(domain.BuildErrFailed, "the build pod was deleted"), podUID, now)
		}
		rendered, err := RenderBuildPod(ib)
		if err != nil {
			return reconcile.Result{}, r.setStatus(ctx, ib, buildFailed(domain.BuildErrPrepareFailed, "invalid build: %v", err), "", now)
		}
		pod, err = r.createPod(ctx, ib, rendered)
		switch {
		case apierrors.IsForbidden(err):
			return reconcile.Result{}, r.setStatus(ctx, ib, buildFailed(domain.BuildErrPrepareFailed,
				"the cluster does not allow creating build pods (%s); see ops-image-build.md", truncateText(err.Error(), 300)), "", now)
		case apierrors.IsInvalid(err):
			return reconcile.Result{}, r.setStatus(ctx, ib, buildFailed(domain.BuildErrPrepareFailed,
				"the build pod was rejected: %s", truncateText(err.Error(), 300)), "", now)
		case err != nil:
			return reconcile.Result{}, err
		}
		podUID = string(pod.UID)
	}
	obs := ObserveBuild(ib, pod, now)
	if obs.DeletePod {
		if err := r.Client.Delete(ctx, pod, client.GracePeriodSeconds(5)); err != nil && !apierrors.IsNotFound(err) {
			return reconcile.Result{}, fmt.Errorf("delete build pod %s: %w", pod.Name, err)
		}
	}
	if err := r.setStatus(ctx, ib, obs, podUID, now); err != nil {
		return reconcile.Result{}, err
	}
	if obs.Finished() {
		return reconcile.Result{RequeueAfter: buildRetention}, nil
	}
	return reconcile.Result{RequeueAfter: obs.Requeue}, nil
}

func (r *BuildReconciler) pod(ctx context.Context, ib *v1alpha1.ImageBuild) (*corev1.Pod, error) {
	name, err := BuildName(ib.Spec.BuildID)
	if err != nil {
		return nil, err
	}
	key := client.ObjectKey{Namespace: ib.Namespace, Name: name}
	pod := &corev1.Pod{}
	err = r.Client.Get(ctx, key, pod)
	if apierrors.IsNotFound(err) && ib.Status.PodUID != "" && r.Reader != nil {
		err = r.Reader.Get(ctx, key, pod)
	}
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, err
	case ib.Status.PodUID != "" && string(pod.UID) != ib.Status.PodUID:
		return nil, nil
	}
	return pod, nil
}

func (r *BuildReconciler) createPod(ctx context.Context, ib *v1alpha1.ImageBuild, pod *corev1.Pod) (*corev1.Pod, error) {
	if err := EnsureBuildNamespace(ctx, r.Client); err != nil {
		return nil, err
	}
	if err := Apply(ctx, r.Client, RenderBuildNetworkPolicy()); err != nil {
		return nil, fmt.Errorf("apply build network policy: %w", err)
	}
	gvk := v1alpha1.GroupVersion.WithKind("ImageBuild")
	pod.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind, Name: ib.Name, UID: ib.UID,
		Controller: ptr(true), BlockOwnerDeletion: ptr(true),
	}}
	err := r.Client.Create(ctx, pod)
	if apierrors.IsAlreadyExists(err) {
		existing := &corev1.Pod{}
		reader := r.Reader
		if reader == nil {
			reader = r.Client
		}
		if err := reader.Get(ctx, client.ObjectKeyFromObject(pod), existing); err != nil {
			return nil, err
		}
		return existing, nil
	}
	if err != nil {
		return nil, err
	}
	return pod, nil
}

func (r *BuildReconciler) setStatus(ctx context.Context, ib *v1alpha1.ImageBuild, o BuildObservation, podUID string, now time.Time) error {
	next := ib.Status.DeepCopy()
	next.Phase, next.Code, next.Message, next.PodUID = o.Phase, o.Code, o.Message, podUID
	if o.Finished() && next.FinishedAt == nil {
		t := metav1.NewTime(now)
		next.FinishedAt = &t
	}
	if next.Phase == ib.Status.Phase && next.Code == ib.Status.Code && next.Message == ib.Status.Message &&
		next.PodUID == ib.Status.PodUID && (next.FinishedAt == nil) == (ib.Status.FinishedAt == nil) && ib.Status.Phase != "" {
		return nil
	}
	ib.Status = *next
	if err := r.Client.Status().Update(ctx, ib); err != nil {
		if apierrors.IsConflict(err) {
			return nil
		}
		return fmt.Errorf("update status of %s: %w", ib.Name, err)
	}
	return nil
}

var _ reconcile.Reconciler = (*BuildReconciler)(nil)

func EnsureBuildNamespace(ctx context.Context, c client.Client) error {
	if err := c.Create(ctx, RenderBuildNamespace()); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create namespace %s: %w", BuildNamespace, err)
	}
	return nil
}
