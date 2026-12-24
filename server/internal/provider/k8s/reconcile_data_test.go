package k8s

import (
	"context"
	"errors"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s/api/v1alpha1"
)

func ownedTestHome(t *testing.T, ai *v1alpha1.AgentInstance) *corev1.PersistentVolumeClaim {
	t.Helper()
	res, err := RenderInstance(ai)
	if err != nil {
		t.Fatal(err)
	}
	res.PVC.UID = "home-original"
	res.PVC.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(ai, v1alpha1.GroupVersion.WithKind("AgentInstance"))}
	return res.PVC
}

func dataSpec() EnsureSpec {
	s := ensureSpec("", false)
	s.DataOwnerOpID = ids.New(ids.Operation)
	s.AttemptID = s.DataOwnerOpID + ".1"
	s.AllowCreateData = ptr(true)
	s.FenceSeq = 1
	return s
}

func TestHomeLifecycle(t *testing.T) {
	ctx := context.Background()
	for _, tunnel := range []bool{false, true} {
		name := "operator"
		if tunnel {
			name = "platform"
		}
		t.Run(name, func(t *testing.T) {
			c := fakeCluster(t, false)
			k := NewCluster(c).WithTunnelOnly(tunnel)
			s := dataSpec()
			if _, err := k.Ensure(ctx, s); err != nil {
				t.Fatal(err)
			}
			reconcileInstance(t, c)
			ai := getInstance(t, c)
			pvc, err := readHome(ctx, c, ai)
			if err != nil || !ai.Status.DataCreationConsumed || ai.Status.HomePVCUID == "" || ai.Status.DataOwnerOpID != s.DataOwnerOpID || ai.Status.DataGeneration != 0 {
				t.Fatalf("initial home: %v %+v", err, ai.Status)
			}
			ai.Status.Phase = v1alpha1.PhaseRunning
			ai.Status.ObservedAttemptID = s.AttemptID
			if err := c.Status().Update(ctx, ai); err != nil {
				t.Fatal(err)
			}
			if err := k.VerifyHome(ctx, s, string(ai.UID)); err != nil {
				t.Fatal(err)
			}
			if _, err := k.Ensure(ctx, s); err != nil {
				t.Fatal(err)
			}
			reconcileInstance(t, c)
			if _, err := k.StopWithFence(ctx, instance, "op_2.1", "", 2, 0); err != nil {
				t.Fatal(err)
			}
			if err := c.Delete(ctx, pvc); err != nil {
				t.Fatal(err)
			}
			reconcileInstance(t, c)
			ai = getInstance(t, c)
			if ai.Status.Phase != v1alpha1.PhaseStopped || ai.Status.HomePVCUID != string(pvc.UID) || ai.Status.Message == "" {
				t.Fatalf("stopped: %+v", ai.Status)
			}
			sts := &appsv1.StatefulSet{}
			if err := c.Get(ctx, client.ObjectKeyFromObject(ai), sts); err != nil || *sts.Spec.Replicas != 0 {
				t.Fatalf("stop failed: %v", err)
			}
			s.AttemptID, s.FenceSeq, s.AllowCreateData = s.DataOwnerOpID+".3", 3, ptr(false)
			if _, err := k.Ensure(ctx, s); tunnel {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, provider.ErrDataAuthorization) {
				t.Fatalf("missing PVC with allowCreateData=false should fail before dispatch, got %v", err)
			}
			reconcileInstance(t, c)
			if err := c.Get(ctx, client.ObjectKeyFromObject(pvc), &corev1.PersistentVolumeClaim{}); !apierrors.IsNotFound(err) {
				t.Fatalf("missing PVC recreated: %v", err)
			}
			pvc.UID, pvc.ResourceVersion = "replacement", ""
			if err := c.Create(ctx, pvc); err != nil {
				t.Fatal(err)
			}
			reconcileInstance(t, c)
			ai = getInstance(t, c)
			if ai.Status.HomePVCUID == string(pvc.UID) || ai.Status.Message == "" {
				t.Fatalf("replacement adopted or not reported: %+v", ai.Status)
			}
			if err := c.Get(ctx, client.ObjectKeyFromObject(ai), sts); err != nil || *sts.Spec.Replicas != 0 {
				t.Fatalf("resumed with replacement: %v", err)
			}
		})
	}
}

