package k8s

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
