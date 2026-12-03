package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

// bootstrapToken 是测试用的一次性引导令牌；它不能出现在 AgentInstance 中。
const bootstrapToken = "ogit_bootstrap-token-must-stay-in-the-secret" //nolint:gosec // test fixture, not a credential

func bootstrapEnv() map[string]string {
	return map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken}
}

// fakeCluster 是支持 server-side apply 与状态子资源的 fake 客户端；forbidSecrets 时写入 Secret 返回 403（模拟模式 B 隧道组件的
// RBAC）。
func fakeCluster(t *testing.T, forbidSecrets bool, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	// fake 客户端不能对 NetworkPolicy 做 server-side apply（与 fakeBuildClient 相同的处理）：改为创建。
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&v1alpha1.AgentInstance{}).
		WithInterceptorFuncs(interceptor.Funcs{Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "NetworkPolicy" {
				np := &networkingv1.NetworkPolicy{}
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.UnstructuredContent(), np); err != nil {
					return err
				}
				if err := c.Create(ctx, np); err != nil && !apierrors.IsAlreadyExists(err) {
					return err
				}
				return nil
			}
			return c.Apply(ctx, obj, opts...)
		}}).Build()
	if forbidSecrets {
		return withoutSecrets(c)
	}
	return c
}

// withoutSecrets 以另一身份访问同一个 fake 集群：写入 Secret 返回 403（模式 B 隧道组件的 RBAC）。
func withoutSecrets(c client.WithWatch) client.Client {
	return interceptor.NewClient(c, interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if sec, ok := obj.(*corev1.Secret); ok {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, sec.Name, errors.New("forbidden"))
			}
			return c.Create(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if sec, ok := obj.(*corev1.Secret); ok {
				probe := &corev1.Secret{}
				if err := c.Get(ctx, client.ObjectKeyFromObject(sec), probe); apierrors.IsNotFound(err) {
					return err
				}
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, sec.Name, errors.New("forbidden"))
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
		Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			if u, ok := obj.(interface {
				GetKind() string
				GetName() string
			}); ok && u.GetKind() == "Secret" {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, u.GetName(), errors.New("forbidden"))
			}
			return c.Apply(ctx, obj, opts...)
		},
	})
}

func getInstance(t *testing.T, c client.Client) *v1alpha1.AgentInstance {
	t.Helper()
	ns, _ := NamespaceName(tenant, project)
	name, _ := InstanceName(instance)
	ai := &v1alpha1.AgentInstance{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, ai); err != nil {
		t.Fatal(err)
	}
	return ai
}

func getBootstrapSecret(t *testing.T, c client.Client) (*corev1.Secret, error) {
	t.Helper()
	ns, _ := NamespaceName(tenant, project)
	name, _ := BootstrapSecretName(instance)
	sec := &corev1.Secret{}
	return sec, c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, sec)
}

// assertNoToken 序列化整个 AgentInstance（spec、status、metadata 含 managedFields），断言其中没有引导令牌。
func assertNoToken(t *testing.T, ai *v1alpha1.AgentInstance) {
	t.Helper()
	raw, err := json.Marshal(ai)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), bootstrapToken) {
		t.Fatalf("the bootstrap token appears in the agent instance: %s", raw)
	}
	if len(ai.Spec.BootstrapEnv) != 0 {
		t.Fatalf("spec.bootstrapEnv = %v, want empty", ai.Spec.BootstrapEnv)
	}
}

func reconcileInstance(t *testing.T, c client.Client) {
	t.Helper()
	ns, _ := NamespaceName(tenant, project)
	name, _ := InstanceName(instance)
	if _, err := (&Reconciler{Client: c}).Reconcile(context.Background(), reconcile.Request{
		NamespacedName: client.ObjectKey{Namespace: ns, Name: name},
	}); err != nil {
		t.Fatal(err)
	}
}

func assertPodUsesTheSecret(t *testing.T, c client.Client) {
	t.Helper()
	ns, _ := NamespaceName(tenant, project)
	name, _ := InstanceName(instance)
	secret, _ := BootstrapSecretName(instance)
	sts := &appsv1.StatefulSet{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, sts); err != nil {
		t.Fatal(err)
	}
	ef := sts.Spec.Template.Spec.Containers[0].EnvFrom
	if len(ef) != 1 || ef[0].SecretRef == nil || ef[0].SecretRef.Name != secret {
		t.Fatalf("envFrom = %+v, want secret %s", ef, secret)
	}
	if raw, _ := json.Marshal(sts); strings.Contains(string(raw), bootstrapToken) {
		t.Fatal("the bootstrap token appears in the stateful set")
	}
}

