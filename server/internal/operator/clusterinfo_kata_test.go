package operator

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	nodev1 "k8s.io/api/node/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestClusterInfoReportsKataForKataDeployHandlers(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := nodev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	rc := func(name string) *nodev1.RuntimeClass {
		return &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Handler: name}
	}
	for _, tc := range []struct {
		name    string
		classes []*nodev1.RuntimeClass
		want    bool
	}{
		{"kata-deploy", []*nodev1.RuntimeClass{rc("kata-qemu"), rc("kata-clh"), rc("gvisor")}, true},
		{"only confidential variants", []*nodev1.RuntimeClass{rc("kata-qemu-tdx"), rc("kata-qemu-snp")}, false},
		{"no kata", []*nodev1.RuntimeClass{rc("runsc")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fake.NewClientBuilder().WithScheme(scheme)
			for _, c := range tc.classes {
				b = b.WithObjects(c)
			}
			n := (&ClusterInfo{Reader: b.Build(), Logger: slog.New(slog.DiscardHandler)}).NodeInfo(context.Background())
			if got := slices.Contains(n.SandboxRuntimes, "kata-runtime"); got != tc.want {
				t.Fatalf("sandbox runtimes %v: kata-runtime %v, want %v", n.SandboxRuntimes, got, tc.want)
			}
		})
	}
}
