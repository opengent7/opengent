package k8s

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

const kubeconfigTmpl = `apiVersion: v1
kind: Config
current-context: opengent
contexts:
- name: opengent
  context: {cluster: c, user: u}
clusters:
- name: c
  cluster:
    server: SERVER
    EXTRA
users:
- name: u
  user:
    USER
`

func kubeconfig(server, extra, user string) string {
	return strings.NewReplacer("SERVER", server, "EXTRA", extra, "USER", user).Replace(kubeconfigTmpl)
}

func TestParseCredential(t *testing.T) {
	ca := "certificate-authority-data: " + "LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCi0tLS0tRU5EIENFUlRJRklDQVRFLS0tLS0K"
	for _, tc := range []struct {
		name          string
		c             Credential
		allowInsecure bool
		want          error
	}{
		{"kubeconfig with an inline token", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com:6443", ca, "token: abcd1234wxyz")}, false, nil},
		{"kubeconfig skipping TLS in production", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", "insecure-skip-tls-verify: true", "token: t")}, false, ErrInsecureCredential},
		{"kubeconfig skipping TLS in development", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", "insecure-skip-tls-verify: true", "token: t")}, true, nil},
		{"kubeconfig with an exec plugin", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", ca, "exec: {apiVersion: client.authentication.k8s.io/v1, command: aws}")}, false, ErrInvalidCredential},
		{"kubeconfig with a client certificate file", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", ca, "client-certificate: /etc/x.crt\n    token: t")}, false, ErrInvalidCredential},
		{"kubeconfig with inline client certificate data", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", ca, "client-certificate-data: dGVzdA==\n    token: t")}, false, ErrInvalidCredential},
		{"kubeconfig with inline client key data", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", ca, "client-key-data: dGVzdA==\n    token: t")}, false, ErrInvalidCredential},
		{"kubeconfig with proxy-url", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", ca+"\n    proxy-url: http://127.0.0.1:8080", "token: t")}, false, ErrInvalidCredential},
		{"kubeconfig with password", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", ca, "password: secret\n    token: t")}, false, ErrInvalidCredential},
		{"kubeconfig without a token", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com", ca, "username: admin")}, false, ErrInvalidCredential},
		{"plain http server", Credential{Kind: CredentialToken, APIServer: "http://k8s.example.com", Token: "t", CAPEM: "x"}, false, ErrInvalidCredential},
		{"token form", Credential{Kind: CredentialToken, APIServer: "https://10.0.0.1:6443", Token: "secret-token-9876", CAPEM: "-----BEGIN CERTIFICATE-----"}, false, nil},
		{"token form without a CA", Credential{Kind: CredentialToken, APIServer: "https://10.0.0.1:6443", Token: "t"}, false, ErrInvalidCredential},
		{"token form skipping TLS in production", Credential{Kind: CredentialToken, APIServer: "https://10.0.0.1:6443", Token: "t", Insecure: true}, false, ErrInsecureCredential},
		{"garbage", Credential{Kind: CredentialKubeconfig, Kubeconfig: "{"}, false, ErrInvalidCredential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Parse(tc.c, tc.allowInsecure)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if err == nil && (p.APIServer == "" || len(p.TokenLast4) > 4) {
				t.Fatalf("parsed %+v", p)
			}
		})
	}
	p, err := Parse(Credential{Kind: CredentialToken, APIServer: "https://10.0.0.1:6443", Token: "secret-token-9876", CAPEM: "x"}, false)
	if err != nil || p.TokenLast4 != "9876" {
		t.Fatalf("last4: %+v %v", p, err)
	}
	for _, shortTok := range []string{"t", "1234", "1234567", "短令牌测试12"} {
		sp, err := Parse(Credential{Kind: CredentialToken, APIServer: "https://10.0.0.1:6443", Token: shortTok, CAPEM: "x"}, false)
		if err != nil || sp.TokenLast4 != "" {
			t.Fatalf("short token %q leaked last4: %+v %v", shortTok, sp, err)
		}
	}
	mp, err := Parse(Credential{Kind: CredentialToken, APIServer: "https://10.0.0.1:6443", Token: "令牌前缀密钥1234", CAPEM: "x"}, false)
	if err != nil || mp.TokenLast4 != "1234" {
		t.Fatalf("multibyte token last4: %+v %v", mp, err)
	}
}

func TestParseCredentialDoesNotExposeSecrets(t *testing.T) {
	const secret = "private-test-credential"
	for _, tc := range []struct {
		name       string
		credential Credential
	}{
		{
			name: "duplicate kubeconfig users",
			credential: Credential{
				Kind: CredentialKubeconfig,
				Kubeconfig: kubeconfig("https://k8s.example.com", "insecure-skip-tls-verify: true", "token: "+secret) +
					"- name: u\n  user:\n    token: another-token\n",
			},
		},
		{
			name: "invalid proxy with password",
			credential: Credential{
				Kind: CredentialKubeconfig,
				Kubeconfig: kubeconfig(
					"https://k8s.example.com",
					"proxy-url: 'invalid://user:"+secret+"@proxy.example.com'",
					"token: t",
				),
			},
		},
		{
			name: "api server with password",
			credential: Credential{
				Kind: CredentialToken, APIServer: "https://user:" + secret + "@k8s.example.com", Token: "t", CAPEM: "x",
			},
		},
		{
			name: "kubeconfig api server with password",
			credential: Credential{
				Kind: CredentialKubeconfig,
				Kubeconfig: kubeconfig(
					"https://user:"+secret+"@k8s.example.com", "insecure-skip-tls-verify: true", "token: t",
				),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := Parse(tc.credential, true)
			if !errors.Is(err, ErrInvalidCredential) || parsed != nil {
				t.Fatal("credential should be rejected without returning displayable data")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("credential is present in the returned error")
			}
		})
	}
}

func TestRBACManifestGrantsEveryRequiredPermission(t *testing.T) {
	granted := map[Permission]bool{}
	for _, doc := range strings.Split(RBACManifest(), "\n---\n") {
		var obj struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Rules []struct {
				APIGroups []string `json:"apiGroups"`
				Resources []string `json:"resources"`
				Verbs     []string `json:"verbs"`
			} `json:"rules"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatalf("manifest is not valid YAML: %v\n%s", err, doc)
		}
		if obj.Metadata.Name != "opengent-platform" {
			continue
		}
		ns := ""
		if obj.Kind == "Role" {
			ns = obj.Metadata.Namespace
		}
		for _, r := range obj.Rules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					for _, v := range r.Verbs {
						granted[Permission{Group: g, Resource: res, Verb: v, Namespace: ns}] = true
					}
				}
			}
		}
	}
	for _, p := range RequiredPermissions() {
		if !granted[p] {
			t.Errorf("manifest does not grant %s", p)
		}
	}
	for _, kind := range []string{"kind: CustomResourceDefinition", "name: " + TunnelServiceAccount, "name: " + EgressServiceAccount} {
		if !strings.Contains(RBACManifest(), kind) {
			t.Errorf("manifest lacks %q", kind)
		}
	}
	if strings.Contains(RBACManifest(), "\"*\"") {
		t.Error("the manifest must not use wildcards")
	}
}

type checkServerOpts struct {
	version     string
	headers     http.Header
	ssarAllowed func(*authorizationv1.ResourceAttributes) bool
	onSSAR      func(http.ResponseWriter, *http.Request) bool
	onSAR       func(http.ResponseWriter, *authorizationv1.SubjectAccessReview) bool
	storageJSON string
	runtimeJSON string
	defaultList bool
}

func newCheckTestServer(t *testing.T, opts checkServerOpts) (*rest.Config, string) {
	t.Helper()
	version := opts.version
	if version == "" {
		version = `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for k, vals := range opts.headers {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, version)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			if opts.onSSAR != nil && opts.onSSAR(w, r) {
				return
			}
			var review authorizationv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				t.Errorf("decode review (%s): %v", r.Header.Get("Content-Type"), err)
			}
			if opts.ssarAllowed != nil {
				review.Status.Allowed = opts.ssarAllowed(review.Spec.ResourceAttributes)
			} else {
				review.Status.Allowed = true
			}
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews") && opts.onSAR != nil:
			var review authorizationv1.SubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				t.Errorf("decode review: %v", err)
			}
			if opts.onSAR(w, &review) {
				return
			}
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case opts.storageJSON != "" && strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_, _ = io.WriteString(w, opts.storageJSON)
		case opts.runtimeJSON != "" && strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
			_, _ = io.WriteString(w, opts.runtimeJSON)
		case opts.defaultList:
			_, _ = io.WriteString(w, `{"kind":"List","apiVersion":"v1","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	p, err := Parse(Credential{Kind: CredentialToken, APIServer: srv.URL, Token: "t0ken", CAPEM: caPEM}, false)
	if err != nil {
		t.Fatal(err)
	}
	return p.Config, caPEM
}

func TestCheckListsMissingPermissions(t *testing.T) {
	var clusterRevoked atomic.Bool
	cfg, caPEM := newCheckTestServer(t, checkServerOpts{
		ssarAllowed: func(a *authorizationv1.ResourceAttributes) bool {
			if clusterRevoked.Load() {
				return a.Namespace == SystemNamespace
			}
			missing := (a.Resource == "daemonsets" && a.Verb == "create") || (a.Resource == "statefulsets" && a.Verb == "delete")
			return !missing
		},
		storageJSON: `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[{"metadata":{"name":"local-path"},"provisioner":"x"}]}`,
		runtimeJSON: `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[{"metadata":{"name":"gvisor"},"handler":"runsc"}]}`,
	})
	res := Check(context.Background(), cfg, time.Now())
	if !res.Reachable || res.Version != "v1.31.2" || res.OK() {
		t.Fatalf("result: %+v", res)
	}
	want := []string{"delete statefulsets.apps", "create daemonsets.apps in " + SystemNamespace}
	if len(res.Missing) != 2 || res.Missing[0] != want[0] || res.Missing[1] != want[1] {
		t.Fatalf("missing = %v, want %v", res.Missing, want)
	}
	if len(res.StorageClasses) != 1 || res.RuntimeClasses[0] != "gvisor" {
		t.Fatalf("classes: %+v", res)
	}
	clusterRevoked.Store(true)
	revoked := Check(t.Context(), cfg, time.Now())
	if revoked.OK() || !slices.Contains(revoked.Missing, "create events") || !slices.Contains(revoked.Missing, "patch events") ||
		!slices.Contains(revoked.Missing, "delete statefulsets.apps") || slices.Contains(revoked.Missing, "create daemonsets.apps in "+SystemNamespace) {
		t.Fatalf("system Role must not mask a revoked ClusterRoleBinding: %+v", revoked)
	}
	bad, _ := Parse(Credential{Kind: CredentialToken, APIServer: "https://127.0.0.1:1", Token: "t", CAPEM: caPEM}, false)
	bad.Config.Timeout = 2 * time.Second
	if res := Check(context.Background(), bad.Config, time.Now()); res.Reachable || res.Error == "" {
		t.Fatalf("unreachable: %+v", res)
	}
}

func TestRBACManifestLetsTheTunnelStopInstances(t *testing.T) {
	rules := manifestRules(t, "ClusterRole", TunnelServiceAccount)
	if len(rules) == 0 {
		t.Fatal("no tunnel ClusterRole in the manifest")
	}
	for _, r := range rules {
		if slices.Contains(r.APIGroups, "") && slices.Contains(r.Resources, "pods") && slices.Contains(r.Verbs, "delete") {
			return
		}
	}
	t.Fatal("the tunnel ClusterRole cannot delete pods")
}

func TestRBACManifestGrantsBuildPermissions(t *testing.T) {
	type key struct{ sa, group, resource, verb string }
	granted := map[key]bool{}
	manifest := RBACManifest()
	for _, doc := range strings.Split(manifest, "\n---\n") {
		var obj struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Rules []struct {
				APIGroups []string `json:"apiGroups"`
				Resources []string `json:"resources"`
				Verbs     []string `json:"verbs"`
			} `json:"rules"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatal(err)
		}
		if obj.Kind != "Role" || obj.Metadata.Namespace != BuildNamespace {
			continue
		}
		for _, r := range obj.Rules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					for _, v := range r.Verbs {
						granted[key{obj.Metadata.Name, g, res, v}] = true
					}
				}
			}
		}
	}
	for _, k := range []key{
		{"opengent-platform", "", "pods", "create"},
		{"opengent-platform", "opengent.io", "imagebuilds/status", "update"},
		{"opengent-platform", "opengent.io", "imagebuilds", "delete"},
		{"opengent-platform", "opengent.io", "imagebuilds/finalizers", "update"},
		{TunnelServiceAccount, "opengent.io", "imagebuilds", "create"},
		{TunnelServiceAccount, "", "secrets", "create"},
		{TunnelServiceAccount, "", "secrets", "delete"},
		{TunnelServiceAccount, "", "pods/log", "get"},
	} {
		if !granted[k] {
			t.Errorf("manifest does not grant %+v in %s", k, BuildNamespace)
		}
	}
	if granted[key{TunnelServiceAccount, "", "pods", "create"}] {
		t.Error("the tunnel must not create pods: the reconciler does")
	}
	for _, want := range []string{"name: imagebuilds.opengent.io", "name: " + BuildNamespace} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest lacks %q", want)
		}
	}
	for _, p := range RequiredPermissions() {
		if strings.HasPrefix(p.Resource, "imagebuilds") || p.Namespace == BuildNamespace {
			t.Errorf("build permissions must not be part of the health check: %s", p)
		}
	}
}

