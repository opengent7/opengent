package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

func TestPlatformDeletionChecksHomeBeforeTunnelDispatch(t *testing.T) {
	ai := sample()
	ai.UID = "protected-cr"
	ai.Labels = instanceLabels(ai.Spec)
	ai.Spec.AllowCreateData = ptr(false)
	pvc := ownedTestHome(t, ai)
	pvc.Annotations = homeAnnotations(ai)
	ai.Status.HomePVCUID = string(pvc.UID)
	pvc.UID = "replacement"
	c := fakeCluster(t, false, ai, pvc)
	p := &APIBootstrap{NodeProvider: &recordingNodes{}, Client: func(context.Context, string, string) (client.Client, error) { return c, nil }}
	request := provider.DeleteRequest{
		AttemptID: "op_delete.1", FenceSeq: 2,
		Instance: provider.Instance{ID: instance, TenantID: tenant, ProjectID: project, TargetID: "api"},
	}
	if err := p.Delete(context.Background(), request); !errors.Is(err, errHomeMismatch) {
		t.Fatalf("deletion dispatched with replacement PVC: %v", err)
	}
}

func TestPlatformDeletionProofBoundary(t *testing.T) {
	ctx := context.Background()
	ai := sample()
	ai.Labels = instanceLabels(ai.Spec)
	key := client.ObjectKeyFromObject(ai)
	foreign, err := RenderBootstrapSecret(tenant, project, instance, bootstrapEnv())
	if err != nil {
		t.Fatal(err)
	}
	foreign.OwnerReferences = []metav1.OwnerReference{{Kind: "Other", Name: "other", UID: "foreign", Controller: ptr(true)}}
	for _, tc := range []struct {
		name string
		obj  client.Object
	}{
		{"canonical StatefulSet", &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}},
		{"labeled StatefulSet", &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: "other", Labels: ai.Labels}}},
		{"foreign secret", foreign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fakeCluster(t, false, tc.obj)
			absent, err := VerifyInstanceAbsent(ctx, c, tenant, project, instance)
			if absent || tc.obj != foreign && err != nil {
				t.Fatalf("unexpected proof: absent=%t err=%v", absent, err)
			}
			if tc.obj == foreign {
				if sec, err := getBootstrapSecret(t, c); err != nil || len(sec.Data) == 0 {
					t.Fatal("foreign secret was modified")
				}
			}
		})
	}
}

func TestPlatformDeletionRaces(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []string{"revoked", "new CR", "rotated", "observation"} {
		t.Run(tc, func(t *testing.T) {
			ai := sample()
			ai.UID = "new-instance"
			ai.Labels = instanceLabels(ai.Spec)
			secret, err := RenderBootstrapSecret(tenant, project, instance, bootstrapEnv())
			if err != nil {
				t.Fatal(err)
			}
			base := fakeCluster(t, false, secret).(client.WithWatch)
			patches := 0
			c := interceptor.NewClient(base, interceptor.Funcs{
				Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					patches++
					if tc == "revoked" {
						return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, obj.GetName(), nil)
					}
					if err := cl.Patch(ctx, obj, patch, opts...); err != nil || patches > 1 {
						return err
					}
					switch tc {
					case "new CR":
						return cl.Create(ctx, ai)
					case "rotated":
						next := obj.(*corev1.Secret).DeepCopy()
						next.Data = map[string][]byte{"new": []byte("new")}
						return cl.Update(ctx, next)
					}
					return nil
				},
			})
			if tc == "observation" {
				cluster := NewCluster(c)
				cluster.rememberObject(ai, true)
				if has, err := cluster.HasInstanceResources(ctx, instance); err != nil || !has {
					t.Fatalf("orphan not reported: %v", err)
				}
			} else if absent, err := VerifyInstanceAbsent(ctx, c, tenant, project, instance); absent || err == nil && tc != "new CR" {
				t.Fatalf("unsafe deletion proof: absent=%t err=%v", absent, err)
			}
			if current, err := getBootstrapSecret(t, base); err != nil || len(current.Data) == 0 {
				t.Fatal("credential was wiped without proof")
			}
		})
	}
}

