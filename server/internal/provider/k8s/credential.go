package k8s

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// 模式 B（K8s API 直连，需求文档 §8.3.1；M2 B1）的凭据：kubeconfig，或 API Server 地址 + CA + ServiceAccount Token。
// 平台以受限的 ServiceAccount 身份远程管理集群。

// 凭据形式。
const (
	CredentialKubeconfig = "kubeconfig"
	CredentialToken      = "token"
)

// 凭据错误。
var (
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
			return nil, fmt.Errorf("%w: %v", ErrInvalidCredential, err)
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
			return nil, fmt.Errorf("%w: %v", ErrInvalidCredential, err)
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
	if cfg.Insecure && !allowInsecure {
		return nil, ErrInsecureCredential
	}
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
	{namespace: SystemNamespace, resources: []string{"configmaps", "serviceaccounts", "services"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{namespace: SystemNamespace, group: "apps", resources: []string{"deployments", "daemonsets"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{namespace: SystemNamespace, resources: []string{"pods/log"}, verbs: []string{"get"}},
	{namespace: SystemNamespace, group: "coordination.k8s.io", resources: []string{"leases"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
}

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
	Missing        []string  `json:"missing,omitempty"`
	StorageClasses []string  `json:"storage_classes,omitempty"`
	RuntimeClasses []string  `json:"runtime_classes,omitempty"`
	Error          string    `json:"error,omitempty"`
	CheckedAt      time.Time `json:"checked_at"`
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

func resourceAttributes(p Permission) *authorizationv1.ResourceAttributes {
	res, sub, _ := strings.Cut(p.Resource, "/")
	return &authorizationv1.ResourceAttributes{Group: p.Group, Resource: res, Subresource: sub, Verb: p.Verb, Namespace: p.Namespace}
}

// RBACManifest 是模式 B 的最小权限 RBAC 清单：SystemNamespace、ServiceAccount、ClusterRole / Role 与绑定，以及长期有效的
// ServiceAccount Token Secret。管理员在集群中执行后，用 Secret 中的 token 与 ca.crt 填写凭据。CRD 由管理员随清单一起
// 安装（平台不持有创建 CRD 的权限）。
func RBACManifest() string {
	var b strings.Builder
	b.WriteString(`# OpenGent K8s API 直连（模式 B）所需的最小权限（kubectl apply -f 本文件）
apiVersion: v1
kind: Namespace
metadata:
  name: ` + SystemNamespace + `
  labels:
    pod-security.kubernetes.io/enforce: baseline
---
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
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: opengent-platform
rules:
`)
	writeRules(&b, "")
	b.WriteString(`---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: opengent-platform
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: opengent-platform
subjects:
  - kind: ServiceAccount
    name: opengent-platform
    namespace: ` + SystemNamespace + `
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: opengent-platform
  namespace: ` + SystemNamespace + `
rules:
`)
	writeRules(&b, SystemNamespace)
	b.WriteString(`---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: opengent-platform
  namespace: ` + SystemNamespace + `
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: opengent-platform
subjects:
  - kind: ServiceAccount
    name: opengent-platform
    namespace: ` + SystemNamespace + `
`)
	return b.String()
}

func writeRules(b *strings.Builder, namespace string) {
	for _, r := range requiredRules {
		if r.namespace != namespace {
			continue
		}
		fmt.Fprintf(b, "  - apiGroups: [%q]\n    resources: [%s]\n    verbs: [%s]\n", r.group, strings.Join(r.resources, ", "), strings.Join(r.verbs, ", "))
	}
}