type manifestRule struct {
	APIGroups     []string `json:"apiGroups"`
	Resources     []string `json:"resources"`
	ResourceNames []string `json:"resourceNames"`
	Verbs         []string `json:"verbs"`
}

func manifestRules(t *testing.T, kind, name string) []manifestRule {
	t.Helper()
	var out []manifestRule
	for _, doc := range strings.Split(RBACManifest(), "\n---\n") {
		var obj struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Rules []manifestRule `json:"rules"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatal(err)
		}
		if obj.Kind == kind && obj.Metadata.Name == name {
			out = append(out, obj.Rules...)
		}
	}
	return out
}

func TestRBACManifestSeparatesTunnelAndReconciler(t *testing.T) {
	for _, r := range manifestRules(t, "ClusterRole", TunnelServiceAccount) {
		for _, resource := range []string{"*", "agentinstances/status", "agentinstances/finalizers", "persistentvolumeclaims", "statefulsets"} {
			if slices.Contains(r.Resources, resource) {
				t.Errorf("tunnel granted platform resource %s", resource)
			}
		}
	}
	var identity bool
	for _, r := range manifestRules(t, "Role", TunnelServiceAccount) {
		if !slices.Contains(r.Resources, "secrets") || !slices.Contains(r.Verbs, "get") && !slices.Contains(r.Verbs, "list") && !slices.Contains(r.Verbs, "watch") {
			continue
		}
		if !slices.Equal(r.ResourceNames, []string{TunnelIdentity}) || !slices.Equal(r.Verbs, []string{"get", "patch"}) {
			t.Errorf("tunnel can read credentials outside its identity: %+v", r)
		}
		identity = true
	}
	if !identity {
		t.Fatal("tunnel cannot access its identity")
	}
	for resource, verbs := range map[string][]string{
		"agentinstances/status":  {"get", "update", "patch"},
		"persistentvolumeclaims": {"get", "list", "watch", "create", "patch"},
		"statefulsets":           {"get", "list", "watch"},
	} {
		for _, verb := range verbs {
			if !slices.ContainsFunc(RequiredPermissions(), func(p Permission) bool {
				return p.Resource == resource && p.Verb == verb && p.Namespace == ""
			}) {
				t.Errorf("platform check omits %s %s", verb, resource)
			}
		}
	}
}

func TestRBACManifestPlatformLeaderEventsAfterClusterRevocation(t *testing.T) {
	const platform = "opengent-platform"
	var bound, granted bool
	for _, doc := range strings.Split(RBACManifest(), "\n---\n") {
		var obj struct {
			rbacv1.RoleBinding
			Rules []manifestRule `json:"rules"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatal(err)
		}
		if obj.Name != platform {
			continue
		}
		switch obj.Kind {
		case "RoleBinding":
			if obj.Namespace == SystemNamespace {
				bound = obj.RoleRef == (rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: platform}) &&
					slices.Equal(obj.Subjects, []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: SystemNamespace, Name: platform}})
			}
		case "Role":
			for _, r := range obj.Rules {
				if !slices.Contains(r.Resources, "events") && !slices.Contains(r.Resources, "*") {
					continue
				}
				if obj.Namespace != SystemNamespace || !slices.Equal(r.APIGroups, []string{""}) ||
					!slices.Equal(r.Resources, []string{"events"}) || len(r.ResourceNames) != 0 ||
					!slices.Equal(r.Verbs, []string{"create", "patch"}) {
					t.Errorf("unexpected event permission in %s: %+v", obj.Namespace, r)
				}
				granted = true
			}
		}
	}
	if !bound || !granted {
		t.Fatalf("missing system Role for platform leader events: bound=%t granted=%t", bound, granted)
	}
}

