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
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// BuildReconciler 把 ImageBuild 调和为构建 Pod 并回写阶段（CI7a）。与 Reconciler 一样由 Operator（模式 A）与控制面（模式 B）
// 共用，只依赖 client.Client。Pod 只创建一次（status.podUID）：Pod 消失后不重建，避免重复执行构建；结束后 Pod 保留到
// 隧道组件读完日志并删除 ImageBuild（属主引用级联删除 Pod 与构建 Secret）。
type BuildReconciler struct {
	Client client.Client
	// Reader 直接读取 API Server，用于核对缓存中还没有出现的 Pod；为空时用 Client。
	Reader client.Reader
	// Now 返回当前时间（测试注入）；为空时用 time.Now。
	Now func() time.Time
}

// ImageBuildsInstalled 报告集群是否安装了 ImageBuild CRD（经发现接口）。Operator Chart 升级不会安装新 CRD，模式 B 的 RBAC
// 清单也可能尚未重新执行：没有 CRD 时不能把 ImageBuild 放进 manager 的缓存设置（创建缓存时会解析它的 REST 映射而失败），
// 也不注册构建调和器，实例调和不受影响。
func ImageBuildsInstalled(cfg *rest.Config) (bool, error) {
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return false, err
	}
	res, err := dc.ServerResourcesForGroupVersion(v1alpha1.GroupVersion.String())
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

// BuildCacheOptions 是构建调和需要的缓存设置：ImageBuild 只在构建命名空间中（RBAC 只授予该命名空间的权限）。
func BuildCacheOptions() (client.Object, cache.ByObject) {
	return &v1alpha1.ImageBuild{}, cache.ByObject{Namespaces: map[string]cache.Config{BuildNamespace: {}}}
}

// SetupBuildReconciler 注册构建调和器（调用方先以 ImageBuildsInstalled 确认集群安装了 CRD）。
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

// Reconcile 创建构建 Pod、观察它的状态并回写阶段；超时或不能启动时删除 Pod；结束超过保留时间的 ImageBuild 被删除。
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
		// 隧道组件没有回收（中断或重启）：删除后属主引用级联删除 Pod 与 Secret。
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

// pod 返回构建 Pod；缓存中没有而 status 记录了 Pod 时向 API Server 核对（刚创建的 Pod 可能还没有进入缓存）。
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
		return nil, nil // 同名的另一个 Pod：原 Pod 已被删除
	}
	return pod, nil
}

// createPod 先确保构建命名空间与 NetworkPolicy，再创建 Pod（属主为 ImageBuild）。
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
			return nil // 已有更新的版本，随后的事件会再次调和
		}
		return fmt.Errorf("update status of %s: %w", ib.Name, err)
	}
	return nil
}

var _ reconcile.Reconciler = (*BuildReconciler)(nil)

// EnsureBuildNamespace 在构建命名空间不存在时创建它。已存在时不改动：Operator Chart（builds.enabled）创建的命名空间带 Helm
// 的归属标签，覆盖它们会让之后的 helm upgrade 失败。
func EnsureBuildNamespace(ctx context.Context, c client.Client) error {
	if err := c.Create(ctx, RenderBuildNamespace()); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create namespace %s: %w", BuildNamespace, err)
	}
	return nil
}
