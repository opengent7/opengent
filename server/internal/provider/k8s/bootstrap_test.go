package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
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
// crds/）时，server-side apply 拒绝该字段；Ensure 不写它重试，调和器按约定的名字引用 Secret。
func TestEnsureWorksWithACRDThatPredatesTheSecretReference(t *testing.T) {
	base := fakeCluster(t, false).(client.WithWatch)
	oldCRD := interceptor.NewClient(base, interceptor.Funcs{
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
	if _, err := NewCluster(oldCRD).Ensure(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	ai := getInstance(t, base)
	assertNoToken(t, ai)
	if ai.Spec.BootstrapSecretName != "" {
		t.Fatalf("bootstrapSecretName = %q, want empty on an old CRD", ai.Spec.BootstrapSecretName)
	}
	reconcileInstance(t, base)
	assertPodUsesTheSecret(t, base)
	assertOwnedSecretWithToken(t, base)
}
