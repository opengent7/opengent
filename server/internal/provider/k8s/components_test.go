package k8s

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

func TestRenderComponents(t *testing.T) {
	spec := ComponentSpec{
		OperatorImage: "registry.example/opengent/operator:1.2.3", EgressImage: "registry.example/opengent/egress:1.2.3",
		EnrollAddr: "enroll.example:8443", HubAddr: "hub.example:8444", ServerName: "tunnel.example", CAFingerprint: "ab:cd", ClusterName: "prod",
	}
	objs := RenderComponents(spec)
	var tunnel *appsv1.Deployment
	var egress *appsv1.DaemonSet
	var svc *corev1.Service
	for _, o := range objs {
		if o.GetNamespace() != SystemNamespace {
			t.Fatalf("%s must live in %s", o.GetName(), SystemNamespace)
		}
		switch v := o.(type) {
		case *appsv1.Deployment:
			tunnel = v
		case *appsv1.DaemonSet:
			egress = v
		case *corev1.Service:
			svc = v
		case *corev1.Secret:
			t.Fatal("no registration secret without a token")
		}
	}
	if tunnel == nil || egress == nil || svc == nil {
		t.Fatalf("components: %v", objs)
	}
	pod := tunnel.Spec.Template.Spec
	env := map[string]string{}
	for _, e := range pod.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if pod.ServiceAccountName != TunnelServiceAccount || pod.Containers[0].Image != spec.OperatorImage || env["OPENGENT_OPERATOR_TUNNEL_ONLY"] != "1" ||
		env["OPENGENT_OPERATOR_HUB"] != spec.HubAddr || env["OPENGENT_OPERATOR_IDENTITY_SECRET"] != TunnelIdentity ||
		env["OPENGENT_OPERATOR_IMAGE"] != spec.OperatorImage {
		t.Fatalf("tunnel deployment: %+v %v", pod, env)
	}
	// 实例的 NetworkPolicy 按 app.kubernetes.io/name=opengent-egress 放行代理 Pod；Service 与 DaemonSet 必须一致。
	if egress.Spec.Template.Labels["app.kubernetes.io/name"] != EgressProxyApp || svc.Spec.Selector["app.kubernetes.io/name"] != EgressProxyApp ||
		egress.Spec.Template.Spec.ServiceAccountName != EgressServiceAccount || egress.Spec.Template.Spec.Containers[0].Image != spec.EgressImage {
		t.Fatalf("egress: %+v", egress.Spec.Template)
	}
	if svc.Name != EgressService || len(svc.Spec.Ports) != 5 || *svc.Spec.InternalTrafficPolicy != corev1.ServiceInternalTrafficPolicyLocal {
		t.Fatalf("egress service: %+v", svc.Spec)
	}
	for _, c := range append(pod.Containers, egress.Spec.Template.Spec.Containers...) {
		if sc := c.SecurityContext; sc == nil || *sc.AllowPrivilegeEscalation || !*sc.ReadOnlyRootFilesystem || len(sc.Capabilities.Drop) != 1 {
			t.Fatalf("%s must drop privileges", c.Name)
		}
	}

	spec.RegistrationToken, spec.IssuedAt = "ogn_x", time.Date(2026, 10, 18, 8, 0, 0, 0, time.UTC)
	objs = RenderComponents(spec)
	sec, ok := objs[0].(*corev1.Secret)
	if !ok || sec.Name != TunnelRegistration || sec.StringData["token"] != "ogn_x" || sec.Annotations[annotationIssuedAt] != "2026-10-18T08:00:00Z" {
		t.Fatalf("registration secret: %+v", objs[0])
	}
}
