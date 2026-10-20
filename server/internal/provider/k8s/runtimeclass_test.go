package k8s

import (
	"context"
	"errors"
	"testing"

	nodev1 "k8s.io/api/node/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestRuntimeClassForKata(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := nodev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cluster := func(handlers ...string) *Cluster {
		b := fake.NewClientBuilder().WithScheme(scheme)
		for _, h := range handlers {
			b = b.WithObjects(&nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "rc-" + h}, Handler: h})
		}
		return NewCluster(b.Build())
	}
	ctx := context.Background()
	for _, tc := range []struct {
		handlers []string
		want     string
	}{
		{[]string{"kata-runtime", "kata-qemu"}, "rc-kata-runtime"},
		{[]string{"kata-clh", "kata-qemu", "kata-qemu-tdx"}, "rc-kata-qemu"},
		{[]string{"kata-clh"}, "rc-kata-clh"},
	} {
		if got, err := cluster(tc.handlers...).runtimeClassFor(ctx, "kata-runtime"); err != nil || got != tc.want {
			t.Errorf("%v: %q %v, want %q", tc.handlers, got, err, tc.want)
		}
	}
	if _, err := cluster("kata-qemu-tdx").runtimeClassFor(ctx, "kata-runtime"); !errors.Is(err, ErrNoRuntimeClass) {
		t.Errorf("confidential-only cluster: %v", err)
	}
	if got, err := cluster("runsc").runtimeClassFor(ctx, "runsc"); err != nil || got != "rc-runsc" {
		t.Errorf("gvisor: %q %v", got, err)
	}
}
