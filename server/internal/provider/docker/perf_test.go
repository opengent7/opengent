package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func benchDockerProvider(b *testing.B, h http.Handler, opts Options) *Provider {
	b.Helper()
	srv := httptest.NewServer(h)
	b.Cleanup(srv.Close)
	httpClient := srv.Client()
	if tr, ok := httpClient.Transport.(*http.Transport); ok {
		cloned := tr.Clone()
		cloned.MaxIdleConnsPerHost = 64
		httpClient = &http.Client{Transport: cloned}
	}
	cli, err := client.New(
		client.WithHTTPClient(httpClient),
		client.WithHost("tcp://"+srv.Listener.Addr().String()),
		client.WithAPIVersion("1.52"),
	)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = cli.Close() })
	return &Provider{cli: cli, opts: opts}
}

func BenchmarkDockerRunningUsage200(b *testing.B) {
	type item struct {
		ID     string            `json:"Id"`
		State  string            `json:"State"`
		Labels map[string]string `json:"Labels"`
	}
	items := make([]item, 200)
	for i := range items {
		items[i] = item{
			ID:    fmt.Sprintf("ctr-%03d", i),
			State: "running",
			Labels: map[string]string{
				LabelManaged:     "true",
				LabelInstance:    fmt.Sprintf("ins_%03d", i),
				LabelTenant:      "tnt_bench",
				LabelCPUMillis:   "1000",
				LabelMemoryBytes: fmt.Sprintf("%d", 1<<30),
			},
		}
	}
	listJSON, _ := json.Marshal(items)
	inspectJSON := []byte(`{"HostConfig":{"NanoCpus":1000000000,"Memory":1073741824}}`)

	var rpcs atomic.Int64
	p := benchDockerProvider(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpcs.Add(1)
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			_, _ = w.Write(listJSON)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			_, _ = w.Write(inspectJSON)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})

	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		cpu, mem, n, err := p.RunningUsage(ctx)
		if err != nil || n != 200 || cpu != 200_000 || mem != 200*(1<<30) {
			b.Fatalf("RunningUsage = (%d, %d, %d, %v)", cpu, mem, n, err)
		}
	}
	b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
}

func BenchmarkDockerExternalUsage200(b *testing.B) {
	type item struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
	}
	items := make([]item, 200)
	for i := range items {
		items[i] = item{
			ID:     fmt.Sprintf("ext-%03d", i),
			Labels: map[string]string{"com.example": "external"},
		}
	}
	listJSON, _ := json.Marshal(items)
	inspectJSON := []byte(`{"HostConfig":{"NanoCpus":500000000,"Memory":536870912}}`)

	var rpcs atomic.Int64
	p := benchDockerProvider(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpcs.Add(1)
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			_, _ = w.Write(listJSON)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			_, _ = w.Write(inspectJSON)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})

	ctx := context.Background()
	if _, _, err := p.ExternalUsage(ctx); err != nil {
		b.Fatal(err)
	}
	rpcs.Store(0)
	b.ResetTimer()
	for range b.N {
		cpu, mem, err := p.ExternalUsage(ctx)
		if err != nil || cpu != 100_000 || mem != 200*(512<<20) {
			b.Fatalf("ExternalUsage = (%d, %d, %v)", cpu, mem, err)
		}
	}
	b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
}