func TestNewGenerationRequiresOldPVCAbsence(t *testing.T) {
	ctx := context.Background()
	for _, withPVC := range []bool{false, true} {
		t.Run(fmt.Sprintf("old pvc present=%t", withPVC), func(t *testing.T) {
			c := fakeCluster(t, false)
			k := NewCluster(c)
			old := dataSpec()
			if _, err := k.Ensure(ctx, old); err != nil {
				t.Fatal(err)
			}
			reconcileInstance(t, c)
			ai := getInstance(t, c)
			pvc := &corev1.PersistentVolumeClaim{}
			if err := c.Get(ctx, client.ObjectKey{Namespace: ai.Namespace, Name: ai.Name + "-home"}, pvc); err != nil {
				t.Fatal(err)
			}
			if !withPVC {
				if err := c.Delete(ctx, pvc); err != nil {
					t.Fatal(err)
				}
			}
			owner := ids.New(ids.Operation)
			next := old
			next.AttemptID, next.DataOwnerOpID, next.DataGeneration = owner+".1", owner, 1
			if _, err := k.Ensure(ctx, next); withPVC {
				if !errors.Is(err, provider.ErrDataAuthorization) {
					t.Fatalf("old PVC should block generation change, got %v", err)
				}
				return
			} else if err != nil {
				t.Fatal(err)
			}
			reconcileInstance(t, c)
			got := getInstance(t, c)
			if got.Status.DataGeneration != 1 || got.Status.DataOwnerOpID != owner || !got.Status.DataCreationConsumed || got.Status.HomePVCUID == "" {
				t.Fatalf("new generation not latched: %+v", got.Status)
			}
		})
	}
}

