package docker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/opengent7/opengent/server/internal/nodeagent"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func BenchmarkEgressWriterRenderWith200(b *testing.B) {
	type ep struct {
		IPAddress string `json:"IPAddress"`
	}
	type netSettings struct {
		Networks map[string]ep `json:"Networks"`
	}
	type listItem struct {
		ID              string            `json:"Id"`
		Names           []string          `json:"Names"`
		State           string            `json:"State"`
		Labels          map[string]string `json:"Labels"`
		NetworkSettings netSettings       `json:"NetworkSettings"`
	}
	items := make([]listItem, 200)
	byName := make(map[string][]byte, 200)
	policy := &tunnelv1.EgressPolicy{
		Version: "v1",
		Policies: map[string]*tunnelv1.EgressRules{
			"tnt_bench/prj": {Rules: []*tunnelv1.EgressRule{{Domain: "api.example.com", Ports: []uint32{443}, Action: "allow"}}},
		},
	}
	for i := range items {
		id := fmt.Sprintf("ins_%03d", i)
		ip := fmt.Sprintf("10.213.%d.%d", i/16, (i%16)*16+2)
		netName := "og-" + id + "-net"
		ns := netSettings{Networks: map[string]ep{netName: {IPAddress: ip}}}
		items[i] = listItem{
			ID:    fmt.Sprintf("ctr-%03d", i),
			Names: []string{"/og-" + id},
			State: "running",
			Labels: map[string]string{
				docker.LabelManaged:  "true",
				docker.LabelInstance: id,
				docker.LabelTenant:   "tnt_bench",
			},
			NetworkSettings: ns,
		}
		raw, _ := json.Marshal(struct {
			ID              string      `json:"Id"`
			NetworkSettings netSettings `json:"NetworkSettings"`
		}{ID: items[i].ID, NetworkSettings: ns})
		byName["og-"+id] = raw
		policy.Instances = append(policy.Instances, &tunnelv1.EgressInstance{
			InstanceId: id,
			TenantId:   "tnt_bench",
			Policy:     "tnt_bench/prj",
		})
	}
	listJSON, _ := json.Marshal(items)

	var rpcs atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpcs.Add(1)
		path := r.URL.Path
		if idx := strings.Index(path, "/containers"); idx >= 0 {
			path = path[idx:]
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			_, _ = w.Write(listJSON)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			name := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
			if raw, ok := byName[name]; ok {
				_, _ = w.Write(raw)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	b.Setenv("DOCKER_HOST", "tcp://"+srv.Listener.Addr().String())
	b.Setenv("DOCKER_API_VERSION", "1.52")
	prov, err := docker.New(docker.Options{
		Egress: &docker.EgressOptions{Image: "egress:v1", PolicyDir: b.TempDir()},
	})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = prov.Close() }()

	w := &nodeagent.EgressWriter{Dir: b.TempDir(), Addr: prov}
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		n, err := w.RenderWith(ctx, policy, nil)
		if err != nil || n != 200 {
			b.Fatalf("RenderWith = (%d, %v)", n, err)
		}
	}
	b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
}

func TestEgressWriterRenderWithConcurrent200BatchRPC(t *testing.T) {
	type ep struct {
		IPAddress string `json:"IPAddress"`
	}
	type netSettings struct {
		Networks map[string]ep `json:"Networks"`
	}
	type listItem struct {
		ID              string            `json:"Id"`
		Names           []string          `json:"Names,omitempty"`
		State           string            `json:"State"`
		Labels          map[string]string `json:"Labels"`
		NetworkSettings *netSettings      `json:"NetworkSettings,omitempty"`
	}
	items := make([]listItem, 0, 200)
	policy := &tunnelv1.EgressPolicy{
		Version: "v1",
		Policies: map[string]*tunnelv1.EgressRules{
			"tnt_bench/prj": {Rules: []*tunnelv1.EgressRule{{Domain: "api.example.com", Ports: []uint32{443}, Action: "allow"}}},
		},
	}
	for i := range 200 {
		id := fmt.Sprintf("ins_%03d", i)
		policy.Instances = append(policy.Instances, &tunnelv1.EgressInstance{
			InstanceId: id,
			TenantId:   "tnt_bench",
			Policy:     "tnt_bench/prj",
		})
		switch {
		case i < 10:
		case i < 20:
			items = append(items, listItem{
				ID:    fmt.Sprintf("restarting-%03d", i),
				State: "restarting",
				Labels: map[string]string{
					docker.LabelManaged:  "true",
					docker.LabelInstance: id,
					docker.LabelTenant:   "tnt_bench",
				},
			})
		default:
			ip := fmt.Sprintf("10.213.%d.%d", i/16, (i%16)*16+2)
			items = append(items, listItem{
				ID:    fmt.Sprintf("ctr-%03d", i),
				Names: []string{"/og-" + id},
				State: "running",
				Labels: map[string]string{
					docker.LabelManaged:  "true",
					docker.LabelInstance: id,
					docker.LabelTenant:   "tnt_bench",
				},
				NetworkSettings: &netSettings{
					Networks: map[string]ep{"og-" + id + "-net": {IPAddress: ip}},
				},
			})
		}
	}
	items = append(items, listItem{ID: "unlabeled", State: "running"})
	listJSON, _ := json.Marshal(items)

	var listRPCs, inspectRPCs atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if idx := strings.Index(path, "/containers"); idx >= 0 {
			path = path[idx:]
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			listRPCs.Add(1)
			_, _ = w.Write(listJSON)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			inspectRPCs.Add(1)
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("DOCKER_HOST", "tcp://"+srv.Listener.Addr().String())
	t.Setenv("DOCKER_API_VERSION", "1.52")
	prov, err := docker.New(docker.Options{
		Egress: &docker.EgressOptions{Image: "egress:v1", PolicyDir: t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Close() }()

	w := &nodeagent.EgressWriter{Dir: t.TempDir(), Addr: prov}
	static := map[string]netip.Addr{"ins_000": netip.MustParseAddr("10.213.250.2")}

	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			n, err := w.RenderWith(context.Background(), policy, static)
			if err != nil {
				t.Errorf("RenderWith: %v", err)
				return
			}
			if n != 181 {
				t.Errorf("RenderWith resolved %d instances, want 181", n)
			}
		}()
	}
	wg.Wait()

	if inspectRPCs.Load() != 0 {
		t.Fatalf("expected 0 ContainerInspect RPCs with BatchAddrResolver, got %d", inspectRPCs.Load())
	}
	if listRPCs.Load() != workers {
		t.Fatalf("expected %d ContainerList RPCs (1 per RenderWith), got %d", workers, listRPCs.Load())
	}
}
