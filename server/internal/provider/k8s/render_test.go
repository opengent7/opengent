package k8s

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

var update = flag.Bool("update", false, "rewrite golden files")

const (
	tenant   = "tnt_01m53qq6ecc85a2rp0000000aa"
	project  = "prj_01m53qq6ecc85a2rp0000000bb"
	instance = "ins_01m53qq6ecc85a2rp0000000cc"
)

func sample() *v1alpha1.AgentInstance {
	return &v1alpha1.AgentInstance{
		TypeMeta:   metav1.TypeMeta{APIVersion: "opengent.io/v1alpha1", Kind: "AgentInstance"},
		ObjectMeta: metav1.ObjectMeta{Name: "ins-01m53qq6ecc85a2rp0000000cc", Namespace: "og-01m53qq6ecc85a2rp0000000aa-01m53qq6ecc85a2rp0000000bb"},
		Spec: v1alpha1.AgentInstanceSpec{ //nolint:gosec // BootstrapSecretName is a reference, not a credential
			InstanceID: instance, TenantID: tenant, ProjectID: project,
			Image:               "registry.example/opengent/runtime@sha256:" + strings.Repeat("a", 64),
			Resources:           v1alpha1.InstanceResources{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30},
			Running:             true,
			AttemptID:           "op_x.1",
			RuntimeClassName:    "gvisor",
			StorageClassName:    "local-path",
			StopGraceSeconds:    60,
			BootstrapSecretName: "ins-01m53qq6ecc85a2rp0000000cc-bootstrap",
			EgressProxy:         "10.43.0.53",
			ImagePullSecret:     RegistrySecretName,
		},
	}
}

