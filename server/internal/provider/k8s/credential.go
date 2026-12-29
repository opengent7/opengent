package k8s

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/opengent7/opengent/server/internal/egress"
	egresspolicy "github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/secret"
)

//go:embed crd/opengent.io_agentinstances.yaml
var crdManifest string

//go:embed crd/opengent.io_imagebuilds.yaml
var buildCRDManifest string

const (
	CredentialKubeconfig = "kubeconfig"
	CredentialToken      = "token"

	MaxKubeconfigChars = 65536
	MaxAPIServerChars  = 512
	MaxCAPEMChars      = 65536
	MaxTokenChars      = 16384

	checkMaxConcurrency = 32
)

var (
	ErrInvalidCredential  = errors.New("invalid kubernetes credential")
	ErrInsecureCredential = errors.New("skipping TLS verification is only allowed in development mode")
	errRedirectNotAllowed = errors.New("redirects are not allowed")
	errCheckAborted       = errors.New("check aborted")
)

type CredentialFieldError struct {
	Field string
	Err   error
}

func (e *CredentialFieldError) Error() string { return e.Err.Error() }
func (e *CredentialFieldError) Unwrap() error { return e.Err }

func fieldErr(field string, err error) error {
	return &CredentialFieldError{Field: field, Err: err}
}

func noProxy(*http.Request) (*url.URL, error) { return nil, nil }

type noRedirectRoundTripper struct {
	base http.RoundTripper
}

var _ utilnet.RoundTripperWrapper = noRedirectRoundTripper{}

func (t noRedirectRoundTripper) WrappedRoundTripper() http.RoundTripper {
	return t.base
}

func (t noRedirectRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_ = resp.Body.Close()
		return nil, errRedirectNotAllowed
	}
	return resp, nil
}

type Credential struct {
	Kind       string
	Kubeconfig string
	APIServer  string
	CAPEM      string
	Token      string
	Insecure   bool
}

type Parsed struct {
	Config     *rest.Config
	APIServer  string
	TokenLast4 string
	Insecure   bool
}

func validateAPIServerURL(raw, field string, blockLoopback bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fieldErr(field, fmt.Errorf("%w: the API server must be an https:// address", ErrInvalidCredential))
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fieldErr(field, fmt.Errorf("%w: the API server address must not contain user information, query parameters, or fragments", ErrInvalidCredential))
	}
	if err := egress.CheckURL(u); err != nil {
		return fieldErr(field, fmt.Errorf("%w: the API server must not be a cloud metadata or link-local address: %w", ErrInvalidCredential, err))
	}
	if blockLoopback && egresspolicy.IsLoopbackHost(u.Hostname()) {
		return fieldErr(field, fmt.Errorf("%w: the API server must not be a loopback address: %w", ErrInvalidCredential, egress.ErrForbiddenDestination))
	}
	return nil
}

type ParseOptions struct {
	AllowInsecure       bool
	BlockLoopback       bool
	BlockPrivate        bool
	AllowedPrivateCIDRs []netip.Prefix
	AllowedPrivateHosts []string
}

func Parse(c Credential, allowInsecure bool) (*Parsed, error) {
	return ParseWithOptions(c, ParseOptions{AllowInsecure: allowInsecure})
}

