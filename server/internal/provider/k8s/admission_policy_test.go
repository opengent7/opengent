package k8s

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"cel.dev/cel-go/cel"
	celtypes "cel.dev/cel-go/common/types"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

type parsedPolicySet struct {
	policies map[string]admissionregistrationv1.ValidatingAdmissionPolicy
	bindings map[string]admissionregistrationv1.ValidatingAdmissionPolicyBinding
}

func parsePolicyYAML(t *testing.T, raw []byte) parsedPolicySet {
	t.Helper()
	set := parsedPolicySet{
		policies: map[string]admissionregistrationv1.ValidatingAdmissionPolicy{},
		bindings: map[string]admissionregistrationv1.ValidatingAdmissionPolicyBinding{},
	}
	for _, doc := range strings.Split(string(raw), "\n---") {
		trimmed := strings.TrimSpace(strings.TrimPrefix(doc, "---"))
		if trimmed == "" || !strings.Contains(trimmed, "apiVersion:") {
			continue
		}
		var hdr struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal([]byte(trimmed), &hdr); err != nil {
			t.Fatalf("parse YAML header: %v\n%s", err, trimmed)
		}
		switch hdr.Kind {
		case "ValidatingAdmissionPolicy":
			var p admissionregistrationv1.ValidatingAdmissionPolicy
			if err := yaml.Unmarshal([]byte(trimmed), &p); err != nil {
				t.Fatalf("unmarshal ValidatingAdmissionPolicy: %v", err)
			}
			set.policies[p.Name] = p
		case "ValidatingAdmissionPolicyBinding":
			var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
			if err := yaml.Unmarshal([]byte(trimmed), &b); err != nil {
				t.Fatalf("unmarshal ValidatingAdmissionPolicyBinding: %v", err)
			}
			set.bindings[b.Name] = b
		}
	}
	return set
}

func newAdmissionCELEnv(t *testing.T) *cel.Env {
	t.Helper()
	env, err := cel.NewEnv(
		cel.Variable("object", cel.DynType),
		cel.Variable("oldObject", cel.DynType),
		cel.Variable("request", cel.DynType),
	)
	if err != nil {
		t.Fatalf("create admission CEL env: %v", err)
	}
	return env
}

func compileCELBool(t *testing.T, env *cel.Env, expr string) cel.Program {
	t.Helper()
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		t.Fatalf("compile CEL %q: %v", expr, iss.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		t.Fatalf("build CEL program %q: %v", expr, err)
	}
	return prg
}

func evalBool(t *testing.T, prg cel.Program, vars map[string]any, label string) bool {
	t.Helper()
	out, _, err := prg.Eval(vars)
	if err != nil {
		t.Fatalf("eval CEL (%s): %v", label, err)
	}
	b, ok := out.Value().(bool)
	if !ok {
		t.Fatalf("eval CEL (%s): got non-bool %T (%v)", label, out.Value(), out.Value())
	}
	return b
}

func toCELObject(t *testing.T, obj any) any {
	t.Helper()
	if obj == nil {
		return celtypes.NullValue
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal CEL object: %v", err)
	}
	var m any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal CEL object: %v", err)
	}
	return m
}

func evalPolicy(t *testing.T, env *cel.Env, p admissionregistrationv1.ValidatingAdmissionPolicy, vars map[string]any) (matched, allowed bool, failedMsg string) {
	t.Helper()
	for _, mc := range p.Spec.MatchConditions {
		prg := compileCELBool(t, env, mc.Expression)
		if !evalBool(t, prg, vars, p.Name+"/matchCondition/"+mc.Name) {
			return false, true, ""
		}
	}
	for _, v := range p.Spec.Validations {
		prg := compileCELBool(t, env, v.Expression)
		if !evalBool(t, prg, vars, p.Name+"/validation/"+v.Message) {
			return true, false, v.Message
		}
	}
	return true, true, ""
}

func podFromRenderedInstance(t *testing.T, ephemeral bool, rc string, hostUsers *bool) *corev1.Pod {
	t.Helper()
	ai := sample()
	ai.Spec.Ephemeral = ephemeral
	ai.Spec.RuntimeClassName = rc
	ai.Spec.HostUsers = hostUsers
	out, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	if ephemeral {
		return out.Pod
	}
	return &corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      out.StatefulSet.Name + "-0",
			Namespace: out.StatefulSet.Namespace,
			Labels:    out.StatefulSet.Spec.Template.Labels,
		},
		Spec: out.StatefulSet.Spec.Template.Spec,
	}
}