func TestRenderInstanceGolden(t *testing.T) {
	out, err := RenderInstance(sample())
	if err != nil {
		t.Fatal(err)
	}
	ns, err := RenderNamespace(tenant, project, NamespaceQuota{Instances: 3, CPUMillis: 8000, MemoryBytes: 16 << 30, DiskBytes: 100 << 30})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := RenderRegistrySecret(tenant, project, "registry.example", "tnt_x.rrc_y", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	boot, err := RenderBootstrapSecret(tenant, project, instance, map[string]string{
		"OPENGENT_INSTANCE_ID": instance, "OPENGENT_PLATFORM_CA": "-----BEGIN CERTIFICATE-----",
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, obj := range []any{ns.Namespace, ns.ResourceQuota, reg, boot, out.PVC, out.Service, out.NetworkPolicy, out.StatefulSet} {
		b, err := yaml.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		buf.WriteString("---\n")
		buf.Write(b)
	}
	golden := filepath.Join("testdata", "instance.golden.yaml")
	if *update {
		if err := os.WriteFile(golden, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden) //nolint:gosec // fixed path under testdata
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(want, buf.Bytes()) {
		t.Fatalf("rendered resources differ from %s; run go test ./internal/provider/k8s -update and review the diff", golden)
	}
}

func TestNamesFitKubernetesLimits(t *testing.T) {
	ns, err := NamespaceName(tenant, project)
	if err != nil {
		t.Fatal(err)
	}
	if len(ns) > 63 || ns != strings.ToLower(ns) || strings.Contains(ns, "_") {
		t.Fatalf("namespace %q is not a valid DNS-1123 label", ns)
	}
	if name, err := InstanceName(instance); err != nil || name != "ins-01m53qq6ecc85a2rp0000000cc" {
		t.Fatalf("instance name = %q, %v", name, err)
	}
	for _, bad := range []struct{ id, prefix string }{
		{"tnt_SHORT", "tnt_"}, {"prj_01m53qq6ecc85a2rp0000000bb", "tnt_"}, {"tnt_01M53QQ6ECC85A2RP0000000AA", "tnt_"},
	} {
		if _, err := ulidOf(bad.id, bad.prefix); err == nil {
			t.Fatalf("%q accepted as %s ID", bad.id, bad.prefix)
		}
	}
}

func TestRenderFollowsTheDesiredState(t *testing.T) {
	ai := sample()
	ai.Spec.Running = false
	ai.Spec.RuntimeClassName, ai.Spec.EgressProxy, ai.Spec.StorageClassName = "", "", ""
	out, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	sts := out.StatefulSet
	if *sts.Spec.Replicas != 0 {
		t.Fatalf("stopped instance has %d replicas", *sts.Spec.Replicas)
	}
	pod := sts.Spec.Template.Spec
	if pod.RuntimeClassName != nil || pod.DNSConfig != nil || out.PVC.Spec.StorageClassName != nil {
		t.Fatalf("optional fields set without a value: runtimeClass=%v dns=%v storageClass=%v", pod.RuntimeClassName, pod.DNSConfig, out.PVC.Spec.StorageClassName)
	}
	c := pod.Containers[0].SecurityContext
	if *c.AllowPrivilegeEscalation || !*c.ReadOnlyRootFilesystem || len(c.Capabilities.Drop) != 1 || c.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("container security context = %+v", c)
	}
	if *pod.AutomountServiceAccountToken {
		t.Fatal("instances must not get a service account token")
	}
	if pod.SecurityContext == nil || pod.SecurityContext.FSGroupChangePolicy == nil || *pod.SecurityContext.FSGroupChangePolicy != corev1.FSGroupChangeOnRootMismatch {
		t.Fatalf("pod security context fsGroupChangePolicy = %+v, want %q", pod.SecurityContext, corev1.FSGroupChangeOnRootMismatch)
	}
}

func TestRenderRejectsAMisplacedInstance(t *testing.T) {
	ai := sample()
	ai.Namespace = "default"
	if _, err := RenderInstance(ai); err == nil {
		t.Fatal("an AgentInstance outside its tenant + project namespace must be rejected")
	}
}

func TestNamespaceWithoutQuota(t *testing.T) {
	ns, err := RenderNamespace(tenant, project, NamespaceQuota{})
	if err != nil {
		t.Fatal(err)
	}
	if ns.ResourceQuota != nil {
		t.Fatal("no quota limits must render no ResourceQuota")
	}
	if ns.Namespace.Labels["pod-security.kubernetes.io/enforce"] != "baseline" {
		t.Fatalf("namespace labels = %v", ns.Namespace.Labels)
	}
}

func TestRenderRegistrySecret(t *testing.T) {
	sec, err := RenderRegistrySecret(tenant, project, "registry.example", "tnt_x.rrc_y", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if sec.Namespace != "og-01m53qq6ecc85a2rp0000000aa-01m53qq6ecc85a2rp0000000bb" || sec.Type != "kubernetes.io/dockerconfigjson" {
		t.Fatalf("secret: %+v", sec.ObjectMeta)
	}
	want := `{"auths":{"registry.example":{"auth":"dG50X3gucnJjX3k6czNjcmV0","password":"s3cret","username":"tnt_x.rrc_y"}}}`
	if got := string(sec.Data[".dockerconfigjson"]); got != want {
		t.Fatalf("dockerconfigjson = %s", got)
	}
	if _, err := RenderRegistrySecret(tenant, project, "registry.example", "", "x"); err == nil {
		t.Fatal("empty username accepted")
	}
	ai := sample()
	ai.Spec.ImagePullSecret = ""
	out, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.StatefulSet.Spec.Template.Spec.ImagePullSecrets) != 0 {
		t.Fatal("unexpected imagePullSecrets")
	}
}

func TestRenderL1UserNamespacesOnlyAppliesToRunc(t *testing.T) {
	f := false
	for _, tc := range []struct {
		name      string
		ephemeral bool
		rc        string
		hostUsers *bool
		wantFalse bool
	}{
		{"durable runc default nil", false, "", nil, false},
		{"durable runc hostUsers=false", false, "", &f, true},
		{"durable gvisor ignores hostUsers=false", false, "gvisor", &f, false},
		{"durable kata ignores hostUsers=false", false, "kata-qemu", &f, false},
		{"ephemeral runc hostUsers=false", true, "", &f, true},
		{"ephemeral gvisor ignores hostUsers=false", true, "gvisor", &f, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ai := sample()
			ai.Spec.Ephemeral = tc.ephemeral
			ai.Spec.RuntimeClassName = tc.rc
			ai.Spec.HostUsers = tc.hostUsers
			out, err := RenderInstance(ai)
			if err != nil {
				t.Fatal(err)
			}
			var pod corev1.PodSpec
			if tc.ephemeral {
				pod = out.Pod.Spec
			} else {
				pod = out.StatefulSet.Spec.Template.Spec
			}
			gotFalse := pod.HostUsers != nil && !*pod.HostUsers
			if gotFalse != tc.wantFalse {
				t.Fatalf("pod.HostUsers = %v, want hostUsers=false: %v", pod.HostUsers, tc.wantFalse)
			}
		})
	}
}

func TestRenderEphemeralInstanceUsesBarePodAndSharedNetworkPolicy(t *testing.T) {
	ai := sample()
	ai.Spec.Ephemeral = true
	ai.Spec.RuntimeClassName = ""
	ai.Spec.HostUsers = ptr(false)

	out, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	if out.PVC != nil || out.Service != nil || out.StatefulSet != nil {
		t.Fatalf("ephemeral instance must not render PVC/Service/StatefulSet: pvc=%v svc=%v sts=%v", out.PVC, out.Service, out.StatefulSet)
	}
	if out.Pod == nil || out.NetworkPolicy == nil {
		t.Fatalf("ephemeral instance must render Pod and shared NetworkPolicy: pod=%v np=%v", out.Pod, out.NetworkPolicy)
	}
	if out.Pod.Name != "ins-01m53qq6ecc85a2rp0000000cc-0" {
		t.Fatalf("ephemeral pod name = %q", out.Pod.Name)
	}
	if out.Pod.Labels[LabelComponent] != ComponentEphemeralInstance || out.Pod.Labels[LabelInstance] != instance {
		t.Fatalf("ephemeral pod labels = %v", out.Pod.Labels)
	}
	if out.Pod.Annotations[AnnotationPodSpecHash] == "" {
		t.Fatal("ephemeral pod must carry deterministic spec hash annotation")
	}
	if out.Pod.Annotations[AnnotationPodAttempt] != ai.Spec.AttemptID {
		t.Fatalf("ephemeral pod attempt annotation = %q, want %q", out.Pod.Annotations[AnnotationPodAttempt], ai.Spec.AttemptID)
	}
	rtRes := out.Pod.Spec.Containers[0].Resources
	if rtRes.Limits.StorageEphemeral().Value() != ai.Spec.Resources.DiskBytes ||
		rtRes.Requests.StorageEphemeral().Value() != ai.Spec.Resources.DiskBytes {
		t.Fatalf("ephemeral runtime container ephemeral-storage req/lim = (%v, %v), want %d",
			rtRes.Requests.StorageEphemeral(), rtRes.Limits.StorageEphemeral(), ai.Spec.Resources.DiskBytes)
	}
	for _, ic := range out.Pod.Spec.InitContainers {
		if ic.Resources.Limits.Cpu().IsZero() || ic.Resources.Limits.Memory().IsZero() ||
			ic.Resources.Limits.Cpu().MilliValue() > rtRes.Limits.Cpu().MilliValue() ||
			ic.Resources.Limits.Memory().Value() > rtRes.Limits.Memory().Value() {
			t.Fatalf("initContainer %q resources %+v must declare bounded cpu/memory limits <= runtime (%+v)", ic.Name, ic.Resources, rtRes)
		}
	}
	if out.Pod.Spec.RestartPolicy != corev1.RestartPolicyAlways {
		t.Fatalf("restart policy = %q, want Always", out.Pod.Spec.RestartPolicy)
	}
	if out.Pod.Spec.HostUsers == nil || *out.Pod.Spec.HostUsers {
		t.Fatalf("ephemeral L1 pod hostUsers = %v, want false", out.Pod.Spec.HostUsers)
	}
	vols := map[string]corev1.Volume{}
	for _, v := range out.Pod.Spec.Volumes {
		vols[v.Name] = v
	}
	for _, name := range []string{"home", "workspace"} {
		v, ok := vols[name]
		if !ok || v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.SizeLimit.Value() != ai.Spec.Resources.DiskBytes {
			t.Fatalf("ephemeral volume %q = %+v, want disk-bounded emptyDir", name, v)
		}
	}
	for _, m := range out.Pod.Spec.Containers[0].VolumeMounts {
		if (m.Name == "home" || m.Name == "workspace") && m.SubPath != "" {
			t.Fatalf("ephemeral volume mount %+v must not use subPath", m)
		}
	}
	if out.NetworkPolicy.Name != EphemeralNetworkPolicyName ||
		out.NetworkPolicy.Spec.PodSelector.MatchLabels[LabelComponent] != ComponentEphemeralInstance ||
		out.NetworkPolicy.Spec.PodSelector.MatchLabels[LabelManagedBy] != ManagedBy {
		t.Fatalf("ephemeral shared NetworkPolicy = %+v", out.NetworkPolicy)
	}
	ai2 := ai.DeepCopy()
	ai2.Spec.Image = "registry.example/opengent/runtime@sha256:" + strings.Repeat("b", 64)
	out2, err := RenderInstance(ai2)
	if err != nil {
		t.Fatal(err)
	}
	if out2.Pod.Annotations[AnnotationPodSpecHash] == out.Pod.Annotations[AnnotationPodSpecHash] {
		t.Fatal("pod spec hash did not change after image update")
	}
}

func TestAdmissionPoliciesManifestAndRenderedPods(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "k8s", "admission-policies.yaml"))
	if err != nil {
		t.Fatalf("read admission-policies.yaml: %v", err)
	}
	policies := map[string]admissionregistrationv1.ValidatingAdmissionPolicy{}
	bindings := map[string]admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		trimmed := strings.TrimSpace(doc)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") && !strings.Contains(trimmed, "apiVersion:") {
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
			policies[p.Name] = p
		case "ValidatingAdmissionPolicyBinding":
			var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
			if err := yaml.Unmarshal([]byte(trimmed), &b); err != nil {
				t.Fatalf("unmarshal ValidatingAdmissionPolicyBinding: %v", err)
			}
			bindings[b.Name] = b
		}
	}
	for _, name := range []string{"opengent-instance-guardrails", "opengent-scope"} {
		p, ok := policies[name]
		if !ok {
			t.Fatalf("missing ValidatingAdmissionPolicy %q", name)
		}
		if p.Spec.FailurePolicy == nil || *p.Spec.FailurePolicy != admissionregistrationv1.Fail {
			t.Fatalf("policy %q failurePolicy = %v, want Fail", name, p.Spec.FailurePolicy)
		}
		if len(p.Spec.Validations) == 0 {
			t.Fatalf("policy %q has no validations", name)
		}
		b, ok := bindings[name]
		if !ok || b.Spec.PolicyName != name || len(b.Spec.ValidationActions) == 0 || b.Spec.ValidationActions[0] != admissionregistrationv1.Deny {
			t.Fatalf("binding %q = %+v, want Deny bound to %q", name, b, name)
		}
	}
	for _, ephemeral := range []bool{false, true} {
		ai := sample()
		ai.Spec.Ephemeral = ephemeral
		out, err := RenderInstance(ai)
		if err != nil {
			t.Fatal(err)
		}
		var spec corev1.PodSpec
		if ephemeral {
			spec = out.Pod.Spec
		} else {
			spec = out.StatefulSet.Spec.Template.Spec
		}
		if spec.HostNetwork || spec.HostPID || spec.HostIPC {
			t.Fatalf("ephemeral=%v pod must not use host namespaces", ephemeral)
		}
		if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
			t.Fatalf("ephemeral=%v pod must set automountServiceAccountToken=false", ephemeral)
		}
		for _, v := range spec.Volumes {
			if v.HostPath != nil {
				t.Fatalf("ephemeral=%v pod must not mount hostPath: %+v", ephemeral, v)
			}
		}
		for _, c := range append(append([]corev1.Container{}, spec.InitContainers...), spec.Containers...) {
			sc := c.SecurityContext
			if sc == nil || (sc.Privileged != nil && *sc.Privileged) ||
				sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation ||
				sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
				t.Fatalf("ephemeral=%v container %q violates guardrails: %+v", ephemeral, c.Name, sc)
			}
		}
	}
}