func ParseWithOptions(c Credential, opts ParseOptions) (*Parsed, error) {
	var cfg *rest.Config
	serverField := "api_server"
	switch c.Kind {
	case CredentialKubeconfig:
		serverField = "kubeconfig"
		if strings.TrimSpace(c.Kubeconfig) == "" {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: kubeconfig is required", ErrInvalidCredential))
		}
		if utf8.RuneCountInString(c.Kubeconfig) > MaxKubeconfigChars {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: kubeconfig exceeds maximum size", ErrInvalidCredential))
		}
		raw, err := clientcmd.Load([]byte(c.Kubeconfig))
		if err != nil {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: cannot decode kubeconfig", ErrInvalidCredential))
		}
		ctxName := raw.CurrentContext
		kctx, ok := raw.Contexts[ctxName]
		if !ok {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: the kubeconfig has no current context", ErrInvalidCredential))
		}
		auth, cluster := raw.AuthInfos[kctx.AuthInfo], raw.Clusters[kctx.Cluster]
		if auth == nil || cluster == nil {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: the current context has no user or cluster", ErrInvalidCredential))
		}
		if auth.Exec != nil || auth.AuthProvider != nil || auth.TokenFile != "" || auth.ClientCertificate != "" ||
			auth.ClientKey != "" || len(auth.ClientCertificateData) > 0 || len(auth.ClientKeyData) > 0 ||
			cluster.CertificateAuthority != "" || cluster.ProxyURL != "" || auth.Username != "" || auth.Password != "" {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: only inline ServiceAccount tokens and CA data are supported", ErrInvalidCredential))
		}
		if strings.TrimSpace(auth.Token) == "" {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: the current user has no token", ErrInvalidCredential))
		}
		if utf8.RuneCountInString(auth.Token) > MaxTokenChars {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: token exceeds maximum size", ErrInvalidCredential))
		}
		if utf8.RuneCountInString(cluster.Server) > MaxAPIServerChars {
			return nil, fieldErr(serverField, fmt.Errorf("%w: api_server exceeds maximum length", ErrInvalidCredential))
		}
		cluster.Server = strings.TrimSpace(cluster.Server)
		if err := validateAPIServerURL(cluster.Server, serverField, opts.BlockLoopback); err != nil {
			return nil, err
		}
		cfg, err = clientcmd.NewNonInteractiveClientConfig(*raw, ctxName, &clientcmd.ConfigOverrides{}, nil).ClientConfig()
		if err != nil {
			return nil, fieldErr("kubeconfig", fmt.Errorf("%w: cannot build client configuration from kubeconfig", ErrInvalidCredential))
		}
	case CredentialToken:
		if strings.TrimSpace(c.APIServer) == "" {
			return nil, fieldErr("api_server", fmt.Errorf("%w: api_server is required", ErrInvalidCredential))
		}
		if utf8.RuneCountInString(c.APIServer) > MaxAPIServerChars {
			return nil, fieldErr("api_server", fmt.Errorf("%w: api_server exceeds maximum length", ErrInvalidCredential))
		}
		if strings.TrimSpace(c.Token) == "" {
			return nil, fieldErr("token", fmt.Errorf("%w: token is required", ErrInvalidCredential))
		}
		if utf8.RuneCountInString(c.Token) > MaxTokenChars {
			return nil, fieldErr("token", fmt.Errorf("%w: token exceeds maximum length", ErrInvalidCredential))
		}
		if utf8.RuneCountInString(c.CAPEM) > MaxCAPEMChars {
			return nil, fieldErr("ca_pem", fmt.Errorf("%w: ca_pem exceeds maximum size", ErrInvalidCredential))
		}
		if strings.TrimSpace(c.CAPEM) == "" && !c.Insecure {
			return nil, fieldErr("ca_pem", fmt.Errorf("%w: ca_pem (or insecure_skip_tls_verify) is required", ErrInvalidCredential))
		}
		cfg = &rest.Config{
			Host: strings.TrimSpace(c.APIServer), BearerToken: strings.TrimSpace(c.Token),
			TLSClientConfig: rest.TLSClientConfig{CAData: []byte(c.CAPEM), Insecure: c.Insecure},
		}
		if c.Insecure {
			cfg.CAData = nil
		}
	default:
		return nil, fieldErr("kind", fmt.Errorf("%w: kind must be kubeconfig or token", ErrInvalidCredential))
	}
	if err := validateAPIServerURL(cfg.Host, serverField, opts.BlockLoopback); err != nil {
		return nil, err
	}
	if cfg.Insecure && !opts.AllowInsecure {
		return nil, fieldErr("insecure_skip_tls_verify", ErrInsecureCredential)
	}
	cfg.Proxy = noProxy
	cfg.Dial = (&egress.GuardedDialer{
		Dialer:              net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second},
		BlockLoopback:       opts.BlockLoopback,
		BlockDNSLoopback:    true,
		BlockPrivate:        opts.BlockPrivate,
		AllowedPrivateCIDRs: opts.AllowedPrivateCIDRs,
		AllowedPrivateHosts: opts.AllowedPrivateHosts,
	}).DialContext
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return noRedirectRoundTripper{base: rt}
	})
	cfg.WarningHandler = rest.NoWarnings{}
	cfg.WarningHandlerWithContext = rest.NoWarnings{}
	cfg.Timeout = 15 * time.Second
	cfg.UserAgent = "opengent-platform"
	return &Parsed{Config: cfg, APIServer: cfg.Host, TokenLast4: secret.Last4(cfg.BearerToken), Insecure: cfg.Insecure}, nil
}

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
	names     []string
}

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
	{namespace: SystemNamespace, resources: []string{"secrets"}, verbs: []string{"get", "create", "update", "patch"}},
	{namespace: SystemNamespace, resources: []string{"configmaps", "services"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{namespace: SystemNamespace, group: "apps", resources: []string{"deployments", "daemonsets"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	{namespace: SystemNamespace, resources: []string{"pods/log"}, verbs: []string{"get"}},
	{namespace: SystemNamespace, group: "coordination.k8s.io", resources: []string{"leases"}, verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
}

var tunnelClusterRules = []rule{
	{group: "opengent.io", resources: []string{"agentinstances"}, verbs: []string{"get", "list", "watch", "create", "patch", "delete"}},
	{resources: []string{"namespaces"}, verbs: []string{"create", "patch"}},
	tunnelRegistrySecretRule,
	{resources: []string{"pods"}, verbs: []string{"get", "list", "watch", "delete"}},
	{resources: []string{"nodes"}, verbs: []string{"list"}},
	{group: "storage.k8s.io", resources: []string{"storageclasses"}, verbs: []string{"list"}},
	{group: "node.k8s.io", resources: []string{"runtimeclasses"}, verbs: []string{"list", "watch"}},
	{resources: []string{"events"}, verbs: []string{"create", "patch"}},
}

var tunnelRegistrySecretRule = rule{resources: []string{"secrets"}, names: []string{RegistrySecretName}, verbs: []string{"create", "patch"}}

var tunnelNamespaceRules = []rule{
	{resources: []string{"secrets", "configmaps"}, verbs: []string{"create"}},
	{resources: []string{"secrets"}, names: []string{TunnelIdentity}, verbs: []string{"get", "patch"}},
	{resources: []string{"configmaps"}, names: []string{OperatorResults}, verbs: []string{"get", "update"}},
	{resources: []string{"configmaps"}, names: []string{EgressPolicyConfigMap}, verbs: []string{"patch"}},
	{resources: []string{"services"}, names: []string{EgressService}, verbs: []string{"get"}},
	{resources: []string{"pods/log"}, verbs: []string{"get"}},
	{group: "coordination.k8s.io", resources: []string{"leases"}, verbs: []string{"create"}},
	{group: "coordination.k8s.io", resources: []string{"leases"}, names: []string{OperatorLease}, verbs: []string{"get", "update"}},
}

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

var platformCheckRules = []rule{
	{group: "authorization.k8s.io", resources: []string{"subjectaccessreviews"}, verbs: []string{"create"}},
}

var platformEphemeralPodRules = []rule{
	{resources: []string{"pods"}, verbs: []string{"create"}},
}

var platformLeaderEventRules = []rule{
	{namespace: SystemNamespace, resources: []string{"events"}, verbs: []string{"create", "patch"}},
}

var egressNamespaceRules = []rule{
	{resources: []string{"configmaps"}, verbs: []string{"get", "list", "watch"}},
	{resources: []string{"services"}, verbs: []string{"get"}},
}

const (
	TunnelServiceAccount = "opengent-tunnel"
	EgressServiceAccount = "opengent-egress"
)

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

type CheckResult struct {
	Reachable      bool           `json:"reachable"`
	Version        string         `json:"version,omitempty"`
	Missing        []string       `json:"missing,omitempty"`
	StorageClasses []string       `json:"storage_classes,omitempty"`
	RuntimeClasses []string       `json:"runtime_classes,omitempty"`
	Warnings       []CheckWarning `json:"warnings,omitempty"`
	Error          string         `json:"error,omitempty"`
	CheckedAt      time.Time      `json:"checked_at"`
}

type CheckWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const (
	WarningCustomImagePullSecret = "custom_image_pull_secret" //nolint:gosec // 告警代码，不是凭据
	WarningEphemeralPodCreate    = "ephemeral_pod_create"
)

func (r CheckResult) WarningCodes() []string {
	out := make([]string, 0, len(r.Warnings))
	for _, w := range r.Warnings {
		out = append(out, w.Code)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (r CheckResult) OK() bool { return r.Reachable && len(r.Missing) == 0 && r.Error == "" }

func sanitizeK8sReachError(err error) string {
	switch {
	case errors.Is(err, errRedirectNotAllowed):
		return "cannot reach the API server: redirects are not allowed"
	case errors.Is(err, egress.ErrForbiddenDestination):
		return "cannot reach the API server: destination address is not allowed"
	case apierrors.IsUnauthorized(err):
		return "cannot reach the API server: authentication failed"
	case apierrors.IsForbidden(err):
		return "cannot reach the API server: access forbidden"
	case apierrors.IsTooManyRequests(err):
		return "cannot reach the API server: rate limited by cluster"
	}
	return "cannot reach the API server"
}

func sanitizeK8sErrorCategory(err error) string {
	switch {
	case errors.Is(err, errRedirectNotAllowed):
		return "redirects are not allowed"
	case errors.Is(err, egress.ErrForbiddenDestination):
		return "destination address is not allowed"
	case apierrors.IsUnauthorized(err):
		return "authentication failed"
	case apierrors.IsForbidden(err):
		return "access forbidden"
	case apierrors.IsTooManyRequests(err):
		return "rate limited by cluster"
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err), errors.Is(err, context.DeadlineExceeded):
		return "connection timed out"
	}
	var statusErr apierrors.APIStatus
	if errors.As(err, &statusErr) {
		if code := statusErr.Status().Code; code >= 400 && code < 600 {
			return fmt.Sprintf("API server returned HTTP %d", code)
		}
	}
	return ""
}

func sanitizeK8sPermissionError(p Permission, err error) string {
	cat := sanitizeK8sErrorCategory(err)
	if cat == "" {
		cat = "request failed"
	}
	return fmt.Sprintf("permission check failed (%s): %s", p.String(), cat)
}

type permCheckOutcome struct {
	done    bool
	missing bool
	err     error
	primary bool
}

func firstPermCheckError(parentCtx context.Context, outcomes []permCheckOutcome) (int, error) {
	for i, o := range outcomes {
		if o.err != nil && o.primary && !errors.Is(o.err, context.Canceled) {
			return i, o.err
		}
	}
	for i, o := range outcomes {
		if o.err != nil && o.primary {
			return i, o.err
		}
	}
	for i, o := range outcomes {
		if o.err != nil {
			return i, o.err
		}
	}
	for i, o := range outcomes {
		if !o.done {
			if err := parentCtx.Err(); err != nil {
				return i, err
			}
			return i, context.Canceled
		}
	}
	return -1, nil
}

type ownedConnTracker struct {
	base   func(ctx context.Context, network, addr string) (net.Conn, error)
	mu     sync.Mutex
	closed bool
	conns  []net.Conn
}

func newOwnedConnTracker(base func(ctx context.Context, network, addr string) (net.Conn, error)) *ownedConnTracker {
	if base == nil {
		base = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	return &ownedConnTracker{base: base}
}

func (t *ownedConnTracker) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed {
		return nil, net.ErrClosed
	}
	conn, err := t.base(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	t.conns = append(t.conns, conn)
	t.mu.Unlock()
	return conn, nil
}

func (t *ownedConnTracker) CloseAll() {
	t.mu.Lock()
	t.closed = true
	conns := t.conns
	t.conns = nil
	t.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

// external: ephemeralHTTPClient isolates short-lived client-go HTTP clients while preserving each caller's trust boundary.
// Trusted in-cluster callers (e.g. ctrl.GetConfig()) retain their caller-provided Dial/Proxy (matching ctrl.NewManager),
// while untrusted credentials parsed via ParseWithOptions retain noProxy, egress.GuardedDialer, and noRedirectRoundTripper.
// All returned clients clone http.DefaultClient before setting CheckRedirect to block 3xx redirects without global mutation;
// configs with Proxy or custom Dial bypass client-go's TLS transport cache and are tracked/closed on cleanup to prevent leaks.
func ephemeralHTTPClient(cfg *rest.Config) (*http.Client, func(), error) {
	if cfg == nil || cfg.Transport != nil || (cfg.Proxy == nil && cfg.Dial == nil) {
		hc, err := rest.HTTPClientFor(cfg)
		if err != nil {
			return nil, nil, err
		}
		if hc == http.DefaultClient {
			cloned := *hc
			hc = &cloned
		}
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirectNotAllowed }
		return hc, func() {}, nil
	}
	cfg = rest.CopyConfig(cfg)
	if cfg.Proxy == nil {
		// external: client-go keys its TLS transport cache on a fresh DialHolder pointer when Dial != nil;
		// setting the equivalent http.ProxyFromEnvironment marks the transport uncacheable so ephemeral dials never grow tlsCache.
		cfg.Proxy = http.ProxyFromEnvironment
	}
	tracker := newOwnedConnTracker(cfg.Dial)
	cfg.Dial = tracker.DialContext
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, nil, err
	}
	if hc == http.DefaultClient {
		cloned := *hc
		hc = &cloned
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return errRedirectNotAllowed }
	// external: client-go skips its TLS transport cache when Proxy is set, and http2.CloseIdleConnections skips conns with draining canceled streams.
	cleanup := func() {
		utilnet.CloseIdleConnectionsFor(hc.Transport)
		tracker.CloseAll()
	}
	return hc, cleanup, nil
}

func Check(ctx context.Context, cfg *rest.Config, now time.Time) CheckResult {
	res := CheckResult{CheckedAt: now.UTC()}
	cfg = rest.CopyConfig(cfg)
	if cfg.Proxy == nil {
		cfg.Proxy = noProxy
	}
	cfg.WarningHandler = rest.NoWarnings{}
	cfg.WarningHandlerWithContext = rest.NoWarnings{}
	cfg.ContentType, cfg.AcceptContentTypes = "application/json", "application/json"
	cfg.QPS, cfg.Burst = 100, 200
	hc, cleanup, err := ephemeralHTTPClient(cfg)
	if err != nil {
		res.Error = "invalid kubernetes client configuration"
		return res
	}
	defer cleanup()
	cs, err := kubernetes.NewForConfigAndClient(cfg, hc)
	if err != nil {
		res.Error = "invalid kubernetes client configuration"
		return res
	}
	v, err := cs.Discovery().ServerVersionWithContext(ctx)
	if err != nil {
		res.Error = sanitizeK8sReachError(err)
		return res
	}
	res.Reachable, res.Version = true, v.GitVersion
	perms := RequiredPermissions()
	if err := ctx.Err(); err != nil && len(perms) > 0 {
		res.Error = sanitizeK8sPermissionError(perms[0], err)
		return res
	}

	outcomes := make([]permCheckOutcome, len(perms))
	var (
		tunnelDone     bool
		tunnelWarn     *CheckWarning
		ephemeralDone  bool
		ephemeralWarn  *CheckWarning
		storageClasses []string
		runtimeClasses []string
	)

	checkCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	ssarClient := cs.AuthorizationV1().SelfSubjectAccessReviews()
	tasks := make([]func(), 0, len(perms)+4)
	tunnelTaskIdx := min(len(perms), 2*checkMaxConcurrency)
	for i, p := range perms {
		if i == tunnelTaskIdx {
			tasks = append(tasks, func() {
				tunnelWarn = checkTunnelRegistrySecret(checkCtx, cs)
				tunnelDone = true
			})
		}
		idx, perm := i, p
		tasks = append(tasks, func() {
			review, err := ssarClient.Create(checkCtx, &authorizationv1.SelfSubjectAccessReview{
				Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: resourceAttributes(perm)},
			}, metav1.CreateOptions{})
			if err != nil {
				primary := !errors.Is(context.Cause(checkCtx), errCheckAborted) || sanitizeK8sErrorCategory(err) != ""
				outcomes[idx] = permCheckOutcome{done: true, err: err, primary: primary}
				cancel(errCheckAborted)
				return
			}
			outcomes[idx] = permCheckOutcome{done: true, missing: !review.Status.Allowed}
		})
	}
	if tunnelTaskIdx == len(perms) {
		tasks = append(tasks, func() {
			tunnelWarn = checkTunnelRegistrySecret(checkCtx, cs)
			tunnelDone = true
		})
	}
	tasks = append(tasks,
		func() {
			ephemeralWarn = checkEphemeralPodCreate(checkCtx, cs)
			ephemeralDone = true
		},
		func() {
			if scs, err := cs.StorageV1().StorageClasses().List(checkCtx, metav1.ListOptions{}); err == nil {
				names := make([]string, 0, len(scs.Items))
				for _, sc := range scs.Items {
					names = append(names, sc.Name)
				}
				storageClasses = names
			}
		},
		func() {
			if rcs, err := cs.NodeV1().RuntimeClasses().List(checkCtx, metav1.ListOptions{}); err == nil {
				names := make([]string, 0, len(rcs.Items))
				for _, rc := range rcs.Items {
					names = append(names, rc.Name)
				}
				runtimeClasses = names
			}
		},
	)

	var nextTask atomic.Int64
	workers := min(len(tasks), checkMaxConcurrency)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if checkCtx.Err() != nil {
					return
				}
				idx := int(nextTask.Add(1) - 1)
				if idx >= len(tasks) {
					return
				}
				tasks[idx]()
			}
		}()
	}
	wg.Wait()

	if errIdx, err := firstPermCheckError(ctx, outcomes); errIdx >= 0 {
		res.Error = sanitizeK8sPermissionError(perms[errIdx], err)
		return res
	}
	for i, p := range perms {
		if outcomes[i].missing {
			res.Missing = append(res.Missing, p.String())
		}
	}
	if !tunnelDone {
		tunnelWarn = checkTunnelRegistrySecret(checkCtx, cs)
	}
	if !ephemeralDone {
		ephemeralWarn = checkEphemeralPodCreate(checkCtx, cs)
	}
	if tunnelWarn != nil {
		res.Warnings = append(res.Warnings, *tunnelWarn)
	}
	if ephemeralWarn != nil {
		res.Warnings = append(res.Warnings, *ephemeralWarn)
	}
	res.StorageClasses = storageClasses
	res.RuntimeClasses = runtimeClasses
	slices.Sort(res.StorageClasses)
	slices.Sort(res.RuntimeClasses)
	return res
}

const TunnelServiceAccountUser = "system:serviceaccount:" + SystemNamespace + ":" + TunnelServiceAccount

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
			cat := sanitizeK8sErrorCategory(err)
			if cat == "" {
				cat = "request failed"
			}
			return &CheckWarning{Code: WarningCustomImagePullSecret, Message: "checking the " + RegistrySecretName +
				" image pull secret permission of the tunnel component failed (" + cat + "): " + fix}
		case !review.Status.Allowed:
			return &CheckWarning{Code: WarningCustomImagePullSecret, Message: "the in-cluster tunnel component (" + TunnelServiceAccountUser +
				") may not " + verb + " the " + RegistrySecretName + " image pull secret in instance namespaces: " + fix}
		}
	}
	return nil
}