func TestRBACManifestLetsTheTunnelWriteOnlyTheRegistrySecret(t *testing.T) {
	var secretRules []manifestRule
	for _, r := range manifestRules(t, "ClusterRole", TunnelServiceAccount) {
		if slices.Contains(r.Resources, "secrets") {
			secretRules = append(secretRules, r)
		}
	}
	if len(secretRules) != 1 {
		t.Fatalf("tunnel ClusterRole secret rules = %+v, want exactly one", secretRules)
	}
	r := secretRules[0]
	if !slices.Equal(r.APIGroups, []string{""}) || !slices.Equal(r.Resources, []string{"secrets"}) ||
		!slices.Equal(r.ResourceNames, []string{RegistrySecretName}) || !slices.Equal(r.Verbs, []string{"create", "patch"}) {
		t.Fatalf("tunnel secret rule = %+v", r)
	}
	sar := false
	for _, r := range manifestRules(t, "ClusterRole", "opengent-platform") {
		if slices.Contains(r.APIGroups, "authorization.k8s.io") && slices.Contains(r.Resources, "subjectaccessreviews") {
			sar = slices.Equal(r.Verbs, []string{"create"})
		}
	}
	if !sar {
		t.Fatal("the platform ClusterRole must be able to create subjectaccessreviews")
	}
	for _, p := range RequiredPermissions() {
		if p.Resource == "subjectaccessreviews" {
			t.Fatalf("the subject access review permission must not be part of the health check: %s", p)
		}
	}
}

