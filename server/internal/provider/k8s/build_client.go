package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// ErrNoBuildCRD 表示集群没有安装 ImageBuild CRD（Operator Chart 升级不会安装新 CRD，需要手动执行 crds/ 或重新执行模式 B
// 的 RBAC 清单）。
var ErrNoBuildCRD = errors.New("the ImageBuild CRD is not installed in the cluster")

// BuildClient 是集群内隧道组件对构建对象的操作（两种模式相同）：写入 ImageBuild 与构建 Secret、读取状态与 Pod 日志、
// 结束后删除。读取直接访问 API Server，不依赖 informer（集群可能没有安装 CRD）。
type BuildClient struct {
	Client    client.Client
	Reader    client.Reader
	Clientset kubernetes.Interface
}

// Start 确保构建命名空间、应用 ImageBuild（幂等），再写入构建 Secret（属主为 ImageBuild，删除 ImageBuild 时级联删除）。
// 先核对构建命名空间中的权限（有 Clientset 时）：没有时返回 ErrBuildsNotEnabled，并且不创建构建命名空间——Chart 以
// builds.enabled=true 升级时会创建它，预先存在的、没有 Helm 归属标签的命名空间会让升级失败。
func (b *BuildClient) Start(ctx context.Context, ib *v1alpha1.ImageBuild, in BuildInputs) error {
	if b.Clientset != nil {
		missing, err := missingBuildAccess(ctx, b.Clientset.AuthorizationV1().SelfSubjectAccessReviews(), tunnelBuildAccess)
		if err != nil {
			return err
		}
		if missing != "" {
			return fmt.Errorf("%w (%s): %s", ErrBuildsNotEnabled, missing, BuildsEnableHint)
		}
	}
	if err := EnsureBuildNamespace(ctx, b.Client); err != nil {
		return err
	}
	if err := Apply(ctx, b.Client, ib); err != nil {
		if meta.IsNoMatchError(err) {
			return ErrNoBuildCRD
		}
		return fmt.Errorf("apply image build %s: %w", ib.Name, err)
	}
	sec, err := RenderBuildSecret(ib, in)
	if err != nil {
		return err
	}
	f := false
	sec.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: v1alpha1.GroupVersion.String(), Kind: "ImageBuild", Name: ib.Name, UID: ib.UID, BlockOwnerDeletion: &f,
	}}
	if err := Apply(ctx, b.Client, sec); err != nil {
		return fmt.Errorf("apply build secret: %w", err)
	}
	return nil
}

// Get 读取 ImageBuild；不存在时返回 nil。
func (b *BuildClient) Get(ctx context.Context, buildID string) (*v1alpha1.ImageBuild, error) {
	name, err := BuildName(buildID)
	if err != nil {
		return nil, err
	}
	ib := &v1alpha1.ImageBuild{}
	if err := b.Reader.Get(ctx, client.ObjectKey{Namespace: BuildNamespace, Name: name}, ib); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return ib, nil
}

// Pod 读取构建 Pod；不存在时返回 nil。
func (b *BuildClient) Pod(ctx context.Context, buildID string) (*corev1.Pod, error) {
	name, err := BuildName(buildID)
	if err != nil {
		return nil, err
	}
	pod := &corev1.Pod{}
	if err := b.Reader.Get(ctx, client.ObjectKey{Namespace: BuildNamespace, Name: name}, pod); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return pod, nil
}

// Logs 从头读取构建 Pod 中一个容器的日志：follow 为真时跟随（容器结束或连接断开时返回 EOF），否则返回当前的全部输出。
func (b *BuildClient) Logs(ctx context.Context, buildID, container string, follow bool) (io.ReadCloser, error) {
	name, err := BuildName(buildID)
	if err != nil {
		return nil, err
	}
	return b.Clientset.CoreV1().Pods(BuildNamespace).GetLogs(name, &corev1.PodLogOptions{Container: container, Follow: follow}).Stream(ctx)
}

// Delete 删除 ImageBuild（级联删除 Pod 与 Secret）并直接删除构建 Secret（ImageBuild 写入失败时 Secret 可能没有属主）。幂等。
func (b *BuildClient) Delete(ctx context.Context, buildID string) error {
	name, err := BuildName(buildID)
	if err != nil {
		return err
	}
	ib := &v1alpha1.ImageBuild{ObjectMeta: metav1.ObjectMeta{Namespace: BuildNamespace, Name: name}}
	if err := b.Client.Delete(ctx, ib, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil &&
		!apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
		return fmt.Errorf("delete image build %s: %w", name, err)
	}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: BuildNamespace, Name: name + "-input"}}
	if err := b.Client.Delete(ctx, sec); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete build secret %s: %w", sec.Name, err)
	}
	return nil
}

// List 返回集群中的全部构建 ID（隧道组件启动时清理上次遗留的构建）。没有 CRD 时返回空。
func (b *BuildClient) List(ctx context.Context) ([]string, error) {
	list := &v1alpha1.ImageBuildList{}
	if err := b.Reader.List(ctx, list, client.InNamespace(BuildNamespace)); err != nil {
		if meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list image builds: %w", err)
	}
	out := make([]string, 0, len(list.Items))
	for _, ib := range list.Items {
		out = append(out, ib.Spec.BuildID)
	}
	return out, nil
}

// RuntimeClass 把沙箱运行时映射为 RuntimeClass（与实例相同）。
func (b *BuildClient) RuntimeClass(ctx context.Context, handler string) (string, error) {
	return RuntimeClassFor(ctx, b.Reader, handler)
}
