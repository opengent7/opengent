package operator

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	testK8sTenantA   = "tnt_01m53qq6ecc85a2rp0000000aa"
	testK8sTenantB   = "tnt_01m53qq6ecc85a2rp0000000bb"
	testK8sProjectA  = "prj_01m53qq6ecc85a2rp0000000pa"
	testK8sProjectB  = "prj_01m53qq6ecc85a2rp0000000pb"
	testK8sInstanceA = "ins_01m53qq6ecc85a2rp0000000ia"
)

func testK8sScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme, err := k8s.ClientScheme()
	if err != nil {
		t.Fatal(err)
	}
	return scheme
}

func testK8sLabels(tenantID, projectID, instanceID string) map[string]string {
	return map[string]string{
		k8s.LabelManagedBy: k8s.ManagedBy,
		k8s.LabelTenant:    tenantID,
		k8s.LabelProject:   projectID,
		k8s.LabelInstance:  instanceID,
	}
}

func newTestK8sFixture(t *testing.T, tenantID, projectID, instanceID string) (string, string, *v1alpha1.AgentInstance, *corev1.PersistentVolumeClaim, *appsv1.StatefulSet, *corev1.Pod) {
	t.Helper()
	ns, err := k8s.NamespaceName(tenantID, projectID)
	if err != nil {
		t.Fatal(err)
	}
	name, err := k8s.InstanceName(instanceID)
	if err != nil {
		t.Fatal(err)
	}
	allowCreate := false
	cr := &v1alpha1.AgentInstance{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			UID:       types.UID("cr-uid-1"),
			Labels:    testK8sLabels(tenantID, projectID, instanceID),
		},
		Spec: v1alpha1.AgentInstanceSpec{
			InstanceID:      instanceID,
			TenantID:        tenantID,
			ProjectID:       projectID,
			Running:         true,
			AllowCreateData: &allowCreate,
			DataGeneration:  3,
			DataOwnerOpID:   "opr_owner_3",
		},
		Status: v1alpha1.AgentInstanceStatus{
			DataGeneration:       3,
			DataOwnerOpID:        "opr_owner_3",
			DataCreationConsumed: true,
			HomePVCUID:           "pvc-uid-1",
			Phase:                v1alpha1.PhaseRunning,
		},
	}
	crOwner := *metav1.NewControllerRef(cr, v1alpha1.GroupVersion.WithKind("AgentInstance"))
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name + "-home",
			Namespace:       ns,
			UID:             types.UID("pvc-uid-1"),
			Labels:          testK8sLabels(tenantID, projectID, instanceID),
			OwnerReferences: []metav1.OwnerReference{crOwner},
			Annotations: map[string]string{
				k8s.AnnotationDataGeneration: "3",
				k8s.AnnotationDataOwner:      "opr_owner_3",
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		},
		Status: corev1.PersistentVolumeClaimStatus{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadOnlyMany},
		},
	}
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       ns,
			UID:             types.UID("sts-uid-1"),
			Labels:          testK8sLabels(tenantID, projectID, instanceID),
			OwnerReferences: []metav1.OwnerReference{crOwner},
		},
	}
	stsOwner := *metav1.NewControllerRef(sts, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name + "-0",
			Namespace:       ns,
			UID:             types.UID("pod-uid-1"),
			Labels:          testK8sLabels(tenantID, projectID, instanceID),
			OwnerReferences: []metav1.OwnerReference{stsOwner},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
		},
	}
	return ns, name, cr, pvc, sts, pod
}

func readOnlyGuardFuncs(t *testing.T) interceptor.Funcs {
	t.Helper()
	failWrite := func(op string) error {
		t.Errorf("K8sStorageSealProber performed mutating operation %s", op)
		return errors.New("mutating operation forbidden in read-only prober")
	}
	return interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			lo := &client.ListOptions{}
			for _, opt := range opts {
				opt.ApplyToList(lo)
			}
			if lo.Namespace == "" {
				t.Errorf("K8sStorageSealProber performed cluster-wide unscoped List on %T", list)
				return errors.New("unscoped cluster-wide list forbidden in tenant-scoped prober")
			}
			return c.List(ctx, list, opts...)
		},
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return failWrite("Create")
		},
		Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
			return failWrite("Update")
		},
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return failWrite("Patch")
		},
		Delete: func(context.Context, client.WithWatch, client.Object, ...client.DeleteOption) error {
			return failWrite("Delete")
		},
		DeleteAllOf: func(context.Context, client.WithWatch, client.Object, ...client.DeleteAllOfOption) error {
			return failWrite("DeleteAllOf")
		},
	}
}