func TestHomeAuthorization(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		mutate func(*EnsureSpec)
	}{
		{"other owner", func(s *EnsureSpec) { s.DataOwnerOpID = "op_2" }},
		{"missing owner", func(s *EnsureSpec) { s.DataOwnerOpID = "" }},
		{"negative", func(s *EnsureSpec) { s.DataGeneration = -1 }},
		{"withdraw", func(s *EnsureSpec) { s.AttemptID += WithdrawSuffix }},
		{"partial", func(s *EnsureSpec) { s.AllowCreateData = nil }},
		{"no grant", func(s *EnsureSpec) { s.AllowCreateData = ptr(false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fakeCluster(t, false)
			s := dataSpec()
			tc.mutate(&s)
			if _, err := NewCluster(c).Ensure(ctx, s); !errors.Is(err, provider.ErrDataAuthorization) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestHomeLegacyUpgrade(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		mutate func(*corev1.PersistentVolumeClaim)
	}{
		{"owned", nil},
		{"foreign controller", func(p *corev1.PersistentVolumeClaim) { p.OwnerReferences[0].UID = "replacement" }},
		{"foreign tenant", func(p *corev1.PersistentVolumeClaim) { p.Labels[LabelTenant] = "other" }},
		{"foreign project", func(p *corev1.PersistentVolumeClaim) { p.Labels[LabelProject] = "other" }},
		{"unmanaged", func(p *corev1.PersistentVolumeClaim) { delete(p.Labels, LabelManagedBy) }},
		{"partial markers", func(p *corev1.PersistentVolumeClaim) { p.Annotations = map[string]string{dataGeneration: "0"} }},
		{"lost", func(p *corev1.PersistentVolumeClaim) { p.Status.Phase = corev1.ClaimLost }},
		{"missing", func(p *corev1.PersistentVolumeClaim) { p.Name += "-other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ai := sample()
			ai.UID = "old"
			ai.Labels = instanceLabels(ai.Spec)
			pvc := ownedTestHome(t, ai)
			if tc.mutate != nil {
				tc.mutate(pvc)
			}
			c := fakeCluster(t, false, ai, pvc)
			s := dataSpec()
			s.AllowCreateData, s.DataOwnerOpID = ptr(false), ""
			if _, err := NewCluster(c).Ensure(ctx, s); tc.mutate != nil {
				if err == nil {
					t.Fatal("unverified legacy PVC was accepted")
				}
				return
			} else if err != nil {
				t.Fatal(err)
			}
			reconcileInstance(t, c)
			got := getInstance(t, c)
			if got.Status.HomePVCUID != string(pvc.UID) || !got.Status.DataCreationConsumed {
				t.Fatalf("missing legacy proof: %+v", got.Status)
			}
		})
	}
}

func TestGenerationAuthorizationBoundary(t *testing.T) {
	ctx := t.Context()
	initial := dataSpec()
	c := fakeCluster(t, false)
	k := NewCluster(c)
	if _, err := k.Ensure(ctx, initial); err != nil {
		t.Fatal(err)
	}
	reconcileInstance(t, c)
	initial.AllowCreateData = ptr(false)
	if _, err := k.Ensure(ctx, initial); err != nil {
		t.Fatal(err)
	}
	reconcileInstance(t, c)
	ai := getInstance(t, c)
	original, err := readHome(ctx, c, ai)
	if err != nil {
		t.Fatal(err)
	}

	newData := dataSpec()
	newData.DataGeneration, newData.FenceSeq = 1, 2
	if _, err := k.Ensure(ctx, newData); !errors.Is(err, errHomeMismatch) {
		t.Fatalf("new grant must not replace an existing PVC: %v", err)
	}
	current, err := readHome(ctx, c, getInstance(t, c))
	if err != nil || current.UID != original.UID {
		t.Fatalf("rejected generation changed the original PVC: %v", err)
	}
	if err := c.Delete(ctx, original); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*EnsureSpec)
	}{
		{"different operation", func(s *EnsureSpec) { s.AttemptID = ids.New(ids.Operation) + ".1" }},
		{"unowned generation", func(s *EnsureSpec) { s.DataOwnerOpID = "" }},
		{"negative generation", func(s *EnsureSpec) { s.DataGeneration = -1 }},
		{"no creation grant", func(s *EnsureSpec) { s.AllowCreateData = ptr(false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := newData
			tc.mutate(&spec)
			if _, err := k.Ensure(ctx, spec); !errors.Is(err, provider.ErrDataAuthorization) {
				t.Fatalf("invalid generation grant: %v", err)
			}
			if getInstance(t, c).ResourceVersion != ai.ResourceVersion {
				t.Fatal("rejected request changed the AgentInstance")
			}
			if _, err := readHome(ctx, c, ai); !apierrors.IsNotFound(err) {
				t.Fatalf("rejected request did not leave the PVC absent: %v", err)
			}
		})
	}
	if _, err := k.Ensure(ctx, newData); err != nil {
		t.Fatalf("authorized generation did not recover after rejected probes: %v", err)
	}
	if _, err := k.Ensure(ctx, newData); err != nil {
		t.Fatalf("same attempt replay before reconciliation: %v", err)
	}
	reconcileInstance(t, c)
	installed := getInstance(t, c)
	rotated, err := readHome(ctx, c, installed)
	if err != nil || rotated.UID == original.UID || rotated.Annotations[dataOwner] != newData.DataOwnerOpID ||
		installed.Status.DataGeneration != newData.DataGeneration || installed.Status.DataOwnerOpID != newData.DataOwnerOpID ||
		!installed.Status.DataCreationConsumed || installed.Status.HomePVCUID != string(rotated.UID) {
		t.Fatalf("authorized generation not installed: %v, status=%+v", err, installed.Status)
	}
	retry := newData
	retry.AttemptID, retry.FenceSeq = newData.DataOwnerOpID+".2", 3
	if _, err := k.Ensure(ctx, retry); err != nil {
		t.Fatalf("same owner retry: %v", err)
	}
	if _, err := k.Ensure(ctx, newData); !errors.Is(err, ErrAttemptSuperseded) {
		t.Fatalf("late first attempt: %v", err)
	}
	reconcileInstance(t, c)
	got := getInstance(t, c)
	current, err = readHome(ctx, c, got)
	if err != nil || current.UID != rotated.UID || got.Status.HomePVCUID != string(rotated.UID) || got.Spec.AttemptID != retry.AttemptID {
		t.Fatalf("retry failed to preserve the authorized PVC and latest attempt: %v, status=%+v", err, got.Status)
	}
}

func TestStoppedLegacyBootstrapMigration(t *testing.T) {
	ai := sample()
	ai.UID = "legacy-cr"
	ai.Spec.Running = false
	ai.Spec.BootstrapEnv = bootstrapEnv()
	c := fakeCluster(t, false, ai)
	reconcileInstance(t, c)
	got := getInstance(t, c)
	if len(got.Spec.BootstrapEnv) != 0 || got.Status.Phase != v1alpha1.PhaseStopped {
		t.Fatal("stopped CR retained legacy bootstrap data")
	}
	sec, err := getBootstrapSecret(t, c)
	if err != nil || !metav1.IsControlledBy(sec, ai) || len(sec.Data) == 0 {
		t.Fatalf("missing migrated Secret: %v", err)
	}
	if _, err := readHome(t.Context(), c, ai); !apierrors.IsNotFound(err) {
		t.Fatalf("legacy migration created a PVC: %v", err)
	}
}

func TestLegacyHomeRepeatedWake(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                                  string
		tunnel, emptyOwner, previouslyLatched bool
		generation                            int32
	}{
		{name: "operator"},
		{name: "api", tunnel: true},
		{name: "already observed by reconciler", previouslyLatched: true},
		{name: "rebuilt before upgrade", generation: 2, tunnel: true, previouslyLatched: true},
		{name: "legacy empty owner", emptyOwner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ai := sample()
			ai.UID = "legacy-cr"
			ai.Labels = instanceLabels(ai.Spec)
			ai.Spec.Running = false
			pvc := ownedTestHome(t, ai)
			c := fakeCluster(t, false, ai, pvc)
			if tc.previouslyLatched {
				reconcileInstance(t, c)
			}
			k := NewCluster(c).WithTunnelOnly(tc.tunnel)
			s := dataSpec()
			s.AllowCreateData, s.DataGeneration = ptr(false), tc.generation
			if tc.emptyOwner {
				s.DataOwnerOpID = ""
			}
			for i := range 2 {
				if i > 0 {
					s.AttemptID = ids.New(ids.Operation) + ".1"
					s.FenceSeq += 2
				}
				if tc.tunnel {
					req := provider.EnsureRequest{
						Instance:  provider.Instance{ID: instance, TenantID: tenant, ProjectID: project},
						AttemptID: s.AttemptID, DataProtection: true, DataOwnerOpID: s.DataOwnerOpID, DataGeneration: s.DataGeneration,
					}
					if err := preflightAPIHome(ctx, c, req); err != nil {
						t.Fatalf("API preflight on wake %d: %v", i+1, err)
					}
				}
				if _, err := k.Ensure(ctx, s); err != nil {
					t.Fatalf("wake %d: %v", i+1, err)
				}
				reconcileInstance(t, c)
				got := getInstance(t, c)
				if got.Status.HomePVCUID != string(pvc.UID) || !got.Status.DataCreationConsumed ||
					got.Status.DataOwnerOpID != s.DataOwnerOpID || got.Status.DataGeneration != tc.generation || got.Status.Phase == v1alpha1.PhaseFailed {
					t.Fatalf("wake %d: %+v", i+1, got.Status)
				}
				home, err := readHome(ctx, c, got)
				if err != nil || home.UID != pvc.UID || home.Annotations[dataOwner] != s.DataOwnerOpID {
					t.Fatalf("unexpected home on wake %d: %v", i+1, err)
				}
				got.Status.Phase, got.Status.ObservedAttemptID = v1alpha1.PhaseRunning, s.AttemptID
				if err := c.Status().Update(ctx, got); err != nil {
					t.Fatal(err)
				}
				if err := k.VerifyHome(ctx, s, string(ai.UID)); err != nil {
					t.Fatal(err)
				}
				if _, err := k.StopWithFence(ctx, instance, ids.New(ids.Operation)+".1", "", s.FenceSeq+1, 0); err != nil {
					t.Fatal(err)
				}
				reconcileInstance(t, c)
			}
		})
	}
}

