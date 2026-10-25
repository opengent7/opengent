package k8s

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/opengent7/opengent/server/internal/egress"
)

// 模式 B（K8s API 直连，需求文档 §8.3.1；M2 B1）的凭据：kubeconfig，或 API Server 地址 + CA + ServiceAccount Token。
// 平台以受限的 ServiceAccount 身份远程管理集群。

// crdManifest 是 controller-gen 生成的 AgentInstance CRD（随 RBAC 清单由管理员安装）。
//
//go:embed crd/opengent.io_agentinstances.yaml
var crdManifest string

// buildCRDManifest 是自定义镜像构建的 ImageBuild CRD（CI7a）。
//
//go:embed crd/opengent.io_imagebuilds.yaml
var buildCRDManifest string

// 凭据形式。
const (
	// CredentialKubeconfig 表示通过 kubeconfig 提供集群凭据。
	CredentialKubeconfig = "kubeconfig"
	// CredentialToken 表示分别提供 API Server、CA 与 ServiceAccount Token。
	CredentialToken = "token"
)

// 凭据错误。
var (
	// ErrInvalidCredential 表示集群凭据格式不合法或使用了不支持的认证方式。
	ErrInvalidCredential = errors.New("invalid kubernetes credential")
	// ErrInsecureCredential 表示凭据要求跳过 TLS 校验：只在平台以开发模式运行时允许。
	ErrInsecureCredential = errors.New("skipping TLS verification is only allowed in development mode")
)

// Credential 是一份集群凭据（明文，只在内存中使用）。
type Credential struct {
	Kind       string
	Kubeconfig string
	APIServer  string
	CAPEM      string
	Token      string
	Insecure   bool
}

// Parsed 是解析后的凭据：连接配置与可以展示的信息（API Server 地址、Token 末 4 位）。
type Parsed struct {
	Config     *rest.Config
	APIServer  string
	TokenLast4 string
	Insecure   bool
}

// Parse 校验并解析凭据；allowInsecure 为 false（生产模式）时拒绝跳过 TLS 校验。kubeconfig 取当前上下文，只接受 Token
// 认证（受限 ServiceAccount），不接受客户端证书、exec 插件与 auth provider（它们会在平台上执行命令或依赖本机文件）。
func Parse(c Credential, allowInsecure bool) (*Parsed, error) {
	var cfg *rest.Config
	switch c.Kind {
	case CredentialKubeconfig:
		raw, err := clientcmd.Load([]byte(c.Kubeconfig))
		if err != nil {
			// 解码错误可能包含整段用户配置（例如重复用户列表），不能带出其中的令牌。
			return nil, fmt.Errorf("%w: cannot decode kubeconfig", ErrInvalidCredential)
		}
		ctxName := raw.CurrentContext
		kctx, ok := raw.Contexts[ctxName]
		if !ok {
			return nil, fmt.Errorf("%w: the kubeconfig has no current context", ErrInvalidCredential)
		}
		auth, cluster := raw.AuthInfos[kctx.AuthInfo], raw.Clusters[kctx.Cluster]
		if auth == nil || cluster == nil {
			return nil, fmt.Errorf("%w: the current context has no user or cluster", ErrInvalidCredential)
		}
		if auth.Exec != nil || auth.AuthProvider != nil || auth.TokenFile != "" || auth.ClientCertificate != "" ||
			auth.ClientKey != "" || cluster.CertificateAuthority != "" || auth.Username != "" {
			return nil, fmt.Errorf("%w: only inline ServiceAccount tokens and CA data are supported", ErrInvalidCredential)
		}
		if auth.Token == "" {
			return nil, fmt.Errorf("%w: the current user has no token", ErrInvalidCredential)
		}
		cfg, err = clientcmd.NewNonInteractiveClientConfig(*raw, ctxName, &clientcmd.ConfigOverrides{}, nil).ClientConfig()
		if err != nil {
			// client-go 校验错误可能回显带密码的代理 URL，只暴露稳定的错误类别。
			return nil, fmt.Errorf("%w: cannot build client configuration from kubeconfig", ErrInvalidCredential)
		}
	case CredentialToken:
		if c.APIServer == "" || c.Token == "" || (c.CAPEM == "" && !c.Insecure) {
			return nil, fmt.Errorf("%w: api_server, token and ca_pem (or insecure_skip_tls_verify) are required", ErrInvalidCredential)
		}
		cfg = &rest.Config{
			Host: c.APIServer, BearerToken: c.Token,
			TLSClientConfig: rest.TLSClientConfig{CAData: []byte(c.CAPEM), Insecure: c.Insecure},
		}
		if c.Insecure {
			cfg.CAData = nil
		}
	default:
		return nil, fmt.Errorf("%w: kind must be kubeconfig or token", ErrInvalidCredential)
	}
	u, err := url.Parse(cfg.Host)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%w: the API server must be an https:// address", ErrInvalidCredential)
	}
	// API Server 地址会作为非敏感元数据返回并写入审计；认证只能来自单独保存的 Token。
	if u.User != nil {
		return nil, fmt.Errorf("%w: the API server address must not contain user information", ErrInvalidCredential)
	}
	// 红线（AGENTS.md §3.6）：API Server 不能是云元数据、链路本地等地址；连接时再按解析出的地址检查（DNS 重绑定）。私有地址
	// 照常允许（自建集群）。
	if err := egress.CheckURL(u); err != nil {
		return nil, fmt.Errorf("%w: the API server must not be a cloud metadata or link-local address: %w", ErrInvalidCredential, err)
	}
	if cfg.Insecure && !allowInsecure {
		return nil, ErrInsecureCredential
	}
	cfg.Dial = (&egress.GuardedDialer{Dialer: net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}}).DialContext
	cfg.Timeout = 15 * time.Second
	cfg.UserAgent = "opengent-platform"
	last4 := cfg.BearerToken
	if len(last4) > 4 {
		last4 = last4[len(last4)-4:]
	}
	return &Parsed{Config: cfg, APIServer: cfg.Host, TokenLast4: last4, Insecure: cfg.Insecure}, nil
}