func checkEphemeralPodCreate(ctx context.Context, cs kubernetes.Interface) *CheckWarning {
	const fix = "re-apply the RBAC manifest of this cluster (kubectl apply -f); until then ephemeral instances " +
		"using bare pods cannot start on this cluster, durable instances are not affected"
	review, err := cs.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{Resource: "pods", Verb: "create"},
		},
	}, metav1.CreateOptions{})
	switch {
	case err != nil:
		cat := sanitizeK8sErrorCategory(err)
		if cat == "" {
			cat = "request failed"
		}
		return &CheckWarning{Code: WarningEphemeralPodCreate, Message: "checking the pods create permission for ephemeral instances failed (" + cat + "): " + fix}
	case !review.Status.Allowed:
		return &CheckWarning{Code: WarningEphemeralPodCreate, Message: "the platform service account may not create pods in instance namespaces for ephemeral instances: " + fix}
	}
	return nil
}

func resourceAttributes(p Permission) *authorizationv1.ResourceAttributes {
	res, sub, _ := strings.Cut(p.Resource, "/")
	return &authorizationv1.ResourceAttributes{Group: p.Group, Resource: res, Subresource: sub, Verb: p.Verb, Namespace: p.Namespace}
}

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
	writeRoleSet(&b, "opengent-platform", slices.Concat(requiredRules, platformCheckRules, platformEphemeralPodRules, platformLeaderEventRules, platformBuildRules), true)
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