func TestRBACManifestGrantsEphemeralPodCreateWithoutHealthCheckRegression(t *testing.T) {
	platformPodsCreate := false
	for _, r := range manifestRules(t, "ClusterRole", "opengent-platform") {
		if slices.Contains(r.APIGroups, "") && slices.Contains(r.Resources, "pods") && slices.Contains(r.Verbs, "create") {
			platformPodsCreate = true
		}
	}
	if !platformPodsCreate {
		t.Fatal("opengent-platform ClusterRole must grant pods create for ephemeral instances")
	}
	for _, r := range manifestRules(t, "ClusterRole", TunnelServiceAccount) {
		if slices.Contains(r.APIGroups, "") && slices.Contains(r.Resources, "pods") && slices.Contains(r.Verbs, "create") {
			t.Fatal("tunnel ClusterRole must not grant pods create")
		}
	}
	for _, p := range RequiredPermissions() {
		if p.Group == "" && p.Resource == "pods" && p.Verb == "create" {
			t.Fatalf("cluster-wide pods create must remain optional so older Mode B manifests stay healthy: %s", p)
		}
	}
}

func TestCheckWarnsWhenTheTunnelCannotWriteTheRegistrySecret(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		allowed func(verb string) bool
		warn    bool
	}{
		{"granted", http.StatusCreated, func(string) bool { return true }, false},
		{"patch denied", http.StatusCreated, func(v string) bool { return v != "patch" }, true},
		{"old manifest", http.StatusForbidden, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reviews []authorizationv1.SubjectAccessReviewSpec
			cfg, _ := newCheckTestServer(t, checkServerOpts{
				onSAR: func(w http.ResponseWriter, review *authorizationv1.SubjectAccessReview) bool {
					if tc.status == http.StatusForbidden {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,`+
							`"message":"subjectaccessreviews.authorization.k8s.io is forbidden"}`)
						return true
					}
					reviews = append(reviews, review.Spec)
					review.Status.Allowed = tc.allowed(review.Spec.ResourceAttributes.Verb)
					review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(review)
					return true
				},
				storageJSON: `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[]}`,
				runtimeJSON: `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[]}`,
			})
			res := Check(context.Background(), cfg, time.Now())
			if !res.OK() {
				t.Fatalf("warnings must not make the credential unhealthy: %+v", res)
			}
			if got := len(res.Warnings) == 1 && res.Warnings[0].Code == WarningCustomImagePullSecret &&
				strings.Contains(res.Warnings[0].Message, RegistrySecretName); got != tc.warn {
				t.Fatalf("warnings = %+v, want warning %v", res.Warnings, tc.warn)
			}
			if tc.warn {
				if codes := res.WarningCodes(); !slices.Equal(codes, []string{WarningCustomImagePullSecret}) {
					t.Fatalf("codes = %v", codes)
				}
				return
			}
			for _, s := range reviews {
				a := s.ResourceAttributes
				if s.User != TunnelServiceAccountUser || a.Resource != "secrets" || a.Name != RegistrySecretName || a.Namespace != "" {
					t.Fatalf("review = %+v %+v", s, a)
				}
			}
			if len(reviews) != 2 {
				t.Fatalf("reviews = %d, want create and patch", len(reviews))
			}
		})
	}
}

func TestParseRejectsQueryFragmentAndReportsFieldErrors(t *testing.T) {
	ca := "certificate-authority-data: LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tCi0tLS0tRU5EIENFUlRJRklDQVRFLS0tLS0K"
	p, err := Parse(Credential{
		Kind: CredentialToken, APIServer: "https://rancher.example.com/k8s/clusters/c-123", Token: "secret-token-9876", CAPEM: "-----BEGIN CERTIFICATE-----",
	}, false)
	if err != nil || p.APIServer != "https://rancher.example.com/k8s/clusters/c-123" {
		t.Fatalf("valid path prefix should be preserved: %+v %v", p, err)
	}
	exact512 := "https://k8s.example.com/" + strings.Repeat("a", MaxAPIServerChars-len("https://k8s.example.com/"))
	if utf8.RuneCountInString(exact512) != 512 {
		t.Fatalf("expected 512-char URL, got %d", utf8.RuneCountInString(exact512))
	}
	if _, err := Parse(Credential{Kind: CredentialToken, APIServer: exact512, Token: "t", CAPEM: "ca"}, false); err != nil {
		t.Fatalf("512-char api_server should be accepted per OpenAPI contract, got %v", err)
	}
	multibyte220 := "https://k8s.example/" + strings.Repeat("界", 200)
	if utf8.RuneCountInString(multibyte220) != 220 || len(multibyte220) <= MaxAPIServerChars {
		t.Fatalf("unexpected multibyte220 dimensions: chars=%d bytes=%d", utf8.RuneCountInString(multibyte220), len(multibyte220))
	}
	if _, err := Parse(Credential{Kind: CredentialToken, APIServer: multibyte220, Token: "t", CAPEM: "ca"}, false); err != nil {
		t.Fatalf("220-char multibyte token api_server should be accepted, got %v", err)
	}
	if _, err := Parse(Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig(multibyte220, ca, "token: t")}, false); err != nil {
		t.Fatalf("220-char multibyte kubeconfig server should be accepted, got %v", err)
	}
	multibyte512 := "https://k8s.example/" + strings.Repeat("界", MaxAPIServerChars-utf8.RuneCountInString("https://k8s.example/"))
	if utf8.RuneCountInString(multibyte512) != 512 {
		t.Fatalf("expected 512-char multibyte URL, got %d", utf8.RuneCountInString(multibyte512))
	}
	if _, err := Parse(Credential{Kind: CredentialToken, APIServer: multibyte512, Token: "t", CAPEM: "ca"}, false); err != nil {
		t.Fatalf("512-char multibyte api_server should be accepted, got %v", err)
	}
	if _, err := Parse(Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig(multibyte512, ca, "token: t")}, false); err != nil {
		t.Fatalf("512-char multibyte kubeconfig server should be accepted, got %v", err)
	}
	if pTok, err := Parse(Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com/v1 ", Token: "t", CAPEM: "ca"}, false); err != nil || pTok.APIServer != "https://k8s.example.com/v1" {
		t.Fatalf("token api_server trailing space should trim cleanly: %+v %v", pTok, err)
	}
	if pKC, err := Parse(Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig(`"https://k8s.example.com/v1 "`, ca, "token: t")}, false); err != nil || pKC.APIServer != "https://k8s.example.com/v1" {
		t.Fatalf("kubeconfig server trailing space should trim cleanly without %%20: %+v %v", pKC, err)
	}

	cases := []struct {
		name      string
		cred      Credential
		wantField string
	}{
		{"token api_server with query", Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com:6443?token=leak", Token: "t", CAPEM: "ca"}, "api_server"},
		{"token api_server with fragment", Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com:6443#frag", Token: "t", CAPEM: "ca"}, "api_server"},
		{"kubeconfig server with query", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://k8s.example.com:6443?token=leak", ca, "token: t")}, "kubeconfig"},
		{"kubeconfig server with path and query", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig("https://rancher.example.com/k8s/clusters/c-123?token=leak", ca, "token: t")}, "kubeconfig"},
		{"missing ca_pem", Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com:6443", Token: "t"}, "ca_pem"},
		{"missing token", Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com:6443", CAPEM: "ca"}, "token"},
		{"oversized kubeconfig", Credential{Kind: CredentialKubeconfig, Kubeconfig: strings.Repeat("a", MaxKubeconfigChars+1)}, "kubeconfig"},
		{"oversized api_server 513", Credential{Kind: CredentialToken, APIServer: exact512 + "b", Token: "t", CAPEM: "ca"}, "api_server"},
		{"oversized token api_server 512+space", Credential{Kind: CredentialToken, APIServer: exact512 + " ", Token: "t", CAPEM: "ca"}, "api_server"},
		{"oversized kubeconfig server 512+space", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig(`"`+exact512+` "`, ca, "token: t")}, "kubeconfig"},
		{"oversized multibyte api_server 513", Credential{Kind: CredentialToken, APIServer: multibyte512 + "界", Token: "t", CAPEM: "ca"}, "api_server"},
		{"oversized multibyte kubeconfig server 513", Credential{Kind: CredentialKubeconfig, Kubeconfig: kubeconfig(multibyte512+"界", ca, "token: t")}, "kubeconfig"},
		{"oversized ca_pem", Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com", Token: "t", CAPEM: strings.Repeat("a", MaxCAPEMChars+1)}, "ca_pem"},
		{"oversized token", Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com", Token: strings.Repeat("a", MaxTokenChars+1), CAPEM: "ca"}, "token"},
		{"unknown kind", Credential{Kind: "password"}, "kind"},
		{"insecure in prod", Credential{Kind: CredentialToken, APIServer: "https://k8s.example.com", Token: "t", Insecure: true}, "insecure_skip_tls_verify"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.cred, false)
			var fe *CredentialFieldError
			if !errors.As(err, &fe) || fe.Field != tc.wantField {
				t.Fatalf("Parse() err = %v (field=%v), want field %q", err, fe, tc.wantField)
			}
		})
	}
}

func TestCheckRejectsRedirectsAndIgnoresEnvProxy(t *testing.T) {
	const bearerToken = "super-secret-sa-token-xyz123"
	var leakedAuth string
	var sinkHits int
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sinkHits++
		leakedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: redirector.Certificate().Raw})

	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	p, err := Parse(Credential{Kind: CredentialToken, APIServer: redirector.URL, Token: bearerToken, CAPEM: string(caPEM)}, false)
	if err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), p.Config, time.Now())
	if res.Reachable || !strings.Contains(res.Error, "redirects are not allowed") {
		t.Fatalf("expected redirect rejection without reaching sink, got %+v", res)
	}
	if sinkHits != 0 || leakedAuth != "" {
		t.Fatalf("redirect target was hit (%d) or received Authorization %q", sinkHits, leakedAuth)
	}
}

func TestCheckSanitizesPermissionAndWarningErrors(t *testing.T) {
	const secret = "upstream-leaked-bearer-9999"
	for _, tc := range []struct {
		name     string
		failSSAR bool
		failSAR  bool
	}{
		{"required permission error sanitized", true, false},
		{"optional warning error sanitized", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := newCheckTestServer(t, checkServerOpts{
				onSSAR: func(w http.ResponseWriter, _ *http.Request) bool {
					if !tc.failSSAR {
						return false
					}
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":500,"message":"echo `+secret+`"}`)
					return true
				},
				onSAR: func(w http.ResponseWriter, review *authorizationv1.SubjectAccessReview) bool {
					if tc.failSAR {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":503,"message":"proxy echo `+secret+`"}`)
						return true
					}
					review.Status.Allowed = true
					return false
				},
				defaultList: true,
			})
			res := Check(context.Background(), cfg, time.Now())
			if tc.failSSAR {
				if res.OK() || !strings.Contains(res.Error, "HTTP 500") || strings.Contains(res.Error, secret) {
					t.Fatalf("expected sanitized HTTP 500 permission error without secret, got %+v", res)
				}
			}
			if tc.failSAR {
				if !res.OK() || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0].Message, "HTTP 503") || strings.Contains(res.Warnings[0].Message, secret) {
					t.Fatalf("expected sanitized HTTP 503 warning without secret, got %+v", res)
				}
			}
		})
	}
}

