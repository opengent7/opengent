package k8s

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// applyRecorder 记录 Cluster.Ensure 以 server-side apply 写入的对象种类；forbid 中的种类返回 403（模拟 RBAC 拒绝）。
type applyRecorder struct {
	kinds  []string
	forbid map[string]bool
}

func (r *applyRecorder) client(t *testing.T) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Apply: func(_ context.Context, _ client.WithWatch, obj runtime.ApplyConfiguration, _ ...client.ApplyOption) error {
			u, ok := obj.(interface {
				GetKind() string
				GetName() string
			})
			if !ok {
				t.Fatalf("unexpected apply configuration %T", obj)
			}
			if r.forbid[u.GetKind()] {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, u.GetName(),
					errors.New(`User "system:serviceaccount:opengent-system:opengent-tunnel" cannot patch resource "secrets"`))
			}
			r.kinds = append(r.kinds, u.GetKind())
			return nil
		},
	}).Build()
}

func ensureSpec(arch string, registry bool) EnsureSpec {
	s := EnsureSpec{
		AttemptID: "op_1.1", InstanceID: instance, TenantID: tenant, ProjectID: project, Image: "registry.example.com/t/img@sha256:abc",
		Resources: v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30}, Arch: arch,
	}
	if registry {
		s.Registry = &RegistryCredential{Server: "registry.example.com", Username: "robot", Password: "pw"}
	}
	return s
}

// TestEnsureSelectsTheImageArchitecture：使用按单一架构构建的自定义镜像时，AgentInstance 带 kubernetes.io/arch 选择器，
// 共用的渲染把它写入 Pod（模式 A / B 相同）；标准镜像不限制架构。
func TestEnsureSelectsTheImageArchitecture(t *testing.T) {
	ctx := context.Background()
	rec := &applyRecorder{}
	ai, err := NewCluster(rec.client(t)).Ensure(ctx, ensureSpec("arm64", true))
	if err != nil {
		t.Fatal(err)
	}
	if got := ai.Spec.NodeSelector; len(got) != 1 || got[LabelArch] != "arm64" || LabelArch != "kubernetes.io/arch" {
		t.Fatalf("node selector = %v", got)
	}
	if ai.Spec.ImagePullSecret != RegistrySecretName {
		t.Fatalf("image pull secret = %q", ai.Spec.ImagePullSecret)
	}
	if want := []string{"Namespace", "Secret", "AgentInstance"}; len(rec.kinds) != 3 || rec.kinds[0] != want[0] || rec.kinds[1] != want[1] || rec.kinds[2] != want[2] {
		t.Fatalf("applied %v, want %v", rec.kinds, want)
	}
	res, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	pod := res.StatefulSet.Spec.Template.Spec
	if pod.NodeSelector[LabelArch] != "arm64" || len(pod.ImagePullSecrets) != 1 || pod.ImagePullSecrets[0].Name != RegistrySecretName {
		t.Fatalf("pod: nodeSelector %v, imagePullSecrets %v", pod.NodeSelector, pod.ImagePullSecrets)
	}

	ai, err = NewCluster((&applyRecorder{}).client(t)).Ensure(ctx, ensureSpec("", false))
	if err != nil {
		t.Fatal(err)
	}
	res, err = RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	if ai.Spec.NodeSelector != nil || res.StatefulSet.Spec.Template.Spec.NodeSelector != nil || ai.Spec.ImagePullSecret != "" {
		t.Fatalf("standard image: nodeSelector %v, pull secret %q", res.StatefulSet.Spec.Template.Spec.NodeSelector, ai.Spec.ImagePullSecret)
	}
}

// TestEnsureReportsAForbiddenRegistrySecret：集群内组件不能写入 og-registry（RBAC 清单未更新）时返回可判定的错误，且不写入
// AgentInstance（Pod 不会以缺失的拉取凭据反复拉取失败）。
func TestEnsureReportsAForbiddenRegistrySecret(t *testing.T) {
	rec := &applyRecorder{forbid: map[string]bool{"Secret": true}}
	_, err := NewCluster(rec.client(t)).Ensure(context.Background(), ensureSpec("amd64", true))
	if !errors.Is(err, ErrRegistrySecretForbidden) {
		t.Fatalf("err = %v, want ErrRegistrySecretForbidden", err)
	}
	for _, k := range rec.kinds {
		if k == "AgentInstance" {
			t.Fatal("the agent instance must not be applied without its pull secret")
		}
	}
	// 其他错误不归为权限问题。
	if errors.Is(errors.New("apply registry secret: timeout"), ErrRegistrySecretForbidden) {
		t.Fatal("unexpected match")
	}
}