// Permission 是平台在集群中需要的一项权限。Namespace 为空表示集群级。
type Permission struct {
	Group     string `json:"group"`
	Resource  string `json:"resource"`
	Verb      string `json:"verb"`
	Namespace string `json:"namespace,omitempty"`
}

// String 返回权限检查结果中的操作、资源与命名空间描述。
func (p Permission) String() string {
	res := p.Resource
	if p.Group != "" {
		res += "." + p.Group
	}
	if p.Namespace != "" {
		return p.Verb + " " + res + " in " + p.Namespace
	}
	return p.Verb + " " + res
}

type rule struct {
	group     string
	resources []string
	verbs     []string
	namespace string
	// names 限定资源名（resourceNames）；为空表示不限。
	names []string
}

// requiredRules 与 Operator Chart 的 ClusterRole / Role 一致（模式 A 与 B 管理相同的资源），另加模式 B 在 SystemNamespace
// 中部署集群内组件（隧道组件与出站代理，B2）所需的权限。RBACManifest 由同一份清单生成。
var requiredRules = []rule{
	{group: "opengent.io", resources: []string{"agentinstances"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{group: "opengent.io", resources: []string{"agentinstances/status"}, verbs: []string{"get", "update", "patch"}},
	{group: "opengent.io", resources: []string{"agentinstances/finalizers"}, verbs: []string{"update"}},
	{resources: []string{"namespaces"}, verbs: []string{"get", "list", "watch", "create", "patch"}},
	{group: "apps", resources: []string{"statefulsets"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{resources: []string{"services", "persistentvolumeclaims", "resourcequotas"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{group: "networking.k8s.io", resources: []string{"networkpolicies"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{resources: []string{"secrets"}, verbs: []string{"create", "patch"}},
	{resources: []string{"pods"}, verbs: []string{"get", "list", "watch", "delete"}},
	{resources: []string{"nodes"}, verbs: []string{"get", "list", "watch"}},
	{group: "storage.k8s.io", resources: []string{"storageclasses"}, verbs: []string{"get", "list", "watch"}},
	{group: "node.k8s.io", resources: []string{"runtimeclasses"}, verbs: []string{"get", "list", "watch"}},
	{resources: []string{"events"}, verbs: []string{"create", "patch"}},
	// SystemNamespace：集群内组件（B2）与出站代理的策略、选主。
	{namespace: SystemNamespace, resources: []string{"secrets"}, verbs: []string{"get", "create", "update", "patch"}},
	{namespace: SystemNamespace, resources: []string{"configmaps", "services"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{namespace: SystemNamespace, group: "apps", resources: []string{"deployments", "daemonsets"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{namespace: SystemNamespace, resources: []string{"pods/log"}, verbs: []string{"get"}},
	{namespace: SystemNamespace, group: "coordination.k8s.io", resources: []string{"leases"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
}

// 集群内组件的权限（模式 B，B2）：平台不能创建 RBAC，组件的 ServiceAccount 与权限随 RBAC 清单由管理员一并执行。
//
// 隧道组件（Operator 以 OPENGENT_OPERATOR_RECONCILE=0 运行）：写入 AgentInstance 的期望状态并读取结果、连到实例 Pod、
// 上报集群信息、停止时删除实例 Pod；在 SystemNamespace 中保存身份、写入出站策略、读取代理日志并选主。调和在控制面进行，它不创建工作负载。
var tunnelClusterRules = []rule{
	{group: "opengent.io", resources: []string{"agentinstances"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{resources: []string{"namespaces"}, verbs: []string{"get", "list", "watch", "create", "patch"}},
	tunnelRegistrySecretRule,
	// 停止时按请求的宽限时间删除实例 Pod（与 Operator Chart 相同）。
	{resources: []string{"pods"}, verbs: []string{"get", "list", "watch", "delete"}},
	{resources: []string{"nodes"}, verbs: []string{"get", "list", "watch"}},
	{group: "storage.k8s.io", resources: []string{"storageclasses"}, verbs: []string{"get", "list", "watch"}},
	{group: "node.k8s.io", resources: []string{"runtimeclasses"}, verbs: []string{"get", "list", "watch"}},
	{resources: []string{"events"}, verbs: []string{"create", "patch"}},
}

// tunnelRegistrySecretRule：隧道组件在实例命名空间中写入平台仓库拉取 Secret og-registry（自定义镜像 CI2）。命名空间按租户 +
// 项目按需创建，只能是集群级规则；以 resourceNames 限定为这一个名字。Cluster.Ensure 用 server-side apply 写入：PATCH 按
// 名字鉴权，对象不存在时 API Server 以 create + 名字再鉴权一次，因此 create 也能按名字限定（普通 POST 创建不带名字，不匹配
// 本规则，仍被拒绝）。不授予 get / list / update / delete：隧道组件不读取任何命名空间的 Secret。
var tunnelRegistrySecretRule = rule{resources: []string{"secrets"}, names: []string{RegistrySecretName}, verbs: []string{"create", "patch"}}

var tunnelNamespaceRules = []rule{
	{resources: []string{"secrets"}, verbs: []string{"get", "create", "update", "patch"}},
	{resources: []string{"configmaps"}, verbs: []string{"get", "list", "watch", "create", "update", "patch"}},
	{resources: []string{"services"}, verbs: []string{"get"}},
	{resources: []string{"pods/log"}, verbs: []string{"get"}},
	{group: "coordination.k8s.io", resources: []string{"leases"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
}

// 自定义镜像构建（CI7a）在 BuildNamespace 中需要的权限：平台（模式 B 的调和器）创建构建 Pod、回写 ImageBuild 的状态并清理
// 遗留对象；隧道组件写入 ImageBuild 与构建 Secret、读取构建 Pod 的日志。它们只在 RBAC 清单中，不计入 RequiredPermissions
// （凭据健康检查）：没有这些权限的集群照常运行实例，只是不能作为构建机（构建以 PREPARE_FAILED 结束并给出原因）。
var platformBuildRules = []rule{
	{namespace: BuildNamespace, group: "opengent.io", resources: []string{"imagebuilds"}, verbs: []string{"get", "list", "watch", "update", "patch", "delete"}},
	{namespace: BuildNamespace, group: "opengent.io", resources: []string{"imagebuilds/status"}, verbs: []string{"get", "update", "patch"}},
	{namespace: BuildNamespace, group: "opengent.io", resources: []string{"imagebuilds/finalizers"}, verbs: []string{"update"}},
	{namespace: BuildNamespace, resources: []string{"pods"}, verbs: []string{"create"}},
}

var tunnelBuildRules = []rule{
	{namespace: BuildNamespace, group: "opengent.io", resources: []string{"imagebuilds"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{namespace: BuildNamespace, resources: []string{"secrets"}, verbs: []string{"create", "patch", "delete"}},
	{namespace: BuildNamespace, resources: []string{"pods/log"}, verbs: []string{"get"}},
}

// platformCheckRules 让平台在凭据健康检查中以 SubjectAccessReview 核对隧道组件的权限（checkTunnelRegistrySecret）。它只在 RBAC 清单中，
// 不计入 RequiredPermissions：没有它的集群（清单早于此版本）照常健康，只是得到"需要重新执行清单"的提示。
var platformCheckRules = []rule{
	{group: "authorization.k8s.io", resources: []string{"subjectaccessreviews"}, verbs: []string{"create"}},
}

// 出站代理只读取策略 ConfigMap 与自身 Service 的地址（与 Operator Chart 一致）。
var egressNamespaceRules = []rule{
	{resources: []string{"configmaps"}, verbs: []string{"get", "list", "watch"}},
	{resources: []string{"services"}, verbs: []string{"get"}},
}

// 集群内组件的 ServiceAccount。
const (
	// TunnelServiceAccount 是模式 B 隧道组件使用的 ServiceAccount 名称。
	TunnelServiceAccount = "opengent-tunnel"
	// EgressServiceAccount 是出站代理使用的 ServiceAccount 名称。
	EgressServiceAccount = "opengent-egress"
)

// RequiredPermissions 返回平台需要的全部权限（逐项校验用）。
func RequiredPermissions() []Permission {
	var out []Permission
	for _, r := range requiredRules {
		for _, res := range r.resources {
			for _, v := range r.verbs {
				out = append(out, Permission{Group: r.group, Resource: res, Verb: v, Namespace: r.namespace})
			}
		}
	}
	return out
}

// CheckResult 是凭据的校验结果。
type CheckResult struct {
	Reachable bool   `json:"reachable"`
	Version   string `json:"version,omitempty"`
	// Missing 是缺少的权限（为空且 Reachable 时凭据可用）。
	Missing        []string `json:"missing,omitempty"`
	StorageClasses []string `json:"storage_classes,omitempty"`
	RuntimeClasses []string `json:"runtime_classes,omitempty"`
	// Warnings 是只影响部分功能的问题，不影响 OK（集群照常 Ready、照常运行标准镜像的实例）。
	Warnings  []CheckWarning `json:"warnings,omitempty"`
	Error     string         `json:"error,omitempty"`
	CheckedAt time.Time      `json:"checked_at"`
}

// CheckWarning 是一项不影响凭据健康的问题。
type CheckWarning struct {
	// Code 是稳定的机器可读代码（WarningCustomImagePullSecret 等）。
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WarningCustomImagePullSecret 表示集群内的隧道组件不能写入实例命名空间的 og-registry Secret（RBAC 清单早于自定义镜像
// CI2 的修正，或被改动）。使用平台仓库中自定义镜像的实例无法在该集群启动（以 REGISTRY_SECRET_FORBIDDEN 失败），
// 标准镜像的实例不受影响。管理员重新执行 RBAC 清单即可恢复。
const WarningCustomImagePullSecret = "custom_image_pull_secret" //nolint:gosec // 告警代码，不是凭据

// WarningCodes 返回告警代码（排序），用于比较两次校验的告警是否变化。
func (r CheckResult) WarningCodes() []string {
	out := make([]string, 0, len(r.Warnings))
	for _, w := range r.Warnings {
		out = append(out, w.Code)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// OK 报告凭据可以使用：集群可达且权限齐全。
func (r CheckResult) OK() bool { return r.Reachable && len(r.Missing) == 0 && r.Error == "" }

// Check 以凭据连接集群：版本、逐项权限（SelfSubjectAccessReview）、StorageClass 与 RuntimeClass。错误写入结果，不返回。
func Check(ctx context.Context, cfg *rest.Config, now time.Time) CheckResult {
	res := CheckResult{CheckedAt: now.UTC()}
	cfg = rest.CopyConfig(cfg)
	cfg.ContentType, cfg.AcceptContentTypes = "application/json", "application/json"
	// 逐项校验约百次请求：默认的客户端限速（5 QPS）会让向导等待 20 秒。
	cfg.QPS, cfg.Burst = 100, 200
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	v, err := cs.Discovery().ServerVersion()
	if err != nil {
		res.Error = "cannot reach the API server: " + err.Error()
		return res
	}
	res.Reachable, res.Version = true, v.GitVersion
	for _, p := range RequiredPermissions() {
		review, err := cs.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: resourceAttributes(p)},
		}, metav1.CreateOptions{})
		if err != nil {
			res.Error = "permission check failed: " + err.Error()
			return res
		}
		if !review.Status.Allowed {
			res.Missing = append(res.Missing, p.String())
		}
	}
	if w := checkTunnelRegistrySecret(ctx, cs); w != nil {
		res.Warnings = append(res.Warnings, *w)
	}
	if scs, err := cs.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{}); err == nil {
		for _, sc := range scs.Items {
			res.StorageClasses = append(res.StorageClasses, sc.Name)
		}
	}
	if rcs, err := cs.NodeV1().RuntimeClasses().List(ctx, metav1.ListOptions{}); err == nil {
		for _, rc := range rcs.Items {
			res.RuntimeClasses = append(res.RuntimeClasses, rc.Name)
		}
	}
	slices.Sort(res.StorageClasses)
	slices.Sort(res.RuntimeClasses)
	return res
}

// TunnelServiceAccountUser 是隧道组件 ServiceAccount 的用户名（SubjectAccessReview 的主体）。
const TunnelServiceAccountUser = "system:serviceaccount:" + SystemNamespace + ":" + TunnelServiceAccount

// checkTunnelRegistrySecret 以 SubjectAccessReview 核对隧道组件能否在任意命名空间写入 og-registry Secret（集群级规则，
// 因此 Namespace 为空）。平台没有创建 SubjectAccessReview 的权限说明 RBAC 清单早于此版本，隧道组件同样没有该权限。
// 返回 nil 表示没有问题。
func checkTunnelRegistrySecret(ctx context.Context, cs kubernetes.Interface) *CheckWarning {
	const fix = "re-apply the RBAC manifest of this cluster (kubectl apply -f); until then instances using custom images " +
		"cannot start on this cluster, standard images are not affected"
	for _, verb := range tunnelRegistrySecretRule.verbs {
		review, err := cs.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
			Spec: authorizationv1.SubjectAccessReviewSpec{
				User:   TunnelServiceAccountUser,
				Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + SystemNamespace, "system:authenticated"},
				ResourceAttributes: &authorizationv1.ResourceAttributes{
					Resource: "secrets", Verb: verb, Name: RegistrySecretName,
				},
			},
		}, metav1.CreateOptions{})
		switch {
		case apierrors.IsForbidden(err):
			return &CheckWarning{Code: WarningCustomImagePullSecret, Message: "the platform cannot verify that the in-cluster tunnel " +
				"component may write the " + RegistrySecretName + " image pull secret (the RBAC manifest predates it): " + fix}
		case err != nil:
			return &CheckWarning{Code: WarningCustomImagePullSecret, Message: "checking the " + RegistrySecretName +
				" image pull secret permission of the tunnel component failed: " + err.Error()}
		case !review.Status.Allowed:
			return &CheckWarning{Code: WarningCustomImagePullSecret, Message: "the in-cluster tunnel component (" + TunnelServiceAccountUser +
				") may not " + verb + " the " + RegistrySecretName + " image pull secret in instance namespaces: " + fix}
		}
	}
	return nil
}

func resourceAttributes(p Permission) *authorizationv1.ResourceAttributes {
	res, sub, _ := strings.Cut(p.Resource, "/")
	return &authorizationv1.ResourceAttributes{Group: p.Group, Resource: res, Subresource: sub, Verb: p.Verb, Namespace: p.Namespace}
}

// RBACManifest 是模式 B 的最小权限 RBAC 清单（kubectl apply 执行）：SystemNamespace；AgentInstance CRD（平台不持有创建 CRD
// 的权限）；平台的 ServiceAccount、长期 Token Secret 与 ClusterRole / Role；集群内组件（隧道组件与出站代理）的
// ServiceAccount 与权限。管理员执行后，用 Secret opengent-platform-token 中的 token 与 ca.crt 填写凭据。
func RBACManifest() string {
	var b strings.Builder
	b.WriteString("# OpenGent K8s API 直连（模式 B）所需的资源与最小权限（kubectl apply -f 本文件）\n")
	b.WriteString(`apiVersion: v1
kind: Namespace
metadata:
  name: ` + SystemNamespace + `
  labels:
    pod-security.kubernetes.io/enforce: baseline
---
`)
	// 构建命名空间（CI7a）：rootless BuildKit 需要放宽 seccomp / AppArmor，不满足 baseline（见 RenderBuildNamespace）。
	b.WriteString(`apiVersion: v1
kind: Namespace
metadata:
  name: ` + BuildNamespace + `
  labels:
    pod-security.kubernetes.io/enforce: privileged
---
`)
	b.WriteString(strings.TrimSpace(strings.TrimPrefix(crdManifest, "---")) + "\n")
	b.WriteString("---\n" + strings.TrimSpace(strings.TrimPrefix(buildCRDManifest, "---")) + "\n")
	b.WriteString(`---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: opengent-platform
  namespace: ` + SystemNamespace + `
---
apiVersion: v1
kind: Secret
metadata:
  name: opengent-platform-token
  namespace: ` + SystemNamespace + `
  annotations:
    kubernetes.io/service-account.name: opengent-platform
type: kubernetes.io/service-account-token
`)
	writeRoleSet(&b, "opengent-platform", slices.Concat(requiredRules, platformCheckRules, platformBuildRules), true)
	b.WriteString("---\napiVersion: v1\nkind: ServiceAccount\nmetadata:\n  name: " + TunnelServiceAccount + "\n  namespace: " + SystemNamespace + "\n")
	writeRoleSet(&b, TunnelServiceAccount, slices.Concat(tunnelClusterRules, withNamespace(tunnelNamespaceRules), tunnelBuildRules), true)
	b.WriteString("---\napiVersion: v1\nkind: ServiceAccount\nmetadata:\n  name: " + EgressServiceAccount + "\n  namespace: " + SystemNamespace + "\n")
	writeRoleSet(&b, EgressServiceAccount, withNamespace(egressNamespaceRules), false)
	return b.String()
}

func withNamespace(rules []rule) []rule {
	out := make([]rule, len(rules))
	for i, r := range rules {
		r.namespace = SystemNamespace
		out[i] = r
	}
	return out
}

// writeRoleSet 写出一个 ServiceAccount 的 ClusterRole（集群级规则，cluster 为 true 时）、SystemNamespace 中的 Role 及其绑定，
// 以及规则涉及 BuildNamespace 时该命名空间中的 Role 与绑定。
func writeRoleSet(b *strings.Builder, name string, rules []rule, cluster bool) {
	writeClusterAndSystemRoles(b, name, rules, cluster)
	if !slices.ContainsFunc(rules, func(r rule) bool { return r.namespace == BuildNamespace }) {
		return
	}
	subject := "subjects:\n  - kind: ServiceAccount\n    name: " + name + "\n    namespace: " + SystemNamespace + "\n"
	b.WriteString("---\napiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: " + name + "\n  namespace: " + BuildNamespace + "\nrules:\n")
	writeRules(b, rules, BuildNamespace)
	b.WriteString("---\napiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata:\n  name: " + name + "\n  namespace: " + BuildNamespace +
		"\nroleRef:\n  apiGroup: rbac.authorization.k8s.io\n  kind: Role\n  name: " + name + "\n" + subject)
}

func writeClusterAndSystemRoles(b *strings.Builder, name string, rules []rule, cluster bool) {
	subject := "subjects:\n  - kind: ServiceAccount\n    name: " + name + "\n    namespace: " + SystemNamespace + "\n"
	if cluster {
		b.WriteString("---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: " + name + "\nrules:\n")
		writeRules(b, rules, "")
		b.WriteString("---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: " + name +
			"\nroleRef:\n  apiGroup: rbac.authorization.k8s.io\n  kind: ClusterRole\n  name: " + name + "\n" + subject)
	}
	b.WriteString("---\napiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: " + name + "\n  namespace: " + SystemNamespace + "\nrules:\n")
	writeRules(b, rules, SystemNamespace)
	b.WriteString("---\napiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata:\n  name: " + name + "\n  namespace: " + SystemNamespace +
		"\nroleRef:\n  apiGroup: rbac.authorization.k8s.io\n  kind: Role\n  name: " + name + "\n" + subject)
}

func writeRules(b *strings.Builder, rules []rule, namespace string) {
	for _, r := range rules {
		if r.namespace != namespace {
			continue
		}
		fmt.Fprintf(b, "  - apiGroups: [%q]\n    resources: [%s]\n", r.group, strings.Join(r.resources, ", "))
		if len(r.names) > 0 {
			fmt.Fprintf(b, "    resourceNames: [%s]\n", strings.Join(r.names, ", "))
		}
		fmt.Fprintf(b, "    verbs: [%s]\n", strings.Join(r.verbs, ", "))
	}
}