func admissionRequest(username, operation, resource, namespace string) map[string]any {
	return map[string]any{
		"userInfo":  map[string]any{"username": username},
		"operation": operation,
		"namespace": namespace,
		"resource":  map[string]any{"resource": resource},
	}
}

func TestValidatingAdmissionPoliciesCELCompileEvaluateAndParity(t *testing.T) {
	repoRoot := filepath.Join("..", "..", "..", "..")
	apiRaw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "k8s", "admission-policies.yaml"))
	if err != nil {
		t.Fatalf("read admission-policies.yaml: %v", err)
	}
	staticRaw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "k8s", "admission-policies.static.yaml"))
	if err != nil {
		t.Fatalf("read admission-policies.static.yaml: %v", err)
	}

	apiSet := parsePolicyYAML(t, apiRaw)
	staticSet := parsePolicyYAML(t, staticRaw)

	// 1. Verify exact naming separation and parity between API manifest and KEP-5793 static manifest.
	apiGuard, ok := apiSet.policies["opengent-instance-guardrails"]
	if !ok {
		t.Fatal("missing opengent-instance-guardrails in admission-policies.yaml")
	}
	apiScope, ok := apiSet.policies["opengent-scope"]
	if !ok {
		t.Fatal("missing opengent-scope in admission-policies.yaml")
	}
	staticGuard, ok := staticSet.policies["opengent-instance-guardrails.static.k8s.io"]
	if !ok {
		t.Fatal("missing opengent-instance-guardrails.static.k8s.io in admission-policies.static.yaml")
	}
	staticScope, ok := staticSet.policies["opengent-scope.static.k8s.io"]
	if !ok {
		t.Fatal("missing opengent-scope.static.k8s.io in admission-policies.static.yaml")
	}
	if !reflect.DeepEqual(apiGuard.Spec, staticGuard.Spec) {
		t.Fatal("instance-guardrails spec drifted between admission-policies.yaml and admission-policies.static.yaml")
	}
	if !reflect.DeepEqual(apiScope.Spec, staticScope.Spec) {
		t.Fatal("scope spec drifted between admission-policies.yaml and admission-policies.static.yaml")
	}
	for _, set := range []parsedPolicySet{apiSet, staticSet} {
		for name := range set.policies {
			b, ok := set.bindings[name]
			if !ok || b.Spec.PolicyName != name {
				t.Fatalf("missing or mismatched binding for policy %q: %+v", name, b)
			}
		}
	}
	// Static manifest must exclusively use the KEP-5793 reserved suffix .static.k8s.io; API manifest must NOT.
	for name := range staticSet.policies {
		if !strings.HasSuffix(name, ".static.k8s.io") {
			t.Fatalf("static manifest policy %q must end with .static.k8s.io", name)
		}
	}
	for name := range apiSet.policies {
		if strings.HasSuffix(name, ".static.k8s.io") {
			t.Fatalf("API manifest policy %q must not use reserved .static.k8s.io suffix", name)
		}
	}

	env := newAdmissionCELEnv(t)

	// 2. Evaluate instance-guardrails matchConditions and allow/deny Pod matrix.
	t.Run("instance-guardrails matches og-* by namespace name and ignores other namespaces", func(t *testing.T) {
		pod := podFromRenderedInstance(t, false, "", nil)
		for _, ns := range []string{"og-abc-def", "og-01m53qq6ecc85a2rp0000000aa-01m53qq6ecc85a2rp0000000bb"} {
			matched, allowed, msg := evalPolicy(t, env, apiGuard, map[string]any{
				"object":    toCELObject(t, pod),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest("system:serviceaccount:opengent-system:opengent-operator", "CREATE", "pods", ns),
			})
			if !matched || !allowed {
				t.Fatalf("namespace %s: matched=%v allowed=%v msg=%q, want matched+allowed", ns, matched, allowed, msg)
			}
		}
		for _, ns := range []string{"opengent-builds", "opengent-system", "kube-system", "default"} {
			matched, _, _ := evalPolicy(t, env, apiGuard, map[string]any{
				"object":    toCELObject(t, pod),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest("system:serviceaccount:opengent-system:opengent-operator", "CREATE", "pods", ns),
			})
			if matched {
				t.Fatalf("non-instance namespace %s must not match instance-guardrails", ns)
			}
		}
	})

	t.Run("instance-guardrails allows all rendered OpenGent pod variants and default kubectl debug", func(t *testing.T) {
		f := false
		variants := []struct {
			name string
			pod  *corev1.Pod
			op   string
			res  string
		}{
			{"durable runc", podFromRenderedInstance(t, false, "", nil), "CREATE", "pods"},
			{"ephemeral runc", podFromRenderedInstance(t, true, "", nil), "CREATE", "pods"},
			{"durable gvisor", podFromRenderedInstance(t, false, "gvisor", nil), "CREATE", "pods"},
			{"durable runc hostUsers=false", podFromRenderedInstance(t, false, "", &f), "CREATE", "pods"},
			{"ephemeral runc hostUsers=false", podFromRenderedInstance(t, true, "", &f), "CREATE", "pods"},
		}
		debugPod := podFromRenderedInstance(t, false, "", nil)
		debugPod.Spec.EphemeralContainers = []corev1.EphemeralContainer{{
			EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debugger", Image: "busybox"},
		}}
		variants = append(variants, struct {
			name string
			pod  *corev1.Pod
			op   string
			res  string
		}{"default kubectl debug ephemeral container", debugPod, "UPDATE", "pods/ephemeralcontainers"})

		for _, tc := range variants {
			matched, allowed, msg := evalPolicy(t, env, apiGuard, map[string]any{
				"object":    toCELObject(t, tc.pod),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest("system:serviceaccount:kube-system:statefulset-controller", tc.op, tc.res, tc.pod.Namespace),
			})
			if !matched || !allowed {
				t.Fatalf("%s: matched=%v allowed=%v msg=%q, want allowed", tc.name, matched, allowed, msg)
			}
		}
	})

	t.Run("instance-guardrails denies unsafe pod mutations and bypasses", func(t *testing.T) {
		base := func() *corev1.Pod { return podFromRenderedInstance(t, true, "", nil) }
		cases := []struct {
			name   string
			mutate func(*corev1.Pod)
		}{
			{"hostNetwork", func(p *corev1.Pod) { p.Spec.HostNetwork = true }},
			{"hostPID", func(p *corev1.Pod) { p.Spec.HostPID = true }},
			{"hostIPC", func(p *corev1.Pod) { p.Spec.HostIPC = true }},
			{"automountServiceAccountToken omitted", func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = nil }},
			{"automountServiceAccountToken true", func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = ptr(true) }},
			{"hostPath volume", func(p *corev1.Pod) {
				p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{
					Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}},
				})
			}},
			{"projected serviceAccountToken bypass", func(p *corev1.Pod) {
				p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{
					Name: "tok",
					VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"}}},
					}},
				})
			}},
			{"pod seccomp Unconfined", func(p *corev1.Pod) {
				p.Spec.SecurityContext.SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined}
			}},
			{"privileged runtime container", func(p *corev1.Pod) {
				p.Spec.Containers[0].SecurityContext.Privileged = ptr(true)
			}},
			{"privileged init container", func(p *corev1.Pod) {
				p.Spec.InitContainers[0].SecurityContext.Privileged = ptr(true)
			}},
			{"kubectl debug sysadmin ephemeral container", func(p *corev1.Pod) {
				p.Spec.EphemeralContainers = []corev1.EphemeralContainer{{
					EphemeralContainerCommon: corev1.EphemeralContainerCommon{
						Name: "sysadmin", Image: "busybox",
						SecurityContext: &corev1.SecurityContext{Privileged: ptr(true)},
					},
				}}
			}},
			{"allowPrivilegeEscalation true", func(p *corev1.Pod) {
				p.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation = ptr(true)
			}},
			{"readOnlyRootFilesystem false", func(p *corev1.Pod) {
				p.Spec.Containers[0].SecurityContext.ReadOnlyRootFilesystem = ptr(false)
			}},
			{"hostPort on container", func(p *corev1.Pod) {
				p.Spec.Containers[0].Ports[0].HostPort = 8080
			}},
			{"container seccomp Unconfined", func(p *corev1.Pod) {
				p.Spec.Containers[0].SecurityContext.SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined}
			}},
			{"procMount Unmasked", func(p *corev1.Pod) {
				um := corev1.UnmaskedProcMount
				p.Spec.Containers[0].SecurityContext.ProcMount = &um
			}},
			{"disallowed capability SYS_MODULE", func(p *corev1.Pod) {
				p.Spec.Containers[0].SecurityContext.Capabilities.Add = append(p.Spec.Containers[0].SecurityContext.Capabilities.Add, "SYS_MODULE")
			}},
			{"missing drop ALL", func(p *corev1.Pod) {
				p.Spec.Containers[0].SecurityContext.Capabilities.Drop = nil
			}},
			{"ephemeral container disallowed capability SYS_ADMIN", func(p *corev1.Pod) {
				p.Spec.EphemeralContainers = []corev1.EphemeralContainer{{
					EphemeralContainerCommon: corev1.EphemeralContainerCommon{
						Name: "dbg", Image: "busybox",
						SecurityContext: &corev1.SecurityContext{
							Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_ADMIN"}},
						},
					},
				}}
			}},
		}
		for _, tc := range cases {
			p := base()
			tc.mutate(p)
			matched, allowed, _ := evalPolicy(t, env, apiGuard, map[string]any{
				"object":    toCELObject(t, p),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest("system:serviceaccount:opengent-system:opengent-operator", "CREATE", "pods", p.Namespace),
			})
			if !matched || allowed {
				t.Fatalf("case %q: matched=%v allowed=%v, want denied", tc.name, matched, allowed)
			}
		}
	})

	// 3. Evaluate scope matrix: 3 OpenGent SAs × namespaces × CREATE/UPDATE/DELETE + label tampering prevention.
	t.Run("scope policy allows legitimate operations and blocks escape or label tampering", func(t *testing.T) {
		nsRes, err := RenderNamespace(tenant, project, NamespaceQuota{})
		if err != nil {
			t.Fatal(err)
		}
		ogNS := nsRes.Namespace.Name
		sas := []string{
			"system:serviceaccount:opengent-system:opengent-operator",
			"system:serviceaccount:opengent-system:opengent-platform",
			"system:serviceaccount:opengent-system:opengent-tunnel",
		}
		// Non-OpenGent user does not match scope policy.
		if matched, _, _ := evalPolicy(t, env, apiScope, map[string]any{
			"object":    toCELObject(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kube-system"}}),
			"oldObject": celtypes.NullValue,
			"request":   admissionRequest("system:admin", "CREATE", "pods", "kube-system"),
		}); matched {
			t.Fatal("non-OpenGent user must not match opengent-scope")
		}

		for _, sa := range sas {
			// Allow CREATE rendered og-* namespace.
			if matched, allowed, msg := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, nsRes.Namespace),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest(sa, "CREATE", "namespaces", ""),
			}); !matched || !allowed {
				t.Fatalf("%s CREATE og-* namespace denied: %s", sa, msg)
			}
			// Allow idempotent UPDATE on og-* namespace.
			if matched, allowed, msg := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, nsRes.Namespace),
				"oldObject": toCELObject(t, nsRes.Namespace),
				"request":   admissionRequest(sa, "UPDATE", "namespaces", ""),
			}); !matched || !allowed {
				t.Fatalf("%s idempotent UPDATE og-* namespace denied: %s", sa, msg)
			}
			// Allow og-registry and *-bootstrap secrets (CREATE + DELETE with object=null).
			for _, secName := range []string{RegistrySecretName, "ins-01m53qq6ecc85a2rp0000000cc-bootstrap"} {
				sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secName, Namespace: ogNS}}
				if _, allowed, msg := evalPolicy(t, env, apiScope, map[string]any{
					"object":    toCELObject(t, sec),
					"oldObject": celtypes.NullValue,
					"request":   admissionRequest(sa, "CREATE", "secrets", ogNS),
				}); !allowed {
					t.Fatalf("%s CREATE %s denied: %s", sa, secName, msg)
				}
				if _, allowed, msg := evalPolicy(t, env, apiScope, map[string]any{
					"object":    celtypes.NullValue,
					"oldObject": toCELObject(t, sec),
					"request":   admissionRequest(sa, "DELETE", "secrets", ogNS),
				}); !allowed {
					t.Fatalf("%s DELETE %s with object=null denied: %s", sa, secName, msg)
				}
			}
			// Allow opengent-system and opengent-builds resources.
			for _, sysNS := range []string{SystemNamespace, BuildNamespace} {
				cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: sysNS}}
				if _, allowed, msg := evalPolicy(t, env, apiScope, map[string]any{
					"object":    toCELObject(t, cm),
					"oldObject": celtypes.NullValue,
					"request":   admissionRequest(sa, "CREATE", "configmaps", sysNS),
				}); !allowed {
					t.Fatalf("%s CREATE in %s denied: %s", sa, sysNS, msg)
				}
			}

			// Deny: pod/secret in kube-system, arbitrary secret in og-*.
			if _, allowed, _ := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "evil", Namespace: "kube-system"}}),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest(sa, "CREATE", "pods", "kube-system"),
			}); allowed {
				t.Fatalf("%s CREATE pod in kube-system must be denied", sa)
			}
			if _, allowed, _ := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "other-secret", Namespace: ogNS}}),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest(sa, "CREATE", "secrets", ogNS),
			}); allowed {
				t.Fatalf("%s CREATE arbitrary secret in og-* must be denied", sa)
			}

			// Deny: CREATE og-* namespace with privileged PSA or missing labels.
			badCreateNS := nsRes.Namespace.DeepCopy()
			badCreateNS.Labels["pod-security.kubernetes.io/enforce"] = "privileged"
			if _, allowed, _ := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, badCreateNS),
				"oldObject": celtypes.NullValue,
				"request":   admissionRequest(sa, "CREATE", "namespaces", ""),
			}); allowed {
				t.Fatalf("%s CREATE og-* namespace with enforce=privileged must be denied", sa)
			}

			// Deny: UPDATE og-* namespace removing tenant-id OR downgrading PSA enforce to privileged OR tampering enforce-version.
			tamperRemoveTenant := nsRes.Namespace.DeepCopy()
			delete(tamperRemoveTenant.Labels, LabelTenant)
			if _, allowed, _ := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, tamperRemoveTenant),
				"oldObject": toCELObject(t, nsRes.Namespace),
				"request":   admissionRequest(sa, "UPDATE", "namespaces", ""),
			}); allowed {
				t.Fatalf("%s UPDATE og-* removing tenant-id must be denied", sa)
			}

			tamperPSA := nsRes.Namespace.DeepCopy()
			tamperPSA.Labels["pod-security.kubernetes.io/enforce"] = "privileged"
			if _, allowed, _ := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, tamperPSA),
				"oldObject": toCELObject(t, nsRes.Namespace),
				"request":   admissionRequest(sa, "UPDATE", "namespaces", ""),
			}); allowed {
				t.Fatalf("%s UPDATE og-* downgrading PSA enforce to privileged must be denied", sa)
			}

			tamperAddPSAVersion := nsRes.Namespace.DeepCopy()
			tamperAddPSAVersion.Labels["pod-security.kubernetes.io/enforce-version"] = "v1.24"
			if _, allowed, _ := evalPolicy(t, env, apiScope, map[string]any{
				"object":    toCELObject(t, tamperAddPSAVersion),
				"oldObject": toCELObject(t, nsRes.Namespace),
				"request":   admissionRequest(sa, "UPDATE", "namespaces", ""),
			}); allowed {
				t.Fatalf("%s UPDATE og-* injecting pod-security.kubernetes.io/enforce-version must be denied", sa)
			}
		}
	})

	// 4. Verify Helm chart rendered policies (builds on & off) compile, stay in sync, and never collide with API/static names.
	t.Run("helm template admission policies parity and builds.enabled toggle", func(t *testing.T) {
		helmBin, err := exec.LookPath("helm")
		if err != nil {
			t.Skip("helm binary not in PATH")
		}
		chartDir := filepath.Join(repoRoot, "deploy", "helm", "opengent-operator")
		renderHelm := func(buildsEnabled string) parsedPolicySet {
			out, err := exec.Command(helmBin, "template", "opengent-operator", chartDir, //nolint:gosec // test-owned chart args
				"--namespace", SystemNamespace,
				"--set", "admissionPolicies.enabled=true",
				"--set", "builds.enabled="+buildsEnabled,
				"--set", "registration.existingSecret=reg-token",
			).CombinedOutput()
			if err != nil {
				t.Fatalf("helm template (builds=%s): %v\n%s", buildsEnabled, err, out)
			}
			return parsePolicyYAML(t, out)
		}
		helmBuildsOn := renderHelm("true")
		helmBuildsOff := renderHelm("false")

		for _, set := range []parsedPolicySet{helmBuildsOn, helmBuildsOff} {
			for name := range set.policies {
				if _, clash := apiSet.policies[name]; clash {
					t.Fatalf("Helm policy name %q collides with deploy/k8s/admission-policies.yaml", name)
				}
				if _, clash := staticSet.policies[name]; clash {
					t.Fatalf("Helm policy name %q collides with deploy/k8s/admission-policies.static.yaml", name)
				}
			}
			hg, ok := set.policies["opengent-operator-instance-guardrails"]
			if !ok {
				t.Fatal("missing Helm policy opengent-operator-instance-guardrails")
			}
			if !reflect.DeepEqual(hg.Spec, apiGuard.Spec) {
				t.Fatal("Helm instance-guardrails spec drifted from deploy/k8s/admission-policies.yaml")
			}
		}

		// With builds.enabled=false, Helm scope policy MUST deny writes in opengent-builds; with builds.enabled=true, allow them.
		buildPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "bld-1", Namespace: BuildNamespace}}
		vars := map[string]any{
			"object":    toCELObject(t, buildPod),
			"oldObject": celtypes.NullValue,
			"request":   admissionRequest("system:serviceaccount:opengent-system:opengent-operator", "CREATE", "pods", BuildNamespace),
		}
		if _, allowed, msg := evalPolicy(t, env, helmBuildsOn.policies["opengent-operator-scope"], vars); !allowed {
			t.Fatalf("Helm builds.enabled=true should allow opengent-builds pod, denied: %s", msg)
		}
		if _, allowed, _ := evalPolicy(t, env, helmBuildsOff.policies["opengent-operator-scope"], vars); allowed {
			t.Fatal("Helm builds.enabled=false must deny opengent-builds pod")
		}
	})
}