func newSSARClientset(allowed, denied bool, retErr error, capturedNS *string) *kubefake.Clientset {
	cs := kubefake.NewSimpleClientset()
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		createAction, ok := action.(k8stesting.CreateAction)
		if !ok {
			return false, nil, nil
		}
		review, ok := createAction.GetObject().(*authorizationv1.SelfSubjectAccessReview)
		if !ok {
			return false, nil, nil
		}
		if capturedNS != nil && review.Spec.ResourceAttributes != nil {
			*capturedNS = review.Spec.ResourceAttributes.Namespace
		}
		if retErr != nil {
			return true, nil, retErr
		}
		out := review.DeepCopy()
		out.Status = authorizationv1.SubjectAccessReviewStatus{
			Allowed: allowed,
			Denied:  denied,
		}
		return true, out, nil
	})
	return cs
}

func TestK8sStorageSealProberMatrix(t *testing.T) {
	ctx := context.Background()
	scheme := testK8sScheme(t)

	t.Run("cr_pvc_sts_pod_present_and_ssar_allowed", func(t *testing.T) {
		ns, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, pvc, sts, pod).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
		var gotNS string
		cs := newSSARClientset(true, false, nil, &gotNS)
		prober := NewK8sStorageSealProber(cli, cs)

		resp, err := prober.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:              "req-1",
			TenantId:               testK8sTenantA,
			ProjectId:              testK8sProjectA,
			InstanceId:             testK8sInstanceA,
			ExpectedDataGeneration: 3,
			ExpectedDataOwnerOpId:  "opr_owner_3",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !resp.GetOk() || resp.GetRequestId() != "req-1" || resp.GetStorageSealMode() != "k8s_readonly_probe" {
			t.Fatalf("unexpected probe header: %+v", resp)
		}
		if !resp.GetCrExists() || resp.GetCrUid() != "cr-uid-1" || resp.GetCrDataGeneration() != 3 || resp.GetCrDataOwnerOpId() != "opr_owner_3" {
			t.Fatalf("unexpected CR fields: %+v", resp)
		}
		if !resp.GetPvcExists() || resp.GetPvcUid() != "pvc-uid-1" || resp.GetPvcDeleting() {
			t.Fatalf("unexpected PVC fields: %+v", resp)
		}
		wantModes := []string{"ReadWriteOnce", "ReadOnlyMany"}
		if !reflect.DeepEqual(resp.GetPvcAccessModes(), wantModes) {
			t.Fatalf("pvc_access_modes = %v, want %v", resp.GetPvcAccessModes(), wantModes)
		}
		if resp.GetCurrentPodUid() != "pod-uid-1" {
			t.Fatalf("current_pod_uid = %q, want pod-uid-1", resp.GetCurrentPodUid())
		}
		if resp.GetAllObjectsAbsent() || !resp.GetOwnershipVerified() || !resp.GetSecretDeletePermitted() {
			t.Fatalf("unexpected flags: absent=%v ownership=%v secretDel=%v", resp.GetAllObjectsAbsent(), resp.GetOwnershipVerified(), resp.GetSecretDeletePermitted())
		}
		if gotNS != ns {
			t.Fatalf("SSAR namespace = %q, want %q", gotNS, ns)
		}
	})

	t.Run("ephemeral_cr_and_pod_present_verified", func(t *testing.T) {
		ns, name, _, _, _, _ := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
		cr := &v1alpha1.AgentInstance{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: ns,
				UID:       types.UID("cr-eph-1"),
				Labels:    testK8sLabels(testK8sTenantA, testK8sProjectA, testK8sInstanceA),
			},
			Spec: v1alpha1.AgentInstanceSpec{
				InstanceID: testK8sInstanceA,
				TenantID:   testK8sTenantA,
				ProjectID:  testK8sProjectA,
				Ephemeral:  true,
				Running:    true,
			},
		}
		crOwner := *metav1.NewControllerRef(cr, v1alpha1.GroupVersion.WithKind("AgentInstance"))
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:            name + "-0",
				Namespace:       ns,
				UID:             types.UID("pod-eph-1"),
				Labels:          testK8sLabels(testK8sTenantA, testK8sProjectA, testK8sInstanceA),
				OwnerReferences: []metav1.OwnerReference{crOwner},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, pod).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
		prober := NewK8sStorageSealProber(cli, newSSARClientset(true, false, nil, nil))

		resp, err := prober.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "req-eph",
			TenantId:   testK8sTenantA,
			ProjectId:  testK8sProjectA,
			InstanceId: testK8sInstanceA,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !resp.GetCrExists() || resp.GetPvcExists() || resp.GetAllObjectsAbsent() || !resp.GetOwnershipVerified() || resp.GetCurrentPodUid() != "pod-eph-1" {
			t.Fatalf("unexpected ephemeral response: %+v", resp)
		}
	})

	t.Run("all_objects_absent", func(t *testing.T) {
		cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
		prober := NewK8sStorageSealProber(cli, newSSARClientset(true, false, nil, nil))

		resp, err := prober.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "req-absent",
			TenantId:   testK8sTenantA,
			ProjectId:  testK8sProjectA,
			InstanceId: testK8sInstanceA,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !resp.GetOk() || !resp.GetAllObjectsAbsent() || resp.GetCrExists() || resp.GetPvcExists() || resp.GetCurrentPodUid() != "" || resp.GetOwnershipVerified() {
			t.Fatalf("expected all_objects_absent=true with empty objects and ownership=false, got %+v", resp)
		}
		if !resp.GetSecretDeletePermitted() {
			t.Fatalf("expected secret_delete_permitted=true even when objects absent")
		}
	})

	t.Run("pvc_deleting_and_spec_access_modes_fallback", func(t *testing.T) {
		_, _, cr, pvc, sts, _ := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
		now := metav1.NewTime(time.Now())
		pvc.DeletionTimestamp = &now
		pvc.Finalizers = []string{"kubernetes.io/pvc-protection"}
		pvc.Status.AccessModes = nil
		pvc.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce, corev1.ReadWriteMany}

		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, pvc, sts).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
		prober := NewK8sStorageSealProber(cli, newSSARClientset(false, false, nil, nil))

		resp, err := prober.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:              "req-del-pvc",
			TenantId:               testK8sTenantA,
			ProjectId:              testK8sProjectA,
			InstanceId:             testK8sInstanceA,
			ExpectedDataGeneration: 3,
			ExpectedDataOwnerOpId:  "opr_owner_3",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !resp.GetPvcExists() || !resp.GetPvcDeleting() || resp.GetCurrentPodUid() != "" || resp.GetAllObjectsAbsent() || !resp.GetOwnershipVerified() {
			t.Fatalf("unexpected deleting PVC response: %+v", resp)
		}
		wantModes := []string{"ReadWriteOnce", "ReadWriteMany"}
		if !reflect.DeepEqual(resp.GetPvcAccessModes(), wantModes) {
			t.Fatalf("pvc_access_modes = %v, want %v", resp.GetPvcAccessModes(), wantModes)
		}
	})

	t.Run("terminal_pod_and_residual_statefulset_prevent_all_objects_absent", func(t *testing.T) {
		_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
		pod.Status.Phase = corev1.PodFailed
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, pvc, sts, pod).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
		prober := NewK8sStorageSealProber(cli, newSSARClientset(true, false, nil, nil))

		resp, err := prober.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "req-term-pod",
			TenantId:   testK8sTenantA,
			ProjectId:  testK8sProjectA,
			InstanceId: testK8sInstanceA,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if resp.GetCurrentPodUid() != "" || resp.GetAllObjectsAbsent() {
			t.Fatalf("terminal pod must clear current_pod_uid and keep all_objects_absent=false, got %+v", resp)
		}

		cliOnlySTS := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sts).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
		proberOnlySTS := NewK8sStorageSealProber(cliOnlySTS, newSSARClientset(true, false, nil, nil))
		respSTS, err := proberOnlySTS.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "req-only-sts",
			TenantId:   testK8sTenantA,
			ProjectId:  testK8sProjectA,
			InstanceId: testK8sInstanceA,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if respSTS.GetAllObjectsAbsent() || respSTS.GetOwnershipVerified() || respSTS.GetCrExists() || respSTS.GetPvcExists() {
			t.Fatalf("residual statefulset must keep all_objects_absent=false and ownership_verified=false, got %+v", respSTS)
		}
	})

	t.Run("ssar_allowed_denied_error_and_nil_clientset", func(t *testing.T) {
		_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr, pvc, sts, pod).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
		req := &tunnelv1.ProbeInstanceStorageSealRequest{
			RequestId:  "req-ssar",
			TenantId:   testK8sTenantA,
			ProjectId:  testK8sProjectA,
			InstanceId: testK8sInstanceA,
		}
		for _, tc := range []struct {
			name    string
			cs      *kubefake.Clientset
			nilCS   bool
			wantOK  bool
			wantDel bool
		}{
			{name: "allowed", cs: newSSARClientset(true, false, nil, nil), wantOK: true, wantDel: true},
			{name: "not_allowed", cs: newSSARClientset(false, false, nil, nil), wantOK: true, wantDel: false},
			{name: "explicit_denied", cs: newSSARClientset(true, true, nil, nil), wantOK: true, wantDel: false},
			{name: "ssar_api_error_fails_closed", cs: newSSARClientset(true, false, errors.New("forbidden"), nil), wantOK: true, wantDel: false},
			{name: "nil_clientset_fails_closed", nilCS: true, wantOK: true, wantDel: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var prober *K8sStorageSealProber
				if tc.nilCS {
					prober = NewK8sStorageSealProber(cli, nil)
				} else {
					prober = NewK8sStorageSealProber(cli, tc.cs)
				}
				resp, err := prober.InspectInstanceResourcesReadOnly(ctx, req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if resp.GetOk() != tc.wantOK || resp.GetSecretDeletePermitted() != tc.wantDel {
					t.Fatalf("got ok=%v secretDel=%v, want ok=%v secretDel=%v", resp.GetOk(), resp.GetSecretDeletePermitted(), tc.wantOK, tc.wantDel)
				}
			})
		}
	})

	t.Run("cross_tenant_and_cross_project_objects_strictly_isolated", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			foreignTnt  string
			foreignProj string
		}{
			{name: "other_tenant_namespace", foreignTnt: testK8sTenantB, foreignProj: testK8sProjectA},
			{name: "other_project_namespace", foreignTnt: testK8sTenantA, foreignProj: testK8sProjectB},
		} {
			t.Run(tc.name+"_absent_in_target_namespace", func(t *testing.T) {
				_, _, fcr, fpvc, fsts, fpod := newTestK8sFixture(t, tc.foreignTnt, tc.foreignProj, testK8sInstanceA)
				cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fcr, fpvc, fsts, fpod).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
				prober := NewK8sStorageSealProber(cli, newSSARClientset(true, false, nil, nil))
				resp, err := prober.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "r-iso-absent",
					TenantId:   testK8sTenantA,
					ProjectId:  testK8sProjectA,
					InstanceId: testK8sInstanceA,
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !resp.GetOk() || !resp.GetAllObjectsAbsent() || resp.GetCrExists() || resp.GetPvcExists() || resp.GetCrUid() != "" || resp.GetPvcUid() != "" || resp.GetCurrentPodUid() != "" || resp.GetOwnershipVerified() {
					t.Fatalf("cross-namespace objects must not be disclosed, got %+v", resp)
				}
			})

			t.Run(tc.name+"_coexisting_target_objects_unaffected", func(t *testing.T) {
				_, _, crA, pvcA, stsA, podA := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
				_, _, crB, pvcB, stsB, podB := newTestK8sFixture(t, tc.foreignTnt, tc.foreignProj, testK8sInstanceA)
				crB.UID = types.UID("cr-uid-foreign")
				pvcB.UID = types.UID("pvc-uid-foreign")
				podB.UID = types.UID("pod-uid-foreign")
				cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(crA, pvcA, stsA, podA, crB, pvcB, stsB, podB).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
				prober := NewK8sStorageSealProber(cli, newSSARClientset(true, false, nil, nil))
				resp, err := prober.InspectInstanceResourcesReadOnly(ctx, &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:              "r-iso-coexist",
					TenantId:               testK8sTenantA,
					ProjectId:              testK8sProjectA,
					InstanceId:             testK8sInstanceA,
					ExpectedDataGeneration: 3,
					ExpectedDataOwnerOpId:  "opr_owner_3",
				})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !resp.GetOk() || !resp.GetOwnershipVerified() || resp.GetCrUid() != "cr-uid-1" || resp.GetPvcUid() != "pvc-uid-1" || resp.GetCurrentPodUid() != "pod-uid-1" {
					t.Fatalf("expected clean target-namespace verification without foreign interference, got %+v", resp)
				}
			})
		}
	})

	t.Run("ownership_mismatch_matrix_always_false", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			build  func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest)
			wantCR bool
		}{
			{
				name: "in_namespace_cr_wrong_tenant_metadata",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					cr.Spec.TenantID = testK8sTenantB
					cr.Labels[k8s.LabelTenant] = testK8sTenantB
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-xt",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
			{
				name: "in_namespace_cr_wrong_project_metadata",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					cr.Spec.ProjectID = testK8sProjectB
					cr.Labels[k8s.LabelProject] = testK8sProjectB
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-xp",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
			{
				name: "wrong_expected_data_generation",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:              "r-gen",
						TenantId:               testK8sTenantA,
						ProjectId:              testK8sProjectA,
						InstanceId:             testK8sInstanceA,
						ExpectedDataGeneration: 4,
						ExpectedDataOwnerOpId:  "opr_owner_3",
					}
				},
				wantCR: true,
			},
			{
				name: "wrong_expected_data_owner_op_id",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:              "r-own",
						TenantId:               testK8sTenantA,
						ProjectId:              testK8sProjectA,
						InstanceId:             testK8sInstanceA,
						ExpectedDataGeneration: 3,
						ExpectedDataOwnerOpId:  "opr_other",
					}
				},
				wantCR: true,
			},
			{
				name: "pvc_missing_controller_owner_ref",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					pvc.OwnerReferences = nil
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-pvc-owner",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
			{
				name: "pvc_uid_mismatch_against_cr_status",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					pvc.UID = types.UID("pvc-uid-replaced")
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-pvc-uid",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
			{
				name: "pvc_data_generation_annotation_mismatch",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					pvc.Annotations[k8s.AnnotationDataGeneration] = "9"
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-pvc-ann",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
			{
				name: "unowned_rogue_pod",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					pod.OwnerReferences = nil
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-pod-unowned",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
			{
				name: "orphan_pvc_without_cr",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, _, pvc, _, _ := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					return []client.Object{pvc}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-orphan-pvc",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: false,
			},
			{
				name: "multiple_pvcs_for_same_instance",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					ns, name, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					extraPVC := pvc.DeepCopy()
					extraPVC.Name = name + "-extra"
					extraPVC.Namespace = ns
					extraPVC.UID = types.UID("pvc-uid-extra")
					return []client.Object{cr, pvc, extraPVC, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-multi-pvc",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
			{
				name: "cr_spec_status_generation_mismatch",
				build: func(t *testing.T) ([]client.Object, *tunnelv1.ProbeInstanceStorageSealRequest) {
					_, _, cr, pvc, sts, pod := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					cr.Status.DataGeneration = 2
					return []client.Object{cr, pvc, sts, pod}, &tunnelv1.ProbeInstanceStorageSealRequest{
						RequestId:  "r-status-gen",
						TenantId:   testK8sTenantA,
						ProjectId:  testK8sProjectA,
						InstanceId: testK8sInstanceA,
					}
				},
				wantCR: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				objs, req := tc.build(t)
				cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
				prober := NewK8sStorageSealProber(cli, newSSARClientset(true, false, nil, nil))
				resp, err := prober.InspectInstanceResourcesReadOnly(ctx, req)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !resp.GetOk() || resp.GetCrExists() != tc.wantCR || resp.GetOwnershipVerified() {
					t.Fatalf("expected ok=true crExists=%v ownership_verified=false, got %+v", tc.wantCR, resp)
				}
			})
		}
	})

	t.Run("validation_and_api_errors_fail_closed_through_agent", func(t *testing.T) {
		apiErr := errors.New("apiserver unavailable")
		for _, tc := range []struct {
			name     string
			prober   func(t *testing.T) StorageSealProber
			req      *tunnelv1.ProbeInstanceStorageSealRequest
			wantCode string
		}{
			{
				name: "nil_reader",
				prober: func(*testing.T) StorageSealProber {
					return NewK8sStorageSealProber(nil, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "err-nil-reader",
					InstanceId: testK8sInstanceA,
				},
				wantCode: "PROBE_FAILED:",
			},
			{
				name: "invalid_instance_id",
				prober: func(*testing.T) StorageSealProber {
					cli := fake.NewClientBuilder().WithScheme(scheme).Build()
					return NewK8sStorageSealProber(cli, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "err-bad-id",
					InstanceId: "ins_not_a_ulid",
				},
				wantCode: "PROBE_FAILED:",
			},
			{
				name: "missing_tenant_and_project_scope",
				prober: func(t *testing.T) StorageSealProber {
					cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
					return NewK8sStorageSealProber(cli, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "err-empty-scope",
					InstanceId: testK8sInstanceA,
				},
				wantCode: "PROBE_FAILED:",
			},
			{
				name: "partial_tenant_without_project",
				prober: func(*testing.T) StorageSealProber {
					cli := fake.NewClientBuilder().WithScheme(scheme).Build()
					return NewK8sStorageSealProber(cli, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "err-partial-scope",
					TenantId:   testK8sTenantA,
					InstanceId: testK8sInstanceA,
				},
				wantCode: "PROBE_FAILED:",
			},
			{
				name: "negative_expected_generation",
				prober: func(*testing.T) StorageSealProber {
					cli := fake.NewClientBuilder().WithScheme(scheme).Build()
					return NewK8sStorageSealProber(cli, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:              "err-neg-gen",
					TenantId:               testK8sTenantA,
					ProjectId:              testK8sProjectA,
					InstanceId:             testK8sInstanceA,
					ExpectedDataGeneration: -1,
				},
				wantCode: "PROBE_FAILED:",
			},
			{
				name: "cr_get_api_error",
				prober: func(*testing.T) StorageSealProber {
					cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
						Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
							if _, ok := obj.(*v1alpha1.AgentInstance); ok {
								return apiErr
							}
							return nil
						},
					}).Build()
					return NewK8sStorageSealProber(cli, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "err-cr-get",
					TenantId:   testK8sTenantA,
					ProjectId:  testK8sProjectA,
					InstanceId: testK8sInstanceA,
				},
				wantCode: "PROBE_FAILED:",
			},
			{
				name: "pvc_list_api_error",
				prober: func(*testing.T) StorageSealProber {
					cli := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
						List: func(_ context.Context, _ client.WithWatch, list client.ObjectList, _ ...client.ListOption) error {
							if _, ok := list.(*corev1.PersistentVolumeClaimList); ok {
								return apiErr
							}
							return nil
						},
					}).Build()
					return NewK8sStorageSealProber(cli, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "err-pvc-list",
					TenantId:   testK8sTenantA,
					ProjectId:  testK8sProjectA,
					InstanceId: testK8sInstanceA,
				},
				wantCode: "PROBE_FAILED:",
			},
			{
				name: "duplicate_cr_in_same_namespace_fails_closed",
				prober: func(t *testing.T) StorageSealProber {
					ns, name, cr1, _, _, _ := newTestK8sFixture(t, testK8sTenantA, testK8sProjectA, testK8sInstanceA)
					cr2 := cr1.DeepCopy()
					cr2.Name = name + "-dup"
					cr2.Namespace = ns
					cr2.UID = types.UID("cr-uid-dup")
					cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr1, cr2).WithInterceptorFuncs(readOnlyGuardFuncs(t)).Build()
					return NewK8sStorageSealProber(cli, nil)
				},
				req: &tunnelv1.ProbeInstanceStorageSealRequest{
					RequestId:  "err-dup-cr",
					TenantId:   testK8sTenantA,
					ProjectId:  testK8sProjectA,
					InstanceId: testK8sInstanceA,
				},
				wantCode: "PROBE_FAILED:",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				logger := slog.New(slog.NewTextHandler(io.Discard, nil))
				a := New(newFake(), nil, logger)
				sender := &opCaptureSender{}
				a.SetSender(sender)
				a.SetMigrationHandlers(tc.prober(t), nil)

				a.HandleControl(ctx, &tunnelv1.ControlMessage{
					Payload: &tunnelv1.ControlMessage_ProbeInstanceStorageSeal{
						ProbeInstanceStorageSeal: tc.req,
					},
				})
				a.Wait()
				if len(sender.msgs) != 1 {
					t.Fatalf("expected 1 probe result, got %d", len(sender.msgs))
				}
				res := sender.msgs[0].GetProbeInstanceStorageSealResult()
				if res == nil || res.GetOk() || !strings.HasPrefix(res.GetErrorCode(), tc.wantCode) {
					t.Fatalf("expected fail-closed %q, got %+v", tc.wantCode, res)
				}
			})
		}
	})
}