type spyWarningHandler struct {
	messages []string
}

func (s *spyWarningHandler) HandleWarningHeader(_ int, _ string, message string) {
	s.messages = append(s.messages, message)
}

func TestCheckSuppressesUpstreamHTTPWarningHeaders(t *testing.T) {
	spy := &spyWarningHandler{}
	rest.SetDefaultWarningHandler(spy)
	t.Cleanup(func() { rest.SetDefaultWarningHandler(rest.WarningLogger{}) })

	cfg, _ := newCheckTestServer(t, checkServerOpts{
		headers: http.Header{"Warning": {`299 - "upstream-warning-leaked-secret-token"`}},
		onSAR: func(_ http.ResponseWriter, review *authorizationv1.SubjectAccessReview) bool {
			review.Status.Allowed = false
			return false
		},
		defaultList: true,
	})
	res := Check(context.Background(), cfg, time.Now())
	if len(spy.messages) != 0 {
		t.Fatalf("HTTP Warning headers must never be forwarded to default logger, got %v", spy.messages)
	}
	if !res.OK() || len(res.Warnings) != 1 || res.Warnings[0].Code != WarningCustomImagePullSecret {
		t.Fatalf("structured application warnings must still be preserved, got %+v", res)
	}
}

func TestParseBlocksLoopbackWhenEnabled(t *testing.T) {
	for _, raw := range []string{"https://127.0.0.1:8443", "https://localhost:6443", "https://[::1]:6443"} {
		_, err := ParseWithOptions(Credential{
			Kind: CredentialToken, APIServer: raw, Token: "t0ken", CAPEM: "-----BEGIN CERTIFICATE-----\nMII=\n-----END CERTIFICATE-----\n",
		}, ParseOptions{BlockLoopback: true})
		if err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Fatalf("ParseWithOptions(%s, BlockLoopback=true) err = %v, want loopback rejection", raw, err)
		}
	}
}