func TestConsumedHomeDoesNotRecreateMissingPVC(t *testing.T) {
	ctx := context.Background()
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			s := dataSpec()
			if legacy {
				s = ensureSpec("", false)
			}
			c := fakeCluster(t, false)
			ai, err := NewCluster(c).Ensure(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			ai.Status.DataCreationConsumed = true
			ai.Status.DataOwnerOpID = s.DataOwnerOpID
			if err := c.Status().Update(ctx, ai); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				reconcileInstance(t, c)
			}
			got := getInstance(t, c)
			if !got.Status.DataCreationConsumed || got.Status.HomePVCUID != "" || got.Status.Phase != v1alpha1.PhaseFailed {
				t.Fatalf("missing PVC was recreated after ambiguous CREATE: %+v", got.Status)
			}
			if _, err := readHome(ctx, c, got); !apierrors.IsNotFound(err) {
				t.Fatalf("unexpected home: %v", err)
			}
		})
	}
}

func TestDeleteOwnedUnusablePVC(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		mutate func(*corev1.PersistentVolumeClaim)
		reject bool
	}{
		{"lost", func(p *corev1.PersistentVolumeClaim) { p.Status.Phase = corev1.ClaimLost }, false},
		{"terminating", func(p *corev1.PersistentVolumeClaim) {
			p.DeletionTimestamp = ptr(metav1.Now())
			p.Finalizers = []string{"kubernetes.io/pvc-protection"}
		}, false},
		{"replaced", func(p *corev1.PersistentVolumeClaim) { p.UID = "replacement" }, true},
		{"foreign", func(p *corev1.PersistentVolumeClaim) { p.OwnerReferences[0].UID = "other" }, true},
		{"tenant", func(p *corev1.PersistentVolumeClaim) { p.Labels[LabelTenant] = "other" }, true},
		{"generation", func(p *corev1.PersistentVolumeClaim) { p.Annotations[dataGeneration] = "1" }, true},
		{"operation", func(p *corev1.PersistentVolumeClaim) { p.Annotations[dataOwner] = ids.New(ids.Operation) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ai := sample()
			ai.UID = "original-cr"
			ai.Labels = instanceLabels(ai.Spec)
			ai.Spec.AllowCreateData, ai.Spec.DataOwnerOpID = ptr(false), ids.New(ids.Operation)
			pvc := ownedTestHome(t, ai)
			pvc.Annotations = homeAnnotations(ai)
			ai.Status.HomePVCUID = string(pvc.UID)
			ai.Status.DataCreationConsumed = true
			ai.Status.DataOwnerOpID = ai.Spec.DataOwnerOpID
			tc.mutate(pvc)
			c := fakeCluster(t, false, ai, pvc)
			if _, err := readHome(ctx, c, ai); !errors.Is(err, errHomeMismatch) {
				t.Fatalf("unsafe PVC allowed for startup: %v", err)
			}
			k := NewCluster(c)
			for range 2 {
				err := k.DeleteFor(ctx, tenant, project, instance, "op_purge.1", 2)
				if tc.reject {
					if !errors.Is(err, errHomeMismatch) {
						t.Fatalf("delete must reject wrong PVC: %v", err)
					}
					getInstance(t, c)
					return
				}
				if err != nil {
					t.Fatalf("delete matching PVC: %v", err)
				}
			}
			if _, err := k.FindDirect(ctx, instance); !errors.Is(err, ErrNotFound) {
				t.Fatalf("CR still present after delete: %v", err)
			}
			if absent, err := VerifyInstanceAbsent(ctx, c, tenant, project, instance); err != nil || absent {
				t.Fatalf("GC still pending, proof=%t err=%v", absent, err)
			}
		})
	}
}