func TestEnsureAttachesOwnerReferenceOnBootstrapSecretOnlyInModeA(t *testing.T) {
	scheme, err := ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	tenantID := "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	projectID := "prj_01j9z3k6x8q2w5e7r9t1y3u5i7"
	instanceID := "ins_01j9z3k6x8q2w5e7r9t1y3u5i7"
	ns, err := NamespaceName(tenantID, projectID)
	if err != nil {
		t.Fatal(err)
	}
	secName, err := BootstrapSecretName(instanceID)
	if err != nil {
		t.Fatal(err)
	}

	for _, tunnelOnly := range []bool{false, true} {
		name := "mode_a_attaches_owner_ref"
		if tunnelOnly {
			name = "mode_b_tunnel_only_skips_secret_patch"
		}
		t.Run(name, func(t *testing.T) {
			var secretGetOrList bool
			var secretPatched bool
			fc := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if ai, ok := obj.(*v1alpha1.AgentInstance); ok && ai.UID == "" {
						ai.UID = "uid-ai-123"
					}
					return cl.Create(ctx, obj, opts...)
				},
				Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*corev1.Secret); ok {
						secretGetOrList = true
						return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, key.Name, nil)
					}
					return cl.Get(ctx, key, obj, opts...)
				},
				List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
					if _, ok := list.(*corev1.SecretList); ok {
						secretGetOrList = true
						return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", nil)
					}
					return cl.List(ctx, list, opts...)
				},
				Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if _, ok := obj.(*corev1.Secret); ok {
						secretPatched = true
						if tunnelOnly {
							return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, obj.GetName(), nil)
						}
					}
					return cl.Patch(ctx, obj, patch, opts...)
				},
			}).Build()

			cl := NewCluster(fc).WithTunnelOnly(tunnelOnly)
			spec := EnsureSpec{
				AttemptID:  "op_01test.1",
				InstanceID: instanceID,
				TenantID:   tenantID,
				ProjectID:  projectID,
				Image:      "ghcr.io/opengent/runtime:test",
				Resources:  v1alpha1.InstanceResources{CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 10 << 30},
			}
			if !tunnelOnly {
				spec.Env = map[string]string{"OPENGENT_TUNNEL_TOKEN": "ogi_tok"}
			}
			ai, err := cl.Ensure(context.Background(), spec)
			if err != nil {
				t.Fatalf("Ensure(tunnelOnly=%v): %v", tunnelOnly, err)
			}
			if secretGetOrList {
				t.Fatal("Ensure must never call Get or List on Secrets (RBAC is create, patch ONLY)")
			}
			if tunnelOnly {
				if secretPatched {
					t.Fatal("TunnelOnly Mode B must never patch bootstrap secret")
				}
				return
			}
			if !secretPatched {
				t.Fatal("Mode A must attach OwnerReference to bootstrap secret via patch")
			}
			sec := &corev1.Secret{}
			if err := fc.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: secName}, sec); err == nil {
				t.Fatal("expected interceptor to block Get")
			}
			probe := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: secName}}
			if err := fc.Patch(context.Background(), probe, client.RawPatch(client.Merge.Type(), []byte("{}"))); err != nil {
				t.Fatalf("probe bootstrap secret: %v", err)
			}
			if len(probe.OwnerReferences) != 1 || probe.OwnerReferences[0].UID != ai.UID ||
				probe.OwnerReferences[0].Controller == nil || !*probe.OwnerReferences[0].Controller ||
				probe.OwnerReferences[0].BlockOwnerDeletion == nil || !*probe.OwnerReferences[0].BlockOwnerDeletion {
				t.Fatalf("unexpected bootstrap secret ownerReferences: %+v", probe.OwnerReferences)
			}
		})
	}
}

