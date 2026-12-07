package k8s

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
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

func TestCheckListsMissingPermissions(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authorizationv1.SelfSubjectAccessReview
			if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
				t.Errorf("decode review (%s): %v", r.Header.Get("Content-Type"), err)
			}
			a := review.Spec.ResourceAttributes
			missing := (a.Resource == "daemonsets" && a.Verb == "create") || (a.Resource == "statefulsets" && a.Verb == "delete")
			review.Status.Allowed = !missing
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_, _ = io.WriteString(w, `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[{"metadata":{"name":"local-path"},"provisioner":"x"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
			_, _ = io.WriteString(w, `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[{"metadata":{"name":"gvisor"},"handler":"runsc"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	p, err := Parse(Credential{Kind: CredentialToken, APIServer: srv.URL, Token: "t0ken", CAPEM: string(caPEM)}, false)
	if err != nil {
		t.Fatal(err)
	}
	res := Check(context.Background(), p.Config, time.Now())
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
	bad, _ := Parse(Credential{Kind: CredentialToken, APIServer: "https://127.0.0.1:1", Token: "t", CAPEM: string(caPEM)}, false)
	bad.Config.Timeout = 2 * time.Second
	if res := Check(context.Background(), bad.Config, time.Now()); res.Reachable || res.Error == "" {
		t.Fatalf("unreachable: %+v", res)
	}
}

func TestRBACManifestLetsTheTunnelStopInstances(t *testing.T) {
	for _, doc := range strings.Split(RBACManifest(), "\n---\n") {
		var obj struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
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
		if obj.Kind != "ClusterRole" || obj.Metadata.Name != TunnelServiceAccount {
			continue
		}
		for _, r := range obj.Rules {
			if slices.Contains(r.APIGroups, "") && slices.Contains(r.Resources, "pods") && slices.Contains(r.Verbs, "delete") {
				return
			}
		}
		t.Fatal("the tunnel ClusterRole cannot delete pods")
	}
	t.Fatal("no tunnel ClusterRole in the manifest")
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
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/version":
					_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
				case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
					var review authorizationv1.SelfSubjectAccessReview
					_ = json.NewDecoder(r.Body).Decode(&review)
					review.Status.Allowed = true
					review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
					_ = json.NewEncoder(w).Encode(review)
				case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
					if tc.status == http.StatusForbidden {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,`+
							`"message":"subjectaccessreviews.authorization.k8s.io is forbidden"}`)
						return
					}
					var review authorizationv1.SubjectAccessReview
					if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
						t.Errorf("decode review: %v", err)
					}
					reviews = append(reviews, review.Spec)
					review.Status.Allowed = tc.allowed(review.Spec.ResourceAttributes.Verb)
					review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(review)
				case strings.HasSuffix(r.URL.Path, "/storageclasses"):
					_, _ = io.WriteString(w, `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[]}`)
				case strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
					_, _ = io.WriteString(w, `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[]}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			p, err := Parse(Credential{Kind: CredentialToken, APIServer: srv.URL, Token: "t0ken", CAPEM: string(caPEM)}, false)
			if err != nil {
				t.Fatal(err)
			}
			res := Check(context.Background(), p.Config, time.Now())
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