func TestCheckWarnsWhenPlatformCannotCreateEphemeralPods(t *testing.T) {
	cfg, _ := newCheckTestServer(t, checkServerOpts{
		version: `{"gitVersion":"v1.36.0"}`,
		ssarAllowed: func(ra *authorizationv1.ResourceAttributes) bool {
			return ra == nil || ra.Group != "" || ra.Resource != "pods" || ra.Verb != "create" || ra.Namespace != ""
		},
		onSAR: func(_ http.ResponseWriter, review *authorizationv1.SubjectAccessReview) bool {
			review.Status.Allowed = true
			return false
		},
		defaultList: true,
	})
	res := Check(context.Background(), cfg, time.Now())
	if !res.OK() {
		t.Fatalf("missing ephemeral pods create must not fail Check.OK(), got %+v", res)
	}
	if !slices.Equal(res.WarningCodes(), []string{WarningEphemeralPodCreate}) {
		t.Fatalf("WarningCodes() = %v, want [%s]", res.WarningCodes(), WarningEphemeralPodCreate)
	}
}

func TestParseWithOptionsBlockPrivateRejectsPrivateAPIServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	p, err := ParseWithOptions(Credential{
		Kind:      CredentialToken,
		APIServer: "https://10.255.255.1:6443",
		Token:     "t0ken",
		CAPEM:     string(caPEM),
	}, ParseOptions{BlockLoopback: true, BlockPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), p.Config, time.Now())
	if res.Reachable || res.Error != "cannot reach the API server: destination address is not allowed" {
		t.Fatalf("private k8s check with BlockPrivate=true got %+v, want destination address is not allowed", res)
	}
}

func TestCheckVersionValidationAndCancellation(t *testing.T) {
	t.Run("malformed version payload rejected", func(t *testing.T) {
		cfg, _ := newCheckTestServer(t, checkServerOpts{
			version: `{"major":{},"gitVersion":"v1.31.2"}`,
		})
		res := Check(context.Background(), cfg, time.Now())
		if res.Reachable || res.Version != "" || res.Error == "" {
			t.Fatalf("malformed /version payload must fail Check, got %+v", res)
		}
	})

	t.Run("http 500 version response rejected", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"message":"internal boom"}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		cfg := &rest.Config{Host: srv.URL, BearerToken: "tok", TLSClientConfig: rest.TLSClientConfig{CAData: caPEM}}
		res := Check(context.Background(), cfg, time.Now())
		if res.Reachable || res.Error == "" {
			t.Fatalf("500 /version response must fail Check, got %+v", res)
		}
	})

	t.Run("canceled context aborts hanging version check promptly", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				select {
				case started <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()
		defer close(release)
		caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		cfg := &rest.Config{Host: srv.URL, BearerToken: "tok", TLSClientConfig: rest.TLSClientConfig{CAData: caPEM}}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan CheckResult, 1)
		start := time.Now()
		go func() {
			done <- Check(ctx, cfg, time.Now())
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("Check did not reach /version")
		}
		cancel()
		select {
		case res := <-done:
			if res.Reachable {
				t.Fatalf("canceled Check must not report Reachable: %+v", res)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("canceled Check took too long: %v", elapsed)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Check ignored context cancellation on /version")
		}
	})
}