func TestRenderPodImagePullPolicyIfNotPresent(t *testing.T) {
	for _, tc := range []struct {
		name      string
		ephemeral bool
		image     string
	}{
		{
			name:      "durable digest ref",
			ephemeral: false,
			image:     "registry.example/opengent/runtime@sha256:" + strings.Repeat("a", 64),
		},
		{
			name:      "durable latest with digest ref",
			ephemeral: false,
			image:     "registry.example/opengent/runtime:latest@sha256:" + strings.Repeat("a", 64),
		},
		{
			name:      "ephemeral digest ref",
			ephemeral: true,
			image:     "registry.example/opengent/runtime@sha256:" + strings.Repeat("a", 64),
		},
		{
			name:      "ephemeral latest with digest ref",
			ephemeral: true,
			image:     "registry.example/opengent/runtime:latest@sha256:" + strings.Repeat("a", 64),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ai := sample()
			ai.Spec.Ephemeral = tc.ephemeral
			ai.Spec.Image = tc.image
			out, err := RenderInstance(ai)
			if err != nil {
				t.Fatal(err)
			}
			var spec corev1.PodSpec
			if tc.ephemeral {
				spec = out.Pod.Spec
			} else {
				spec = out.StatefulSet.Spec.Template.Spec
			}
			if len(spec.InitContainers) != 1 || spec.InitContainers[0].Name != "prepare-runtime-dirs" {
				t.Fatalf("initContainers = %+v, want single prepare-runtime-dirs container", spec.InitContainers)
			}
			if got := spec.InitContainers[0].ImagePullPolicy; got != corev1.PullIfNotPresent {
				t.Fatalf("initContainer prepare-runtime-dirs ImagePullPolicy = %q, want %q", got, corev1.PullIfNotPresent)
			}
			if len(spec.Containers) != 1 || spec.Containers[0].Name != "runtime" {
				t.Fatalf("containers = %+v, want single runtime container", spec.Containers)
			}
			if got := spec.Containers[0].ImagePullPolicy; got != corev1.PullIfNotPresent {
				t.Fatalf("container runtime ImagePullPolicy = %q, want %q", got, corev1.PullIfNotPresent)
			}
		})
	}
}