func assertOwnedSecretWithToken(t *testing.T, c client.Client) {
	t.Helper()
	sec, err := getBootstrapSecret(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if string(sec.Data["OPENGENT_TUNNEL_TOKEN"]) != bootstrapToken {
		t.Fatalf("secret data keys = %v", keys(sec.Data))
	}
	if o := sec.OwnerReferences; len(o) != 1 || o[0].Kind != "AgentInstance" || o[0].Controller == nil || !*o[0].Controller {
		t.Fatalf("secret owner references = %+v", o)
	}
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestEnsureKeepsTheBootstrapTokenOutOfTheAgentInstance（待确认第 199 项回归）：模式 A 的 Operator 把引导变量写进引导
// Secret，AgentInstance 只带 Secret 名称；调和后 Pod 以 envFrom 引用 Secret，Secret 归 AgentInstance 所有，任何一步都不把
// 令牌写进 AgentInstance。
func TestEnsureKeepsTheBootstrapTokenOutOfTheAgentInstance(t *testing.T) {
	c := fakeCluster(t, false)
	spec := ensureSpec("", false)
	spec.Env = bootstrapEnv()
	returned, err := NewCluster(c).Ensure(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	assertNoToken(t, returned)
	ai := getInstance(t, c)
	assertNoToken(t, ai)
	if want, _ := BootstrapSecretName(instance); ai.Spec.BootstrapSecretName != want {
		t.Fatalf("bootstrapSecretName = %q, want %q", ai.Spec.BootstrapSecretName, want)
	}
	if sec, err := getBootstrapSecret(t, c); err != nil || string(sec.Data["OPENGENT_TUNNEL_TOKEN"]) != bootstrapToken {
		t.Fatalf("bootstrap secret: %v", err)
	}

	reconcileInstance(t, c)
	assertNoToken(t, getInstance(t, c))
	assertPodUsesTheSecret(t, c)
	assertOwnedSecretWithToken(t, c)

	// 下一次启动换新令牌：Secret 更新，AgentInstance 仍不带令牌。
	spec.AttemptID, spec.Env = "op_2.1", map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-2"}
	if _, err := NewCluster(c).Ensure(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if sec, _ := getBootstrapSecret(t, c); string(sec.Data["OPENGENT_TUNNEL_TOKEN"]) != bootstrapToken+"-2" {
		t.Fatal("the bootstrap secret was not updated")
	}
	assertNoToken(t, getInstance(t, c))
}

// TestEnsureWithoutEnvLeavesTheSecretToTheControlPlane：模式 B 的控制面已直接写入 Secret、Ensure 不带引导变量时，隧道组件
// 不写 Secret（它没有这个权限），只在 AgentInstance 中引用它。
func TestEnsureWithoutEnvLeavesTheSecretToTheControlPlane(t *testing.T) {
	c := fakeCluster(t, true)
	if _, err := NewCluster(c).Ensure(context.Background(), ensureSpec("", false)); err != nil {
		t.Fatal(err)
	}
	ai := getInstance(t, c)
	if want, _ := BootstrapSecretName(instance); ai.Spec.BootstrapSecretName != want || len(ai.Spec.BootstrapEnv) != 0 {
		t.Fatalf("spec: %+v", ai.Spec)
	}
	if _, err := getBootstrapSecret(t, c); !apierrors.IsNotFound(err) {
		t.Fatalf("bootstrap secret: %v, want not found", err)
	}
}

// TestEnsureFallsBackToBootstrapEnvWhenSecretsAreForbidden（兼容一个版本）：旧控制面仍把引导变量随 Ensure 下发给模式 B 的
// 新隧道组件时，隧道组件退回旧做法写进 spec.bootstrapEnv；新调和器随即把它移入 Secret 并从 AgentInstance 中清除。
func TestEnsureFallsBackToBootstrapEnvWhenSecretsAreForbidden(t *testing.T) {
	reconciler := fakeCluster(t, false).(client.WithWatch)
	spec := ensureSpec("", false)
	spec.Env = bootstrapEnv()
	ai, err := NewCluster(withoutSecrets(reconciler)).Ensure(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if ai.Spec.BootstrapEnv["OPENGENT_TUNNEL_TOKEN"] != bootstrapToken {
		t.Fatalf("fallback spec: %+v", ai.Spec)
	}
	// 调和器（模式 B 的控制面）有写入 Secret 的权限。
	reconcileInstance(t, reconciler)
	assertNoToken(t, getInstance(t, reconciler))
	assertOwnedSecretWithToken(t, reconciler)
	assertPodUsesTheSecret(t, reconciler)
}

// TestReconcilerMovesLegacyBootstrapEnvIntoTheSecret：旧版本写入的 AgentInstance 带 spec.bootstrapEnv（含令牌）；新调和器把
// 它写进引导 Secret 并从 AgentInstance 中清除，Pod 照常引用 Secret。
func TestReconcilerMovesLegacyBootstrapEnvIntoTheSecret(t *testing.T) {
	ns, _ := NamespaceName(tenant, project)
	name, _ := InstanceName(instance)
	legacy := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, UID: "uid-legacy"},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID: instance, TenantID: tenant, ProjectID: project, Image: "registry.example.com/t/img@sha256:abc",
			Resources: v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
			Running:   true, AttemptID: "op_1.1", BootstrapEnv: bootstrapEnv(),
		},
	}
	c := fakeCluster(t, false, legacy)
	reconcileInstance(t, c)
	ai := getInstance(t, c)
	assertNoToken(t, ai)
	if want, _ := BootstrapSecretName(instance); ai.Spec.BootstrapSecretName != want {
		t.Fatalf("bootstrapSecretName = %q", ai.Spec.BootstrapSecretName)
	}
	assertOwnedSecretWithToken(t, c)
	assertPodUsesTheSecret(t, c)
	// 再次调和走新路径（只补属主引用），不改动 Secret 内容。
	reconcileInstance(t, c)
	assertOwnedSecretWithToken(t, c)
}

// TestReconcilerToleratesAMissingBootstrapSecret：引导 Secret 不存在时调和照常进行（Pod 以配置错误失败并回报）。
func TestReconcilerToleratesAMissingBootstrapSecret(t *testing.T) {
	c := fakeCluster(t, true)
	if _, err := NewCluster(c).Ensure(context.Background(), ensureSpec("", false)); err != nil {
		t.Fatal(err)
	}
	reconcileInstance(t, c)
	assertPodUsesTheSecret(t, c)
}

// TestRenderRejectsAForeignBootstrapSecret：AgentInstance 只能引用自己的引导 Secret，不能借它把同命名空间的其他 Secret 注入实例。
func TestRenderRejectsAForeignBootstrapSecret(t *testing.T) {
	ai := sample()
	ai.Spec.BootstrapSecretName = RegistrySecretName
	if _, err := RenderInstance(ai); err == nil {
		t.Fatal("a foreign bootstrap secret must be rejected")
	}
	ai.Spec.BootstrapSecretName = "" // CRD 早于该字段时被裁剪：使用约定的名字
	out, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := BootstrapSecretName(instance); out.BootstrapSecret != want {
		t.Fatalf("bootstrap secret = %q, want %q", out.BootstrapSecret, want)
	}
}

type recordingNodes struct {
	ensured []provider.EnsureRequest
}

func (r *recordingNodes) Ensure(_ context.Context, req provider.EnsureRequest) error {
	r.ensured = append(r.ensured, req)
	return nil
}
func (r *recordingNodes) Stop(context.Context, provider.StopRequest) error     { return nil }
func (r *recordingNodes) Delete(context.Context, provider.DeleteRequest) error { return nil }
func (r *recordingNodes) Dial(context.Context, provider.Instance, uint32) (net.Conn, error) {
	return nil, errors.New("not implemented")
}
func (r *recordingNodes) Capabilities() provider.Capabilities { return provider.Capabilities{} }

// TestAPIBootstrapWritesTheSecretBeforeEnsure：模式 B 的控制面先以平台凭据写入引导 Secret，经隧道下发的 Ensure 不再带引导
// 变量（令牌不经过隧道组件）；其他目标原样转发；取不到集群客户端时不下发。
func TestAPIBootstrapWritesTheSecretBeforeEnsure(t *testing.T) {
	ctx := context.Background()
	req := provider.EnsureRequest{
		AttemptID: "op_1.1", Env: bootstrapEnv(),
		Instance: provider.Instance{ID: instance, TenantID: tenant, ProjectID: project, NodeID: "nod_x", TargetID: "tgt_api"},
	}

	c := fakeCluster(t, false)
	nodes := &recordingNodes{}
	p := &APIBootstrap{NodeProvider: nodes, Client: func(_ context.Context, tenantID, targetID string) (client.Client, error) {
		if tenantID != tenant || targetID != "tgt_api" {
			return nil, nil
		}
		return c, nil
	}}
	if err := p.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(nodes.ensured) != 1 || nodes.ensured[0].Env != nil {
		t.Fatalf("forwarded ensure: %+v", nodes.ensured)
	}
	if sec, err := getBootstrapSecret(t, c); err != nil || string(sec.Data["OPENGENT_TUNNEL_TOKEN"]) != bootstrapToken {
		t.Fatalf("bootstrap secret: %v", err)
	}
	if req.Env["OPENGENT_TUNNEL_TOKEN"] != bootstrapToken {
		t.Fatal("the caller's request must not be modified")
	}

	// 其他目标（模式 A、Docker、SSH）：原样转发。
	other := req
	other.Instance.TargetID = "tgt_agent"
	if err := p.Ensure(ctx, other); err != nil {
		t.Fatal(err)
	}
	if got := nodes.ensured[1].Env["OPENGENT_TUNNEL_TOKEN"]; got != bootstrapToken {
		t.Fatal("ensure for other targets must keep the env")
	}

	// 取不到客户端（凭据无法解密等）：报错，不下发。
	failing := &APIBootstrap{NodeProvider: nodes, Client: func(context.Context, string, string) (client.Client, error) {
		return nil, errors.New("decrypt failed")
	}}
	if err := failing.Ensure(ctx, req); err == nil || len(nodes.ensured) != 2 {
		t.Fatalf("err = %v, forwarded %d", err, len(nodes.ensured))
	}
}

// TestEnsureWorksWithACRDThatPredatesTheSecretReference：集群中的 CRD 早于 bootstrapSecretName（Operator Chart 升级不更新
// crds/）时，默认字段校验下 API Server 裁剪未知字段并接受 Create / Merge Patch，严格字段校验拒绝时 Ensure 清空该字段重试；
// 两种情形下调和器均按约定的名字引用 Secret。
func TestEnsureWorksWithACRDThatPredatesTheSecretReference(t *testing.T) {
	t.Run("default API server silently prunes unknown bootstrapSecretName", func(t *testing.T) {
		base := fakeCluster(t, false).(client.WithWatch)
		pruningCRD := interceptor.NewClient(base, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if ai, ok := obj.(*v1alpha1.AgentInstance); ok {
					ai.Spec.BootstrapSecretName = ""
				}
				return c.Create(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				err := c.Patch(ctx, obj, patch, opts...)
				if err != nil {
					return err
				}
				if ai, ok := obj.(*v1alpha1.AgentInstance); ok && ai.Spec.BootstrapSecretName != "" {
					// 模拟默认字段校验下未知字段在服务端落盘时被裁剪。
					withBlank := ai.DeepCopy()
					withBlank.Spec.BootstrapSecretName = ""
					if uerr := c.Update(ctx, withBlank); uerr != nil {
						return uerr
					}
					*ai = *withBlank
				}
				return nil
			},
		})
		spec := ensureSpec("", false)
		spec.Env = bootstrapEnv()
		if _, err := NewCluster(pruningCRD).Ensure(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		spec.AttemptID = "op_1.2"
		if _, err := NewCluster(pruningCRD).Ensure(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		ai := getInstance(t, base)
		assertNoToken(t, ai)
		if ai.Spec.BootstrapSecretName != "" {
			t.Fatalf("bootstrapSecretName = %q, want pruned empty on an old CRD", ai.Spec.BootstrapSecretName)
		}
		reconcileInstance(t, pruningCRD)
		assertPodUsesTheSecret(t, base)
		assertOwnedSecretWithToken(t, base)
	})

	t.Run("strict schema validation rejects unknown bootstrapSecretName and Ensure falls back", func(t *testing.T) {
		base := fakeCluster(t, false).(client.WithWatch)
		strictOldCRD := interceptor.NewClient(base, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if ai, ok := obj.(*v1alpha1.AgentInstance); ok && ai.Spec.BootstrapSecretName != "" {
					return errors.New("AgentInstance.opengent.io \"" + ai.Name + "\" is invalid: " +
						`strict decoding error: unknown field "spec.bootstrapSecretName"`)
				}
				return c.Create(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if ai, ok := obj.(*v1alpha1.AgentInstance); ok && ai.Spec.BootstrapSecretName != "" {
					return errors.New("AgentInstance.opengent.io \"" + ai.Name + "\" is invalid: " +
						`strict decoding error: unknown field "spec.bootstrapSecretName"`)
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
			Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
				if u, ok := obj.(interface{ UnstructuredContent() map[string]any }); ok && u.UnstructuredContent()["kind"] == "AgentInstance" {
					if spec, _ := u.UnstructuredContent()["spec"].(map[string]any); spec["bootstrapSecretName"] != nil {
						return errors.New("failed to create typed patch object (ns/name; opengent.io/v1alpha1, Kind=AgentInstance): " +
							".spec.bootstrapSecretName: field not declared in schema")
					}
				}
				return c.Apply(ctx, obj, opts...)
			},
		})
		spec := ensureSpec("", false)
		spec.Env = bootstrapEnv()
		if _, err := NewCluster(strictOldCRD).Ensure(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		spec.AttemptID = "op_1.2"
		if _, err := NewCluster(strictOldCRD).Ensure(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		ai := getInstance(t, base)
		assertNoToken(t, ai)
		if ai.Spec.BootstrapSecretName != "" {
			t.Fatalf("bootstrapSecretName = %q, want empty on an old CRD", ai.Spec.BootstrapSecretName)
		}
		reconcileInstance(t, strictOldCRD)
		assertPodUsesTheSecret(t, base)
		assertOwnedSecretWithToken(t, base)
	})
}

func TestBootstrapSecretRejectsSupersededAttemptsInBothModes(t *testing.T) {
	ctx := context.Background()

	t.Run("mode A concurrent Ensure after initial read cannot overwrite newer Secret", func(t *testing.T) {
		base := fakeCluster(t, false).(client.WithWatch)
		atSecretWrite := make(chan struct{})
		resumeOld := make(chan struct{})
		var pauseOnce sync.Once
		pausedClient := interceptor.NewClient(base, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if sec, ok := obj.(*corev1.Secret); ok && sec.Annotations[AnnotationBootstrapAttempt] == "op_r103a.1" {
					pauseOnce.Do(func() {
						close(atSecretWrite)
						<-resumeOld
					})
				}
				return c.Create(ctx, obj, opts...)
			},
		})

		errCh := make(chan error, 1)
		go func() {
			s1 := ensureSpec("", false)
			s1.AttemptID = "op_r103a.1"
			s1.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-stale-1"}
			_, err := NewCluster(pausedClient).Ensure(ctx, s1)
			errCh <- err
		}()

		<-atSecretWrite
		s2 := ensureSpec("", false)
		s2.AttemptID = "op_r103a.2"
		s2.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-fresh-2"}
		if _, err := NewCluster(base).Ensure(ctx, s2); err != nil {
			t.Fatalf("Ensure(op_r103a.2) failed: %v", err)
		}
		close(resumeOld)

		oldErr := <-errCh
		if !errors.Is(oldErr, ErrAttemptSuperseded) {
			t.Fatalf("Ensure(op_r103a.1) err = %v, want ErrAttemptSuperseded", oldErr)
		}
		ai := getInstance(t, base)
		if ai.Spec.AttemptID != "op_r103a.2" {
			t.Fatalf("live CR AttemptID = %q, want op_r103a.2", ai.Spec.AttemptID)
		}
		sec, err := getBootstrapSecret(t, base)
		if err != nil {
			t.Fatalf("get bootstrap secret: %v", err)
		}
		if got := string(sec.Data["OPENGENT_TUNNEL_TOKEN"]); got != bootstrapToken+"-fresh-2" {
			t.Fatalf("bootstrap secret token = %q, want %q", got, bootstrapToken+"-fresh-2")
		}
		if got := sec.Annotations[AnnotationBootstrapAttempt]; got != "op_r103a.2" {
			t.Fatalf("bootstrap secret attempt annotation = %q, want op_r103a.2", got)
		}
	})

	t.Run("mode A concurrent Secret patch conflict when prior Secret already existed", func(t *testing.T) {
		base := fakeCluster(t, false).(client.WithWatch)
		s0 := ensureSpec("", false)
		s0.AttemptID = "op_prev.1"
		s0.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-prev"}
		if _, err := NewCluster(base).Ensure(ctx, s0); err != nil {
			t.Fatal(err)
		}

		atSecretPatch := make(chan struct{})
		resumeOld := make(chan struct{})
		var pauseOnce sync.Once
		pausedClient := interceptor.NewClient(base, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if sec, ok := obj.(*corev1.Secret); ok && sec.Annotations[AnnotationBootstrapAttempt] == "op_r103p.1" {
					pauseOnce.Do(func() {
						close(atSecretPatch)
						<-resumeOld
					})
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		})

		errCh := make(chan error, 1)
		go func() {
			s1 := ensureSpec("", false)
			s1.AttemptID = "op_r103p.1"
			s1.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-stale-p1"}
			_, err := NewCluster(pausedClient).Ensure(ctx, s1)
			errCh <- err
		}()

		<-atSecretPatch
		s2 := ensureSpec("", false)
		s2.AttemptID = "op_r103p.2"
		s2.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-fresh-p2"}
		if _, err := NewCluster(base).Ensure(ctx, s2); err != nil {
			t.Fatalf("Ensure(op_r103p.2) failed: %v", err)
		}
		close(resumeOld)

		if oldErr := <-errCh; !errors.Is(oldErr, ErrAttemptSuperseded) {
			t.Fatalf("Ensure(op_r103p.1) err = %v, want ErrAttemptSuperseded", oldErr)
		}
		if ai := getInstance(t, base); ai.Spec.AttemptID != "op_r103p.2" {
			t.Fatalf("live CR AttemptID = %q, want op_r103p.2", ai.Spec.AttemptID)
		}
		sec, err := getBootstrapSecret(t, base)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(sec.Data["OPENGENT_TUNNEL_TOKEN"]); got != bootstrapToken+"-fresh-p2" {
			t.Fatalf("bootstrap secret token = %q, want %q", got, bootstrapToken+"-fresh-p2")
		}
	})

	t.Run("mode B APIBootstrap.Ensure sequential replay of older attempt preserves .2 Secret and CR", func(t *testing.T) {
		c := fakeCluster(t, false)
		tunnelCluster := NewCluster(withoutSecrets(c.(client.WithWatch)))
		var forwarded int
		nodes := &tunnelForwardingNodes{
			ensureFn: func(ctx context.Context, req provider.EnsureRequest) error {
				forwarded++
				_, err := tunnelCluster.Ensure(ctx, EnsureSpec{
					AttemptID: req.AttemptID, InstanceID: req.Instance.ID, TenantID: req.Instance.TenantID, ProjectID: req.Instance.ProjectID,
					Image:     "registry.example.com/t/img@sha256:abc",
					Resources: v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
					Env:       req.Env,
				})
				return err
			},
		}
		p := &APIBootstrap{
			NodeProvider: nodes,
			Client: func(_ context.Context, tenantID, targetID string) (client.Client, error) {
				if tenantID == tenant && targetID == "tgt_api" {
					return c, nil
				}
				return nil, nil
			},
		}
		instRef := provider.Instance{ID: instance, TenantID: tenant, ProjectID: project, NodeID: "nod_x", TargetID: "tgt_api"}
		req2 := provider.EnsureRequest{
			AttemptID: "op_r103b.2",
			Env:       map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-b2"},
			Instance:  instRef,
		}
		if err := p.Ensure(ctx, req2); err != nil {
			t.Fatalf("APIBootstrap.Ensure(.2) failed: %v", err)
		}
		req1 := provider.EnsureRequest{
			AttemptID: "op_r103b.1",
			Env:       map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": bootstrapToken + "-b1"},
			Instance:  instRef,
		}
		err := p.Ensure(ctx, req1)
		if !errors.Is(err, ErrAttemptSuperseded) {
			t.Fatalf("APIBootstrap.Ensure(.1) err = %v, want ErrAttemptSuperseded", err)
		}
		if forwarded != 1 {
			t.Fatalf("forwarded Ensure count = %d, want 1 (stale .1 must stop before tunnel dispatch)", forwarded)
		}
		ai := getInstance(t, c)
		if ai.Spec.AttemptID != "op_r103b.2" {
			t.Fatalf("live CR AttemptID = %q, want op_r103b.2", ai.Spec.AttemptID)
		}
		sec, err := getBootstrapSecret(t, c)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(sec.Data["OPENGENT_TUNNEL_TOKEN"]); got != bootstrapToken+"-b2" {
			t.Fatalf("bootstrap secret token = %q, want %q", got, bootstrapToken+"-b2")
		}
		if got := sec.Annotations[AnnotationBootstrapAttempt]; got != "op_r103b.2" {
			t.Fatalf("bootstrap secret attempt annotation = %q, want op_r103b.2", got)
		}
	})
}

type tunnelForwardingNodes struct {
	recordingNodes
	ensureFn func(context.Context, provider.EnsureRequest) error
}

func (n *tunnelForwardingNodes) Ensure(ctx context.Context, req provider.EnsureRequest) error {
	return n.ensureFn(ctx, req)
}

func TestAPIBootstrapEnsureWithProductionClientSchemeOnRealRESTServer(t *testing.T) {
	// 使用与生产 TargetService.K8sAPIClient 完全一致的 ClientScheme() + controller-runtime client.New 构造客户端，
	// 调用 APIBootstrap.Ensure(op_1.1) 必须能正常读取 AgentInstance、写入引导 Secret 并向隧道下发 1 次不带 Env 的 Ensure。
	nsName, _ := NamespaceName(tenant, project)
	instName, _ := InstanceName(instance)
	secName, _ := BootstrapSecretName(instance)

	scheme, err := ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	decoder := serializer.NewCodecFactory(scheme).UniversalDeserializer()

	var mu sync.Mutex
	var storedSecret *corev1.Secret
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case r.URL.Path == "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[
				{"name":"namespaces","namespaced":false,"kind":"Namespace","verbs":["get","create","patch"]},
				{"name":"secrets","namespaced":true,"kind":"Secret","verbs":["create","patch"]}]}`))
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[
				{"name":"opengent.io","versions":[{"groupVersion":"opengent.io/v1alpha1","version":"v1alpha1"}],
				"preferredVersion":{"groupVersion":"opengent.io/v1alpha1","version":"v1alpha1"}}]}`))
		case r.URL.Path == "/apis/opengent.io/v1alpha1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"opengent.io/v1alpha1","resources":[
				{"name":"agentinstances","namespaced":true,"kind":"AgentInstance","verbs":["get","list","watch","create","patch","delete"]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/opengent.io/v1alpha1/namespaces/"+nsName+"/agentinstances/"+instName:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(&apierrors.NewNotFound(schema.GroupResource{Group: "opengent.io", Resource: "agentinstances"}, instName).ErrStatus)
		case r.URL.Path == "/api/v1/namespaces/"+nsName:
			_ = json.NewEncoder(w).Encode(&corev1.Namespace{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
				ObjectMeta: metav1.ObjectMeta{Name: nsName, ResourceVersion: "1"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/"+nsName+"/secrets":
			body, _ := io.ReadAll(r.Body)
			created := &corev1.Secret{}
			if _, _, err := decoder.Decode(body, nil, created); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			created.ResourceVersion = "1"
			mu.Lock()
			storedSecret = created
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(created)
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(&apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, secName).ErrStatus)
		}
	}))
	defer srv.Close()

	prodClient, err := client.New(&rest.Config{Host: srv.URL}, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	nodes := &recordingNodes{}
	p := &APIBootstrap{
		NodeProvider: nodes,
		Client: func(context.Context, string, string) (client.Client, error) {
			return prodClient, nil
		},
	}
	req := provider.EnsureRequest{
		AttemptID: "op_1.1",
		Env:       bootstrapEnv(),
		Instance:  provider.Instance{ID: instance, TenantID: tenant, ProjectID: project, NodeID: "nod_x", TargetID: "tgt_api"},
	}
	if err := p.Ensure(context.Background(), req); err != nil {
		t.Fatalf("APIBootstrap.Ensure with production ClientScheme failed: %v", err)
	}
	if len(nodes.ensured) != 1 || nodes.ensured[0].Env != nil {
		t.Fatalf("tunnel received %d Ensure calls (%+v), want 1 call with nil Env", len(nodes.ensured), nodes.ensured)
	}
	mu.Lock()
	defer mu.Unlock()
	if storedSecret == nil || storedSecret.Annotations[AnnotationBootstrapAttempt] != "op_1.1" ||
		string(storedSecret.Data["OPENGENT_TUNNEL_TOKEN"]) != bootstrapToken {
		t.Fatalf("stored bootstrap secret = %+v", storedSecret)
	}
}