func TestCheckParallelDeterministicOrdering(t *testing.T) {
	perms := RequiredPermissions()
	deniedIdx := []int{0, 17, 42, 65, 91, len(perms) - 1}
	wantMissing := make([]string, len(deniedIdx))
	permIndex := make(map[Permission]int, len(perms))
	for i, p := range perms {
		permIndex[p] = i
	}
	deniedSet := make(map[int]bool, len(deniedIdx))
	for i, idx := range deniedIdx {
		deniedSet[idx] = true
		wantMissing[i] = perms[idx].String()
	}

	var rpcs atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpcs.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authorizationv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			ra := review.Spec.ResourceAttributes
			resName := ra.Resource
			if ra.Subresource != "" {
				resName += "/" + ra.Subresource
			}
			if ra.Group == "" && resName == "pods" && ra.Verb == "create" && ra.Namespace == "" {
				review.Status.Allowed = false
			} else if idx, ok := permIndex[Permission{Group: ra.Group, Resource: resName, Verb: ra.Verb, Namespace: ra.Namespace}]; ok {
				if delay := time.Duration((len(perms)-idx)/18) * time.Millisecond; delay > 0 {
					time.Sleep(delay)
				}
				review.Status.Allowed = !deniedSet[idx]
			} else {
				review.Status.Allowed = true
			}
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			var review authorizationv1.SubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			time.Sleep(4 * time.Millisecond)
			review.Status.Allowed = review.Spec.ResourceAttributes.Verb != "patch"
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_, _ = io.WriteString(w, `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[{"metadata":{"name":"z-sc"}},{"metadata":{"name":"a-sc"}},{"metadata":{"name":"m-sc"}}]}`)
		case strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
			_, _ = io.WriteString(w, `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[{"metadata":{"name":"runc"}},{"metadata":{"name":"gvisor"}},{"metadata":{"name":"kata"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	parsed, err := Parse(Credential{Kind: CredentialToken, APIServer: srv.URL, Token: "order-token-1234", CAPEM: caPEM}, false)
	if err != nil {
		t.Fatal(err)
	}

	wantRPCs := int64(1 + len(perms) + len(tunnelRegistrySecretRule.verbs) + 1 + 2)
	for run := range 30 {
		rpcs.Store(0)
		res := Check(context.Background(), parsed.Config, time.Now())
		if !res.Reachable || res.Error != "" {
			t.Fatalf("run %d unexpected check error: %+v", run, res)
		}
		if rpcs.Load() != wantRPCs {
			t.Fatalf("run %d executed %d RPCs, want %d", run, rpcs.Load(), wantRPCs)
		}
		if !slices.Equal(res.Missing, wantMissing) {
			t.Fatalf("run %d missing = %v, want %v", run, res.Missing, wantMissing)
		}
		if len(res.Warnings) != 2 || res.Warnings[0].Code != WarningCustomImagePullSecret || res.Warnings[1].Code != WarningEphemeralPodCreate {
			t.Fatalf("run %d warnings = %+v, want [%s, %s]", run, res.Warnings, WarningCustomImagePullSecret, WarningEphemeralPodCreate)
		}
		if !slices.Equal(res.StorageClasses, []string{"a-sc", "m-sc", "z-sc"}) {
			t.Fatalf("run %d storage classes = %v", run, res.StorageClasses)
		}
		if !slices.Equal(res.RuntimeClasses, []string{"gvisor", "kata", "runc"}) {
			t.Fatalf("run %d runtime classes = %v", run, res.RuntimeClasses)
		}
	}
}

func TestCheckSingleSSARErrorAbortsSiblingsAndPreservesRealError(t *testing.T) {
	perms := RequiredPermissions()
	targetIdx := 25
	targetPerm := perms[targetIdx]
	release := make(chan struct{})

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authorizationv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			ra := review.Spec.ResourceAttributes
			resName := ra.Resource
			if ra.Subresource != "" {
				resName += "/" + ra.Subresource
			}
			if ra.Group == targetPerm.Group && resName == targetPerm.Resource && ra.Verb == targetPerm.Verb && ra.Namespace == targetPerm.Namespace {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":500,"message":"boom"}`)
				return
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer func() {
		close(release)
		srv.Close()
	}()

	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	parsed, err := Parse(Credential{Kind: CredentialToken, APIServer: srv.URL, Token: "err-token-1234", CAPEM: caPEM}, false)
	if err != nil {
		t.Fatal(err)
	}

	wantErr := "permission check failed (" + targetPerm.String() + "): API server returned HTTP 500"
	for run := range 30 {
		start := time.Now()
		res := Check(context.Background(), parsed.Config, time.Now())
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("run %d Check took too long to abort siblings after SSAR error: %v", run, elapsed)
		}
		if !res.Reachable || res.OK() {
			t.Fatalf("run %d expected reachable error result, got %+v", run, res)
		}
		if res.Error != wantErr {
			t.Fatalf("run %d res.Error = %q, want %q", run, res.Error, wantErr)
		}
		if len(res.Missing) != 0 || len(res.Warnings) != 0 || len(res.StorageClasses) != 0 || len(res.RuntimeClasses) != 0 {
			t.Fatalf("run %d errored Check must not populate partial missing/warnings/classes: %+v", run, res)
		}
	}
}

func TestFirstPermCheckErrorMatrix(t *testing.T) {
	http500 := errors.New("http 500")
	http503 := errors.New("http 503")

	parentCanceled, cancelParent := context.WithCancel(context.Background())
	cancelParent()

	for _, tc := range []struct {
		name      string
		parentCtx context.Context
		outcomes  []permCheckOutcome
		wantIdx   int
		wantErr   error
	}{
		{
			name:      "all done without errors",
			parentCtx: context.Background(),
			outcomes:  []permCheckOutcome{{done: true}, {done: true, missing: true}},
			wantIdx:   -1,
		},
		{
			name:      "real error beats earlier sibling cancel",
			parentCtx: context.Background(),
			outcomes: []permCheckOutcome{
				{done: true, err: context.Canceled, primary: false},
				{done: true, err: http500, primary: true},
				{done: false},
			},
			wantIdx: 1,
			wantErr: http500,
		},
		{
			name:      "real error beats earlier sibling transport EOF",
			parentCtx: context.Background(),
			outcomes: []permCheckOutcome{
				{done: true, err: io.EOF, primary: false},
				{done: true, err: http500, primary: true},
			},
			wantIdx: 1,
			wantErr: http500,
		},
		{
			name:      "lowest index primary error wins",
			parentCtx: context.Background(),
			outcomes: []permCheckOutcome{
				{done: true},
				{done: true, err: http500, primary: true},
				{done: true, err: http503, primary: true},
			},
			wantIdx: 1,
			wantErr: http500,
		},
		{
			name:      "deadline exceeded beats earlier sibling abort",
			parentCtx: context.Background(),
			outcomes: []permCheckOutcome{
				{done: true, err: context.Canceled, primary: false},
				{done: true, err: context.DeadlineExceeded, primary: true},
			},
			wantIdx: 1,
			wantErr: context.DeadlineExceeded,
		},
		{
			name:      "real error beats simultaneous parent cancel",
			parentCtx: parentCanceled,
			outcomes: []permCheckOutcome{
				{done: true, err: context.Canceled, primary: true},
				{done: true, err: http500, primary: true},
			},
			wantIdx: 1,
			wantErr: http500,
		},
		{
			name:      "parent cancel reports lowest canceled slot",
			parentCtx: parentCanceled,
			outcomes: []permCheckOutcome{
				{done: true},
				{done: true, err: context.Canceled, primary: true},
				{done: false},
			},
			wantIdx: 1,
			wantErr: context.Canceled,
		},
		{
			name:      "unexecuted slot under canceled parent never reports ok",
			parentCtx: parentCanceled,
			outcomes:  []permCheckOutcome{{done: false}, {done: false}},
			wantIdx:   0,
			wantErr:   context.Canceled,
		},
		{
			name:      "unexecuted slot under live parent never reports ok",
			parentCtx: context.Background(),
			outcomes:  []permCheckOutcome{{done: true}, {done: false}},
			wantIdx:   1,
			wantErr:   context.Canceled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idx, err := firstPermCheckError(tc.parentCtx, tc.outcomes)
			if idx != tc.wantIdx || !errors.Is(err, tc.wantErr) {
				t.Fatalf("firstPermCheckError() = (%d, %v), want (%d, %v)", idx, err, tc.wantIdx, tc.wantErr)
			}
		})
	}
}

