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

var ErrNoBuildCRD = errors.New("the ImageBuild CRD is not installed in the cluster")

// 直接访问 API Server 而不依赖 informer，兼容未安装 ImageBuild CRD 的集群。
type BuildClient struct {
	Client    client.Client
	Reader    client.Reader
	Clientset kubernetes.Interface
}

// 须先检权再建命名空间：无权限时不可预建 opengent-builds，否则后续 Helm 以 builds.enabled=true 升级会因缺少归属标签失败。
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

func (b *BuildClient) Logs(ctx context.Context, buildID, container string, follow bool) (io.ReadCloser, error) {
	name, err := BuildName(buildID)
	if err != nil {
		return nil, err
	}
	return b.Clientset.CoreV1().Pods(BuildNamespace).GetLogs(name, &corev1.PodLogOptions{Container: container, Follow: follow}).Stream(ctx)
}

// 显式删除构建 Secret，防止 ImageBuild 写入失败时残留无属主 Secret。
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

func (b *BuildClient) RuntimeClass(ctx context.Context, handler string) (string, error) {
	return RuntimeClassFor(ctx, b.Reader, handler)
}
