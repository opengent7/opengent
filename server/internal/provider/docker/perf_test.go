package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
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
		Names           []string          `json:"Names,omitempty"`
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
				Names: []string{"/og-" + id},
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

	targets := make([]InstanceAddrTarget, 200)
	for i := range targets {
		targets[i] = InstanceAddrTarget{InstanceID: fmt.Sprintf("ins_%03d", i), TenantID: "tnt_a"}
	}
	listRPCs.Store(0)
	inspectRPCs.Store(0)
	addrs, err := p.InstanceAddrs(ctx, targets)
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

func TestDockerInstanceAddrsSecurityAndConflictMatrix(t *testing.T) {
	type ep struct {
		IPAddress string `json:"IPAddress"`
	}
	type netSettings struct {
		Networks map[string]ep `json:"Networks"`
	}
	type item struct {
		ID              string            `json:"Id"`
		Names           []string          `json:"Names"`
		State           string            `json:"State"`
		Labels          map[string]string `json:"Labels"`
		NetworkSettings *netSettings      `json:"NetworkSettings"`
	}
	items := []item{
		{
			ID:     "ctr-tenant-mismatch",
			Names:  []string{"/og-ins_wrong_tenant"},
			State:  "running",
			Labels: map[string]string{LabelManaged: "true", LabelInstance: "ins_wrong_tenant", LabelTenant: "tnt_other"},
			NetworkSettings: &netSettings{Networks: map[string]ep{
				"og-ins_wrong_tenant-net": {IPAddress: "10.213.1.2"},
			}},
		},
		{
			ID:     "ctr-noncanonical-name",
			Names:  []string{"/spoofed-name"},
			State:  "running",
			Labels: map[string]string{LabelManaged: "true", LabelInstance: "ins_bad_name", LabelTenant: "tnt_a"},
			NetworkSettings: &netSettings{Networks: map[string]ep{
				"og-ins_bad_name-net": {IPAddress: "10.213.2.2"},
			}},
		},
		{
			ID:     "ctr-dup-1",
			Names:  []string{"/og-ins_dup"},
			State:  "running",
			Labels: map[string]string{LabelManaged: "true", LabelInstance: "ins_dup", LabelTenant: "tnt_a"},
			NetworkSettings: &netSettings{Networks: map[string]ep{
				"og-ins_dup-net": {IPAddress: "10.213.3.2"},
			}},
		},
		{
			ID:     "ctr-dup-2",
			Names:  []string{"/og-ins_dup-stale"},
			State:  "running",
			Labels: map[string]string{LabelManaged: "true", LabelInstance: "ins_dup", LabelTenant: "tnt_a"},
			NetworkSettings: &netSettings{Networks: map[string]ep{
				"og-ins_dup-net": {IPAddress: "10.213.3.3"},
			}},
		},
		{
			ID:     "ctr-multinet",
			Names:  []string{"/og-ins_multi"},
			State:  "running",
			Labels: map[string]string{LabelManaged: "true", LabelInstance: "ins_multi", LabelTenant: "tnt_a"},
			NetworkSettings: &netSettings{Networks: map[string]ep{
				"bridge":            {IPAddress: "172.17.0.99"},
				"og-ins_multi-net":  {IPAddress: "10.213.4.2"},
				"unrelated-overlay": {IPAddress: "192.168.50.5"},
			}},
		},
		{
			ID:     "ctr-tenant-net",
			Names:  []string{"/og-ins_tnet"},
			State:  "running",
			Labels: map[string]string{LabelManaged: "true", LabelInstance: "ins_tnet", LabelTenant: "tnt_a"},
			NetworkSettings: &netSettings{Networks: map[string]ep{
				"bridge":   {IPAddress: "172.17.0.100"},
				"og-tnt_a": {IPAddress: "10.213.5.2"},
			}},
		},
	}
	listJSON, _ := json.Marshal(items)
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && path == "/containers/json" {
			_, _ = w.Write(listJSON)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}), Options{Egress: &EgressOptions{}})

	got, err := p.InstanceAddrs(context.Background(), []InstanceAddrTarget{
		{InstanceID: "ins_wrong_tenant", TenantID: "tnt_a"},
		{InstanceID: "ins_bad_name", TenantID: "tnt_a"},
		{InstanceID: "ins_dup", TenantID: "tnt_a"},
		{InstanceID: "ins_multi", TenantID: "tnt_a"},
		{InstanceID: "ins_tnet", TenantID: "tnt_a"},
	})
	if err != nil {
		t.Fatalf("InstanceAddrs: %v", err)
	}
	if _, ok := got["ins_wrong_tenant"]; ok {
		t.Fatal("tenant-mismatched container must be rejected")
	}
	if _, ok := got["ins_bad_name"]; ok {
		t.Fatal("non-canonical container name must be rejected")
	}
	if _, ok := got["ins_dup"]; ok {
		t.Fatal("ambiguous duplicate containers for same instance must be excluded")
	}
	if got["ins_multi"] != netip.MustParseAddr("10.213.4.2") {
		t.Fatalf("ins_multi = %v, want 10.213.4.2", got["ins_multi"])
	}
	if got["ins_tnet"] != netip.MustParseAddr("10.213.5.2") {
		t.Fatalf("ins_tnet = %v, want 10.213.5.2", got["ins_tnet"])
	}
}