func TestAgentInstanceCRDEphemeralImmutabilityCEL(t *testing.T) {
	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema struct {
						Properties struct {
							Spec struct {
								XValidations []struct {
									Rule    string `json:"rule"`
									Message string `json:"message"`
								} `json:"x-kubernetes-validations"`
							} `json:"spec"`
						} `json:"properties"`
					} `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal([]byte(crdManifest), &crd); err != nil {
		t.Fatalf("unmarshal AgentInstance CRD: %v", err)
	}
	if len(crd.Spec.Versions) == 0 || len(crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties.Spec.XValidations) == 0 {
		t.Fatal("AgentInstance CRD missing spec x-kubernetes-validations for spec.ephemeral immutability")
	}
	rule := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties.Spec.XValidations[0].Rule

	env, err := cel.NewEnv(
		cel.Variable("self", cel.DynType),
		cel.Variable("oldSelf", cel.DynType),
	)
	if err != nil {
		t.Fatal(err)
	}
	prg := compileCELBool(t, env, rule)

	for _, tc := range []struct {
		name    string
		oldSpec map[string]any
		newSpec map[string]any
		wantOK  bool
	}{
		{"absent -> absent", map[string]any{}, map[string]any{}, true},
		{"absent -> false", map[string]any{}, map[string]any{"ephemeral": false}, true},
		{"false -> absent", map[string]any{"ephemeral": false}, map[string]any{}, true},
		{"false -> false", map[string]any{"ephemeral": false}, map[string]any{"ephemeral": false}, true},
		{"true -> true", map[string]any{"ephemeral": true}, map[string]any{"ephemeral": true}, true},
		{"absent -> true", map[string]any{}, map[string]any{"ephemeral": true}, false},
		{"false -> true", map[string]any{"ephemeral": false}, map[string]any{"ephemeral": true}, false},
		{"true -> false", map[string]any{"ephemeral": true}, map[string]any{"ephemeral": false}, false},
		{"true -> absent", map[string]any{"ephemeral": true}, map[string]any{}, false},
	} {
		got := evalBool(t, prg, map[string]any{"oldSelf": tc.oldSpec, "self": tc.newSpec}, tc.name)
		if got != tc.wantOK {
			t.Fatalf("CRD CEL transition %q = %v, want %v (rule: %s)", tc.name, got, tc.wantOK, rule)
		}
	}
}