func TestWaitGoneForAndVerifyInstanceAbsentLeastPrivilegeProof(t *testing.T) {
	scheme, err := ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	tenantID := "tnt_01j9z3k6x8q2w5e7r9t1y3u5i7"
	projectID := "prj_01j9z3k6x8q2w5e7r9t1y3u5i7"
	instanceID := "ins_01j9z3k6x8q2w5e7r9t1y3u5i7"
	ns, _ := NamespaceName(tenantID, projectID)
	secName, _ := BootstrapSecretName(instanceID)

	leastPrivInterceptor := interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, key.Name, nil)
			}
			return cl.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*corev1.SecretList); ok {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", nil)
			}
			return cl.List(ctx, list, opts...)
		},
		Delete: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*corev1.Secret); ok {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, obj.GetName(), nil)
			}
			return cl.Delete(ctx, obj, opts...)
		},
	}

	t.Run("mode A cold-start deterministic namespace verifies absent and wipes orphan secret", func(t *testing.T) {
		orphanSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: secName, Labels: instanceLabels(v1alpha1.AgentInstanceSpec{InstanceID: instanceID, TenantID: tenantID, ProjectID: projectID})},
			Data:       map[string][]byte{"OPENGENT_TUNNEL_TOKEN": []byte("ogi_orphan")},
		}
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(orphanSecret).WithInterceptorFuncs(leastPrivInterceptor).Build()

		verified, err := NewCluster(fc).WaitGoneFor(context.Background(), tenantID, projectID, instanceID)
		if err != nil || !verified {
			t.Fatalf("WaitGoneFor = (%v, %v), want (true, nil)", verified, err)
		}
		probe := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: secName}}
		if err := fc.Patch(context.Background(), probe, client.RawPatch(client.Merge.Type(), []byte("{}"))); err != nil {
			t.Fatalf("probe wiped secret: %v", err)
		}
		if len(probe.Data) != 0 {
			t.Fatalf("orphan bootstrap secret data not wiped: %v", probe.Data)
		}
	})

	t.Run("mode A fails closed when canonical namespace is unknown", func(t *testing.T) {
		fc := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(leastPrivInterceptor).Build()
		verified, err := NewCluster(fc).WaitGoneFor(context.Background(), "", "", instanceID)
		if err != nil || verified {
			t.Fatalf("WaitGoneFor without tenant/project = (%v, %v), want (false, nil)", verified, err)
		}
	})

	t.Run("mode A checks label-matched pod and pvc without early return", func(t *testing.T) {
		extraPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      "custom-orphan-pod",
				Labels:    map[string]string{LabelInstance: instanceID},
			},
		}
		fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(extraPod).WithInterceptorFuncs(leastPrivInterceptor).Build()
		ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
		defer cancel()
		verified, err := NewCluster(fc).WaitGoneFor(ctx, tenantID, projectID, instanceID)
		if err == nil || verified {
			t.Fatalf("WaitGoneFor must block while label-matched pod remains: verified=%v err=%v", verified, err)
		}

		extraPVC := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: ns,
				Name:      "extra-pvc",
				Labels:    map[string]string{LabelInstance: instanceID},
			},
		}
		fc2 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(extraPVC).WithInterceptorFuncs(leastPrivInterceptor).Build()
		absent, err := VerifyInstanceAbsent(context.Background(), fc2, tenantID, projectID, instanceID)
		if err != nil || absent {
			t.Fatalf("VerifyInstanceAbsent must return false while label-matched PVC remains: absent=%v err=%v", absent, err)
		}
	})

	t.Run("mode B tunnelOnly returns false and never touches PVC or Secret", func(t *testing.T) {
		fc := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				switch obj.(type) {
				case *corev1.PersistentVolumeClaim, *corev1.Secret, *appsv1.StatefulSet:
					t.Fatalf("tunnel read platform resource %T", obj)
				}
				return cl.Get(ctx, key, obj, opts...)
			},
			List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				switch list.(type) {
				case *appsv1.StatefulSetList, *corev1.SecretList:
					t.Fatalf("tunnel listed platform resources %T", list)
				}
				if _, ok := list.(*corev1.PersistentVolumeClaimList); ok {
					return apierrors.NewForbidden(schema.GroupResource{Resource: "persistentvolumeclaims"}, "", nil)
				}
				return cl.List(ctx, list, opts...)
			},
			Patch: func(ctx context.Context, cl client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if _, ok := obj.(*corev1.Secret); ok {
					return apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, obj.GetName(), nil)
				}
				return cl.Patch(ctx, obj, patch, opts...)
			},
		}).Build()
		verified, err := NewCluster(fc).WithTunnelOnly(true).WaitGoneFor(context.Background(), tenantID, projectID, instanceID)
		if err != nil || verified {
			t.Fatalf("TunnelOnly WaitGoneFor = (%v, %v), want (false, nil)", verified, err)
		}
	})
}