type spyCloseIdleTransport struct {
	base           http.RoundTripper
	closeIdleCalls atomic.Int32
}

func (s *spyCloseIdleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return s.base.RoundTrip(req)
}

func (s *spyCloseIdleTransport) CloseIdleConnections() {
	s.closeIdleCalls.Add(1)
}

func TestCheckTransportCleanupAndWrapperUnwrap(t *testing.T) {
	t.Run("noRedirectRoundTripper unwraps for CloseIdleConnectionsFor", func(t *testing.T) {
		spy := &spyCloseIdleTransport{}
		rt := noRedirectRoundTripper{base: spy}
		utilnet.CloseIdleConnectionsFor(rt)
		if got := spy.closeIdleCalls.Load(); got != 1 {
			t.Fatalf("CloseIdleConnections calls = %d, want 1", got)
		}
	})

	t.Run("Check preserves caller-owned custom Transport", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/version":
				_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				var review authorizationv1.SelfSubjectAccessReview
				_ = json.NewDecoder(r.Body).Decode(&review)
				review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
				review.Status.Allowed = true
				_ = json.NewEncoder(w).Encode(review)
			case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
				var review authorizationv1.SubjectAccessReview
				_ = json.NewDecoder(r.Body).Decode(&review)
				review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
				review.Status.Allowed = true
				_ = json.NewEncoder(w).Encode(review)
			default:
				_, _ = io.WriteString(w, `{"kind":"List","apiVersion":"v1","items":[]}`)
			}
		}))
		defer srv.Close()
		defer srv.Client().CloseIdleConnections()

		spy := &spyCloseIdleTransport{base: srv.Client().Transport}
		cfg := &rest.Config{Host: srv.URL, BearerToken: "tok", Transport: spy}
		res := Check(context.Background(), cfg, time.Now())
		if !res.OK() {
			t.Fatalf("Check with custom transport failed: %+v", res)
		}
		if got := spy.closeIdleCalls.Load(); got != 0 {
			t.Fatalf("Check closed caller-owned custom transport %d times, want 0", got)
		}
	})

	t.Run("ownedConnTracker closes dialed connections and rejects late dials", func(t *testing.T) {
		dialStarted := make(chan struct{})
		allowDial := make(chan struct{})
		var lateServerConn net.Conn
		tracker := newOwnedConnTracker(func(_ context.Context, _, _ string) (net.Conn, error) {
			close(dialStarted)
			<-allowDial
			c1, c2 := net.Pipe()
			lateServerConn = c2
			return c1, nil
		})

		dialErrCh := make(chan error, 1)
		go func() {
			_, err := tracker.DialContext(context.Background(), "tcp", "127.0.0.1:443")
			dialErrCh <- err
		}()
		<-dialStarted
		tracker.CloseAll()
		close(allowDial)

		if err := <-dialErrCh; !errors.Is(err, net.ErrClosed) {
			t.Fatalf("late dial err = %v, want net.ErrClosed", err)
		}
		if lateServerConn == nil {
			t.Fatal("expected lateServerConn to be created")
		}
		defer func() { _ = lateServerConn.Close() }()
		if _, err := lateServerConn.Write([]byte("ping")); err == nil {
			t.Fatal("expected peer pipe conn to be closed immediately after late dial")
		}
		if _, err := tracker.DialContext(context.Background(), "tcp", "127.0.0.1:443"); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("post-close dial err = %v, want net.ErrClosed", err)
		}
	})

	t.Run("ephemeralHTTPClient tracks and closes custom Dial when Proxy is nil", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"opengent.io/v1alpha1","resources":[{"name":"imagebuilds","namespaced":true,"kind":"ImageBuild","verbs":["get","list","watch"]}]}`)
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()

		var dialCalls atomic.Int32
		baseDialer := &net.Dialer{Timeout: 5 * time.Second}
		caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		cfg := &rest.Config{
			Host:            srv.URL,
			BearerToken:     "tok",
			TLSClientConfig: rest.TLSClientConfig{CAData: caPEM},
			Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				dialCalls.Add(1)
				return baseDialer.DialContext(ctx, network, addr)
			},
		}

		before := baselineHTTPTransportGoroutines(t, 2*time.Second)
		hc, cleanup, err := ephemeralHTTPClient(cfg)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := hc.Get(srv.URL + "/apis/opengent.io/v1alpha1")
		if err != nil {
			cleanup()
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.ProtoMajor != 2 {
			cleanup()
			t.Fatalf("expected HTTP/2, got %s", resp.Proto)
		}
		if dialCalls.Load() == 0 {
			cleanup()
			t.Fatal("expected custom cfg.Dial to be invoked")
		}
		if live := countHTTPTransportGoroutines() - before; live < 1 {
			cleanup()
			t.Fatalf("expected live HTTP/2 transport goroutine before cleanup, got delta=%d", live)
		}
		cleanup()
		if delta := waitHTTPTransportGoroutineDelta(before, 2*time.Second); delta > 0 {
			t.Fatalf("ephemeralHTTPClient leaked %d HTTP transport goroutines for Proxy==nil && Dial!=nil", delta)
		}

		beforeCalls := baselineHTTPTransportGoroutines(t, 2*time.Second)
		for range 10 {
			ok, err := ImageBuildsInstalled(cfg)
			if err != nil || !ok {
				t.Fatalf("ImageBuildsInstalled(custom Dial, Proxy==nil) = (%v, %v)", ok, err)
			}
		}
		if delta := waitHTTPTransportGoroutineDelta(beforeCalls, 2*time.Second); delta > 0 {
			t.Fatalf("10 ImageBuildsInstalled(custom Dial, Proxy==nil) calls leaked %d HTTP transport goroutines", delta)
		}
	})
}