func TestStaleReconcilerWithLegacyBootstrapEnvCannotOverwriteNewerSecretOrCR(t *testing.T) {
	// 调和器先从缓存读到带 spec.bootstrapEnv 的旧尝试 op_x.1，暂停期间同一操作的 op_x.2 或下一次操作的 op_y.1
	// 已写入引导 Secret 与 CR，随后旧调和恢复执行：Secret 注解与凭据、实时 CR 均必须保持最新尝试 / two，不能退回 op_x.1 / one。
	ctx := context.Background()
	ns, _ := NamespaceName(tenant, project)
	name, _ := InstanceName(instance)

	for _, nextAttempt := range []string{"op_x.2", "op_y.1"} {
		t.Run("after Ensure("+nextAttempt+") completed", func(t *testing.T) {
			legacyV1 := &v1alpha1.AgentInstance{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, UID: "uid-r121"},
				Spec: v1alpha1.AgentInstanceSpec{
					InstanceID: instance, TenantID: tenant, ProjectID: project, Image: "registry.example.com/t/img@sha256:abc",
					Resources: v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
					Running:   true, AttemptID: "op_x.1",
					BootstrapEnv: map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "one"},
				},
			}
			live := fakeCluster(t, false, legacyV1).(client.WithWatch)

			fetchedOldCR := make(chan struct{})
			resumeStaleReconcile := make(chan struct{})
			var once sync.Once
			reconcileClient := interceptor.NewClient(live, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					err := c.Get(ctx, key, obj, opts...)
					if _, ok := obj.(*v1alpha1.AgentInstance); ok && err == nil {
						once.Do(func() {
							close(fetchedOldCR)
							<-resumeStaleReconcile
						})
					}
					return err
				},
			})

			errCh := make(chan error, 1)
			go func() {
				_, err := (&Reconciler{Client: reconcileClient, Reader: live}).Reconcile(ctx, reconcile.Request{
					NamespacedName: client.ObjectKey{Namespace: ns, Name: name},
				})
				errCh <- err
			}()

			<-fetchedOldCR
			s2 := ensureSpec("", false)
			s2.AttemptID = nextAttempt
			s2.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "two"}
			if _, err := NewCluster(live).Ensure(ctx, s2); err != nil {
				t.Fatalf("Ensure(%s) failed: %v", nextAttempt, err)
			}
			close(resumeStaleReconcile)

			if recErr := <-errCh; recErr != nil {
				t.Fatalf("stale Reconcile returned unexpected error: %v", recErr)
			}
			ai := getInstance(t, live)
			if ai.Spec.AttemptID != nextAttempt || len(ai.Spec.BootstrapEnv) != 0 {
				t.Fatalf("live CR after stale Reconcile = %+v, want %s with empty bootstrapEnv", ai.Spec, nextAttempt)
			}
			sec, err := getBootstrapSecret(t, live)
			if err != nil {
				t.Fatal(err)
			}
			if sec.Annotations[AnnotationBootstrapAttempt] != nextAttempt || string(sec.Data["OPENGENT_TUNNEL_TOKEN"]) != "two" {
				t.Fatalf("bootstrap secret after stale Reconcile = annotations=%v token=%q, want %s / two",
					sec.Annotations, string(sec.Data["OPENGENT_TUNNEL_TOKEN"]), nextAttempt)
			}
		})
	}

	t.Run("reconciler completing between Ensure(op_y.1) Secret write and CR patch still leaves op_y.1 Secret", func(t *testing.T) {
		legacyV1 := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, UID: "uid-r121-gap"},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: instance, TenantID: tenant, ProjectID: project, Image: "registry.example.com/t/img@sha256:abc",
				Resources: v1alpha1.InstanceResources{CPUMillis: 500, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
				Running:   true, AttemptID: "op_x.1",
				BootstrapEnv: map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "one"},
			},
		}
		live := fakeCluster(t, false, legacyV1).(client.WithWatch)

		secretWritten := make(chan struct{})
		reconcileDone := make(chan struct{})
		var once sync.Once
		ensureClient := interceptor.NewClient(live, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				err := c.Create(ctx, obj, opts...)
				if sec, ok := obj.(*corev1.Secret); ok && err == nil && sec.Annotations[AnnotationBootstrapAttempt] == "op_y.1" {
					once.Do(func() {
						close(secretWritten)
						<-reconcileDone
					})
				}
				return err
			},
		})

		ensureErrCh := make(chan error, 1)
		go func() {
			sy := ensureSpec("", false)
			sy.AttemptID = "op_y.1"
			sy.Env = map[string]string{"OPENGENT_INSTANCE_ID": instance, "OPENGENT_TUNNEL_TOKEN": "two"}
			_, err := NewCluster(ensureClient).Ensure(ctx, sy)
			ensureErrCh <- err
		}()

		<-secretWritten
		if _, err := (&Reconciler{Client: live, Reader: live}).Reconcile(ctx, reconcile.Request{
			NamespacedName: client.ObjectKey{Namespace: ns, Name: name},
		}); err != nil {
			t.Fatalf("Reconcile(op_x.1) failed: %v", err)
		}
		close(reconcileDone)

		if err := <-ensureErrCh; err != nil {
			t.Fatalf("Ensure(op_y.1) failed: %v", err)
		}
		ai := getInstance(t, live)
		if ai.Spec.AttemptID != "op_y.1" || len(ai.Spec.BootstrapEnv) != 0 {
			t.Fatalf("live CR = %+v, want op_y.1 with empty bootstrapEnv", ai.Spec)
		}
		sec, err := getBootstrapSecret(t, live)
		if err != nil {
			t.Fatal(err)
		}
		if sec.Annotations[AnnotationBootstrapAttempt] != "op_y.1" || string(sec.Data["OPENGENT_TUNNEL_TOKEN"]) != "two" {
			t.Fatalf("bootstrap secret = annotations=%v token=%q, want op_y.1 / two",
				sec.Annotations, string(sec.Data["OPENGENT_TUNNEL_TOKEN"]))
		}
	})
}