func TestHomeAmbiguousCreate(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"lost response", "unknown absent", "rejected"} {
		t.Run(mode, func(t *testing.T) {
			base := fakeCluster(t, false).(client.WithWatch)
			creates := 0
			c := interceptor.NewClient(base, interceptor.Funcs{
				Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if _, ok := obj.(*corev1.PersistentVolumeClaim); ok && len((&client.CreateOptions{}).ApplyOptions(opts).DryRun) == 0 {
						creates++
						if creates == 1 {
							if mode == "lost response" {
								if err := cl.Create(ctx, obj, opts...); err != nil {
									return err
								}
							}
							if mode == "rejected" {
								return apierrors.NewForbidden(schema.GroupResource{Resource: "persistentvolumeclaims"}, obj.GetName(), nil)
							}
							return context.DeadlineExceeded
						}
					}
					return cl.Create(ctx, obj, opts...)
				},
			})
			ai, err := NewCluster(c).Ensure(ctx, dataSpec())
			if err != nil {
				t.Fatal(err)
			}
			_, err = (&Reconciler{Client: c}).Reconcile(ctx, clientObjectKeyRequest(ai))
			if mode != "rejected" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected lost response: %v", err)
			}
			reconcileInstance(t, c)
			got := getInstance(t, c)
			if mode == "unknown absent" {
				if creates != 1 || !got.Status.DataCreationConsumed || got.Status.HomePVCUID != "" || got.Status.Phase != v1alpha1.PhaseFailed {
					t.Fatalf("ambiguous CREATE retried without evidence: creates=%d status=%+v", creates, got.Status)
				}
				rebuild := dataSpec()
				rebuild.DataGeneration, rebuild.FenceSeq = 1, 2
				if _, err := NewCluster(c).Ensure(ctx, rebuild); err != nil {
					t.Fatal(err)
				}
				reconcileInstance(t, c)
				got = getInstance(t, c)
				if got.Status.DataGeneration != rebuild.DataGeneration || got.Status.DataOwnerOpID != rebuild.DataOwnerOpID {
					t.Fatalf("wrong rebuild receipt: %+v", got.Status)
				}
			}
			wantCreates := 2
			if mode == "lost response" {
				wantCreates = 1
			}
			if got.Status.HomePVCUID == "" || creates != wantCreates {
				t.Fatalf("same-owner recovery failed: mode=%s creates=%d status=%+v", mode, creates, got.Status)
			}
		})
	}
}