func BenchmarkDockerList200(b *testing.B) {
	type item struct {
		ID     string            `json:"Id"`
		State  string            `json:"State"`
		Labels map[string]string `json:"Labels"`
	}
	items := make([]item, 200)
	for i := range items {
		items[i] = item{
			ID:    fmt.Sprintf("ctr-%03d", i),
			State: "running",
			Labels: map[string]string{
				LabelManaged:  "true",
				LabelInstance: fmt.Sprintf("ins_%03d", i),
				LabelTenant:   "tnt_bench",
			},
		}
	}
	listJSON, _ := json.Marshal(items)
	p := benchDockerProvider(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			_, _ = w.Write(listJSON)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			time.Sleep(150 * time.Microsecond)
			_, _ = w.Write([]byte(`{"Id":"mismatch"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})

	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		list, err := p.List(ctx)
		if err != nil || len(list) != 200 {
			b.Fatalf("List = (%d, %v)", len(list), err)
		}
	}
}

func BenchmarkDockerManagedInstanceNetworks200(b *testing.B) {
	type ipamCfg struct {
		Subnet string `json:"Subnet"`
	}
	type ipam struct {
		Config []ipamCfg `json:"Config"`
	}
	type netItem struct {
		Name     string            `json:"Name"`
		ID       string            `json:"Id"`
		Internal bool              `json:"Internal"`
		Labels   map[string]string `json:"Labels"`
		IPAM     ipam              `json:"IPAM"`
	}
	nets := make([]netItem, 200)
	byID := make(map[string][]byte, 200)
	for i := range nets {
		id := fmt.Sprintf("ins_%03d", i)
		netID := fmt.Sprintf("net-%03d", i)
		sub := fmt.Sprintf("10.213.%d.%d/28", i/16, (i%16)*16)
		n := netItem{
			Name:     "og-" + id + "-net",
			ID:       netID,
			Internal: true,
			Labels: map[string]string{
				LabelManaged:  "true",
				LabelInstance: id,
				LabelTenant:   "tnt_bench",
			},
			IPAM: ipam{Config: []ipamCfg{{Subnet: sub}}},
		}
		nets[i] = n
		raw, _ := json.Marshal(n)
		byID[netID] = raw
	}
	listJSON, _ := json.Marshal(nets)
	var rpcs atomic.Int64
	p := benchDockerProvider(b, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rpcs.Add(1)
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/networks":
			_, _ = w.Write(listJSON)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/networks/"):
			id := strings.TrimPrefix(path, "/networks/")
			if raw, ok := byID[id]; ok {
				_, _ = w.Write(raw)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{Egress: &EgressOptions{}})

	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		got, err := p.managedInstanceNetworks(ctx)
		if err != nil || len(got) != 200 {
			b.Fatalf("managedInstanceNetworks = (%d, %v)", len(got), err)
		}
	}
	b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
}

func TestDockerBatchBadConditions200Containers(t *testing.T) {
	type ep struct {
		IPAddress string `json:"IPAddress"`
	}
	type netSettings struct {
		Networks map[string]ep `json:"Networks"`
	}
	type item struct {
		ID              string            `json:"Id"`
		State           string            `json:"State"`
		Labels          map[string]string `json:"Labels"`
		NetworkSettings *netSettings      `json:"NetworkSettings,omitempty"`
	}
	var items []item
	wantRunning := 0
	wantCPU := int64(0)
	wantMem := int64(0)
	for i := range 200 {
		id := fmt.Sprintf("ins_%03d", i)
		switch {
		case i < 20:
			items = append(items, item{ID: fmt.Sprintf("unlabeled-%03d", i), State: "running"})
		case i < 40:
			items = append(items, item{
				ID:    fmt.Sprintf("restarting-%03d", i),
				State: "restarting",
				Labels: map[string]string{
					LabelManaged:     "true",
					LabelInstance:    id,
					LabelTenant:      "tnt_a",
					LabelCPUMillis:   "500",
					LabelMemoryBytes: "268435456",
				},
			})
			wantRunning++
			wantCPU += 500
			wantMem += 268435456
		case i < 50:
			items = append(items, item{
				ID:    fmt.Sprintf("legacy-%03d", i),
				State: "running",
				Labels: map[string]string{
					LabelManaged:  "true",
					LabelInstance: id,
					LabelTenant:   "tnt_a",
				},
			})
			if i%2 == 0 {
				wantRunning++
				wantCPU += 1000
				wantMem += 536870912
			}
		default:
			ip := fmt.Sprintf("10.213.%d.%d", i/16, (i%16)*16+2)
			items = append(items, item{
				ID:    fmt.Sprintf("ok-%03d", i),
				State: "running",
				Labels: map[string]string{
					LabelManaged:     "true",
					LabelInstance:    id,
					LabelTenant:      "tnt_a",
					LabelCPUMillis:   "1000",
					LabelMemoryBytes: "1073741824",
				},
				NetworkSettings: &netSettings{
					Networks: map[string]ep{"og-" + id + "-net": {IPAddress: ip}},
				},
			})
			wantRunning++
			wantCPU += 1000
			wantMem += 1073741824
		}
	}
	listJSON, _ := json.Marshal(items)
	var listRPCs, inspectRPCs atomic.Int64
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			listRPCs.Add(1)
			_, _ = w.Write(listJSON)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/legacy-") && strings.HasSuffix(path, "/json"):
			inspectRPCs.Add(1)
			var idx int
			_, _ = fmt.Sscanf(strings.TrimPrefix(path, "/containers/legacy-"), "%d/json", &idx)
			if idx%2 != 0 {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"no such container"}`))
				return
			}
			_, _ = w.Write([]byte(`{"HostConfig":{"NanoCpus":1000000000,"Memory":536870912}}`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			inspectRPCs.Add(1)
			_, _ = w.Write([]byte(`{"Id":"mismatch"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{Egress: &EgressOptions{}})

	ctx := context.Background()
	cpu, mem, running, err := p.RunningUsage(ctx)
	if err != nil {
		t.Fatalf("RunningUsage: %v", err)
	}
	if cpu != wantCPU || mem != wantMem || running != wantRunning {
		t.Fatalf("RunningUsage = (cpu=%d, mem=%d, running=%d), want (%d, %d, %d)", cpu, mem, running, wantCPU, wantMem, wantRunning)
	}
	if got := inspectRPCs.Load(); got != 10 {
		t.Fatalf("RunningUsage inspect RPCs = %d, want 10 (only legacy containers)", got)
	}

	ids := make([]string, 200)
	for i := range ids {
		ids[i] = fmt.Sprintf("ins_%03d", i)
	}
	listRPCs.Store(0)
	inspectRPCs.Store(0)
	addrs, err := p.InstanceAddrs(ctx, ids)
	if err != nil {
		t.Fatalf("InstanceAddrs: %v", err)
	}
	if len(addrs) != 150 {
		t.Fatalf("InstanceAddrs resolved %d addresses, want 150", len(addrs))
	}
	if listRPCs.Load() != 1 || inspectRPCs.Load() != 0 {
		t.Fatalf("InstanceAddrs RPCs = (list=%d, inspect=%d), want (1, 0)", listRPCs.Load(), inspectRPCs.Load())
	}
}