func TestRenderPrepareRuntimeDirsClearsSpecialBits(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		ai := sample()
		ai.Spec.Ephemeral = ephemeral
		out, err := RenderInstance(ai)
		if err != nil {
			t.Fatal(err)
		}
		var spec corev1.PodSpec
		if ephemeral {
			spec = out.Pod.Spec
		} else {
			spec = out.StatefulSet.Spec.Template.Spec
		}
		if len(spec.InitContainers) == 0 || spec.InitContainers[0].Name != "prepare-runtime-dirs" {
			t.Fatalf("ephemeral=%v missing prepare-runtime-dirs initContainer", ephemeral)
		}
		cmd := strings.Join(spec.InitContainers[0].Command, " ")
		for _, want := range []string{
			"chmod a-s,u=rwx,go= /var/lib/opengent-runtime",
			"chmod a-s,u=rwx,go=rx /run",
			"chmod a-s,u=rwx,go= /run/opengent/secrets",
			"chmod a-s,u=rwx,go= /run/opengent/t3-ephemeral",
		} {
			if !strings.Contains(cmd, want) {
				t.Fatalf("ephemeral=%v prepare-runtime-dirs command %q missing %q", ephemeral, cmd, want)
			}
		}
		for _, bad := range []string{"chmod 0700", "chmod 0755"} {
			if strings.Contains(cmd, bad) {
				t.Fatalf("ephemeral=%v prepare-runtime-dirs command %q must not use %q (preserves fsGroup setgid bit on GNU coreutils)", ephemeral, cmd, bad)
			}
		}
	}
}