func TestDockerRunBoundedMidFlightCancelPropagatesError(t *testing.T) {
	t.Run("managedInstanceNetworks", func(t *testing.T) {
		type netItem struct {
			Name     string            `json:"Name"`
			ID       string            `json:"Id"`
			Internal bool              `json:"Internal"`
			Labels   map[string]string `json:"Labels"`
		}
		nets := make([]netItem, 40)
		for i := range nets {
			id := fmt.Sprintf("ins_%03d", i)
			nets[i] = netItem{
				Name:     "og-" + id + "-net",
				ID:       fmt.Sprintf("net-%03d", i),
				Internal: true,
				Labels:   map[string]string{LabelManaged: "true", LabelInstance: id, LabelTenant: "tnt_a"},
			}
		}
		listJSON, _ := json.Marshal(nets)
		ctx, cancel := context.WithCancel(context.Background())
		var inspected atomic.Int32
		p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && path == "/networks" {
				_, _ = w.Write(listJSON)
				return
			}
			if r.Method == http.MethodGet && strings.HasPrefix(path, "/networks/") {
				if inspected.Add(1) == 1 {
					cancel()
				}
				netID := strings.TrimPrefix(path, "/networks/")
				var idx int
				_, _ = fmt.Sscanf(netID, "net-%d", &idx)
				id := fmt.Sprintf("ins_%03d", idx)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Name":     "og-" + id + "-net",
					"Id":       fmt.Sprintf("net-%03d", idx),
					"Internal": true,
					"Labels": map[string]string{
						LabelManaged:  "true",
						LabelInstance: id,
						LabelTenant:   "tnt_a",
					},
					"IPAM": map[string]any{
						"Config": []map[string]string{{"Subnet": fmt.Sprintf("10.213.%d.%d/28", idx/16, (idx%16)*16)}},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}), Options{Egress: &EgressOptions{}})

		got, err := p.managedInstanceNetworks(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("managedInstanceNetworks mid-flight cancel = (len=%d, err=%v), want context.Canceled", len(got), err)
		}
	})

	t.Run("List", func(t *testing.T) {
		type item struct {
			ID     string            `json:"Id"`
			State  string            `json:"State"`
			Labels map[string]string `json:"Labels"`
		}
		items := make([]item, 40)
		for i := range items {
			items[i] = item{
				ID:     fmt.Sprintf("ctr-%03d", i),
				State:  "running",
				Labels: map[string]string{LabelManaged: "true", LabelInstance: fmt.Sprintf("ins_%03d", i), LabelTenant: "tnt_a"},
			}
		}
		listJSON, _ := json.Marshal(items)
		ctx, cancel := context.WithCancel(context.Background())
		var inspected atomic.Int32
		p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && path == "/containers/json" {
				_, _ = w.Write(listJSON)
				return
			}
			if r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json") {
				if inspected.Add(1) == 1 {
					cancel()
				}
				_, _ = w.Write([]byte(`{"Id":"mismatch"}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}), Options{})

		got, err := p.List(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("List mid-flight cancel = (len=%d, err=%v), want context.Canceled", len(got), err)
		}
	})
}

func TestDockerRunningUsageTTLReinspectsDriftedHostConfig(t *testing.T) {
	var (
		mu          sync.Mutex
		liveNanoCPU int64 = 1_000_000_000
		liveMemory  int64 = 1 << 30
		now               = time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	)
	var listRPCs, inspectRPCs atomic.Int64
	p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			listRPCs.Add(1)
			_, _ = w.Write([]byte(`[
				{"Id":"ctr-labeled","State":"running","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_labeled","opengent.tenant_id":"tnt_a","opengent.cpu_millis":"1000","opengent.memory_bytes":"1073741824"}},
				{"Id":"ctr-legacy","State":"running","Labels":{"opengent.managed":"true","opengent.instance_id":"ins_legacy","opengent.tenant_id":"tnt_a"}}
			]`))
		case r.Method == http.MethodGet && path == "/containers/ctr-legacy/json":
			inspectRPCs.Add(1)
			mu.Lock()
			cpu, mem := liveNanoCPU, liveMemory
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"HostConfig":{"NanoCpus":%d,"Memory":%d}}`, cpu, mem)
		default:
			t.Errorf("unexpected inspect for labeled container: %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}), Options{})
	p.usageCacheTTL = 60 * time.Second
	p.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	ctx := context.Background()
	cpu, mem, running, err := p.RunningUsage(ctx)
	if err != nil || running != 2 || cpu != 2000 || mem != 2<<30 || inspectRPCs.Load() != 1 {
		t.Fatalf("initial RunningUsage = (%d, %d, %d, %v) inspects=%d", cpu, mem, running, err, inspectRPCs.Load())
	}

	mu.Lock()
	liveNanoCPU = 2_000_000_000
	liveMemory = 2 << 30
	now = now.Add(30 * time.Second)
	mu.Unlock()

	cpu, mem, running, err = p.RunningUsage(ctx)
	if err != nil || running != 2 || cpu != 2000 || mem != 2<<30 || inspectRPCs.Load() != 1 {
		t.Fatalf("within-TTL RunningUsage = (%d, %d, %d, %v) inspects=%d", cpu, mem, running, err, inspectRPCs.Load())
	}

	mu.Lock()
	now = now.Add(46 * time.Second)
	mu.Unlock()

	cpu, mem, running, err = p.RunningUsage(ctx)
	if err != nil || running != 2 || cpu != 3000 || mem != 3<<30 || inspectRPCs.Load() != 2 {
		t.Fatalf("post-TTL RunningUsage = (%d, %d, %d, %v) inspects=%d, want (3000, %d, 2, nil) inspects=2", cpu, mem, running, err, inspectRPCs.Load(), int64(3<<30))
	}

	cpu, mem, running, err = p.RunningUsage(ctx)
	if err != nil || running != 2 || cpu != 3000 || mem != 3<<30 || inspectRPCs.Load() != 2 {
		t.Fatalf("re-cached RunningUsage = (%d, %d, %d, %v) inspects=%d, want inspects=2", cpu, mem, running, err, inspectRPCs.Load())
	}
}
