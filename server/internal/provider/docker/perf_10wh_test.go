package docker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/go-units"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

type pipeListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn, 64),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) dialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	c1, c2 := net.Pipe()
	select {
	case l.ch <- c2:
		return c1, nil
	case <-l.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

func newPipeDockerProvider(tb testing.TB, h http.Handler, opts Options) *Provider {
	tb.Helper()
	ln := newPipeListener()
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	tr := &http.Transport{
		DialContext:         ln.dialContext,
		MaxIdleConnsPerHost: 64,
		MaxIdleConns:        128,
	}
	httpClient := &http.Client{Transport: tr}
	cli, err := client.New(
		client.WithHost("http://127.0.0.1:2375"),
		client.WithHTTPClient(httpClient),
		client.WithDialContext(ln.dialContext),
		client.WithAPIVersion("1.52"),
	)
	if err != nil {
		_ = ln.Close()
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		_ = cli.Close()
		tr.CloseIdleConnections()
		_ = srv.Close()
		_ = ln.Close()
		<-done
	})
	return &Provider{cli: cli, opts: opts}
}

type perf10WHDaemon struct {
	mu            sync.RWMutex
	containers    []perf10WHContainer
	byID          map[string]*perf10WHContainer
	byName        map[string]*perf10WHContainer
	listDelay     time.Duration
	inspectDelay  time.Duration
	execDelay     time.Duration
	stopDelay     time.Duration
	connectDelay  time.Duration
	now           time.Time
	rpcs          atomic.Int64
	listCalls     atomic.Int64
	inspectCalls  atomic.Int64
	execCalls     atomic.Int64
	stopCalls     atomic.Int64
	connectCalls  atomic.Int64
	execSeq       atomic.Int64
	execOwner     sync.Map
	egressNets    map[string]struct{}
	egressManaged []string
}

type perf10WHContainer struct {
	id             string
	instanceID     string
	tenantID       string
	startedAt      time.Time
	state          string
	statusOverride string
	identityState  string
	cpuMillis      int64
	memBytes       int64
	labeled        bool
	external       bool
	inspectHook    func()
	execHook       func()
}

func newPerf10WHDaemon(n int, baseNow time.Time, startOffset time.Duration, labeled bool) *perf10WHDaemon {
	d := &perf10WHDaemon{
		containers: make([]perf10WHContainer, n),
		byID:       make(map[string]*perf10WHContainer, n),
		byName:     make(map[string]*perf10WHContainer, n),
		now:        baseNow,
	}
	for i := range n {
		inst := fmt.Sprintf("ins_%04d", i)
		cid := fmt.Sprintf("cid-%04d", i)
		d.containers[i] = perf10WHContainer{
			id:            cid,
			instanceID:    inst,
			tenantID:      "tnt_bench",
			startedAt:     baseNow.Add(-startOffset),
			state:         "running",
			identityState: "valid",
			cpuMillis:     1000,
			memBytes:      1 << 30,
			labeled:       labeled,
		}
		d.byID[cid] = &d.containers[i]
		d.byName[containerName(inst)] = &d.containers[i]
	}
	return d
}

func (d *perf10WHDaemon) resetCounters() {
	d.rpcs.Store(0)
	d.listCalls.Store(0)
	d.inspectCalls.Store(0)
	d.execCalls.Store(0)
	d.stopCalls.Store(0)
	d.connectCalls.Store(0)
}

func (d *perf10WHDaemon) currentTime() time.Time {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.now
}

func (d *perf10WHDaemon) advance(delta time.Duration) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.now = d.now.Add(delta)
	return d.now
}

func sleepWithCtx(ctx context.Context, dur time.Duration) bool {
	if dur <= 0 {
		return true
	}
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (d *perf10WHDaemon) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.rpcs.Add(1)
		path := strings.TrimPrefix(r.URL.Path, "/v1.52")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && path == "/containers/json":
			d.listCalls.Add(1)
			if !sleepWithCtx(r.Context(), d.listDelay) {
				return
			}
			d.mu.RLock()
			now := d.now
			type item struct {
				ID     string            `json:"Id"`
				Names  []string          `json:"Names"`
				State  string            `json:"State"`
				Status string            `json:"Status"`
				Labels map[string]string `json:"Labels"`
			}
			items := make([]item, len(d.containers))
			for i := range d.containers {
				c := &d.containers[i]
				var labels map[string]string
				if c.external {
					labels = map[string]string{"com.example": "external"}
				} else {
					labels = map[string]string{
						LabelManaged:  "true",
						LabelInstance: c.instanceID,
						LabelTenant:   c.tenantID,
					}
					if c.labeled {
						labels[LabelCPUMillis] = fmt.Sprintf("%d", c.cpuMillis)
						labels[LabelMemoryBytes] = fmt.Sprintf("%d", c.memBytes)
					}
				}
				up := now.Sub(c.startedAt)
				if up < 0 {
					up = 0
				}
				status := c.statusOverride
				if status == "" {
					switch c.state {
					case "running":
						status = "Up " + units.HumanDuration(up)
					case "paused":
						status = "Up " + units.HumanDuration(up) + " (Paused)"
					case "restarting":
						status = "Restarting (1) 2 seconds ago"
					default:
						status = "Exited (0) 1 minute ago"
					}
				}
				items[i] = item{
					ID:     c.id,
					Names:  []string{"/" + containerName(c.instanceID)},
					State:  c.state,
					Status: status,
					Labels: labels,
				}
			}
			d.mu.RUnlock()
			_ = json.NewEncoder(w).Encode(items)

		case r.Method == http.MethodGet && path == "/containers/"+egressContainer+"/json":
			d.inspectCalls.Add(1)
			if !sleepWithCtx(r.Context(), d.inspectDelay) {
				return
			}
			d.mu.RLock()
			nets := make(map[string]map[string]any, len(d.egressNets)+1)
			nets[egressOutNetwork] = map[string]any{"GwPriority": 1}
			for n := range d.egressNets {
				nets[n] = map[string]any{"GwPriority": 0}
			}
			d.mu.RUnlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "egress-cid",
				"Config": map[string]any{
					"Image": "egress:v1",
					"Labels": map[string]string{
						LabelManaged: "true",
						LabelEgress:  "true",
					},
				},
				"HostConfig": map[string]any{
					"Mounts": []map[string]any{{
						"Type":   "bind",
						"Source": "/tmp/egress-policy",
						"Target": egressPolicyTarget,
					}},
				},
				"State": map[string]any{
					"Running": true,
					"Status":  "running",
				},
				"NetworkSettings": map[string]any{
					"Networks": nets,
				},
			})

		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			d.inspectCalls.Add(1)
			if !sleepWithCtx(r.Context(), d.inspectDelay) {
				return
			}
			key := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
			d.mu.RLock()
			c := d.byID[key]
			if c == nil {
				c = d.byName[key]
			}
			if c == nil {
				d.mu.RUnlock()
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"no such container"}`))
				return
			}
			cp := *c
			d.mu.RUnlock()
			if cp.inspectHook != nil {
				cp.inspectHook()
			}
			labels := map[string]string{
				LabelManaged:  "true",
				LabelInstance: cp.instanceID,
				LabelTenant:   cp.tenantID,
			}
			if cp.external {
				labels = map[string]string{"com.example": "external"}
			} else if cp.labeled {
				labels[LabelCPUMillis] = fmt.Sprintf("%d", cp.cpuMillis)
				labels[LabelMemoryBytes] = fmt.Sprintf("%d", cp.memBytes)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":    cp.id,
				"Name":  "/" + containerName(cp.instanceID),
				"Image": "sha256:runtime-img",
				"State": map[string]any{
					"Running":    cp.state == "running" || cp.state == "paused",
					"Paused":     cp.state == "paused",
					"Restarting": cp.state == "restarting",
					"Status":     cp.state,
					"StartedAt":  cp.startedAt.UTC().Format(time.RFC3339Nano),
				},
				"Config": map[string]any{
					"Image":  "runtime:v1",
					"Labels": labels,
					"Env": []string{
						"OPENGENT_INSTANCE_ID=" + cp.instanceID,
						"OPENGENT_IDENTITY_DIR=" + runtimeIdentityDir,
						envTunnelTokenDelivery + "=" + tunnelTokenDeliveryFile,
					},
				},
				"HostConfig": map[string]any{
					"NanoCpus": cp.cpuMillis * 1_000_000,
					"Memory":   cp.memBytes,
					"Tmpfs":    map[string]string{"/var/lib/opengent-runtime": "rw,nosuid,nodev,noexec"},
				},
			})

		case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/exec"):
			d.execCalls.Add(1)
			cid := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/exec")
			eid := fmt.Sprintf("exec-%d", d.execSeq.Add(1))
			d.execOwner.Store(eid, cid)
			_, _ = fmt.Fprintf(w, `{"Id":%q}`, eid)

		case r.Method == http.MethodPost && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start"):
			_, _ = io.Copy(io.Discard, r.Body)
			if !sleepWithCtx(r.Context(), d.execDelay) {
				return
			}
			eid := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/start")
			cidAny, _ := d.execOwner.Load(eid)
			cid, _ := cidAny.(string)
			d.mu.RLock()
			c := d.byID[cid]
			state := "valid"
			var hook func()
			if c != nil {
				state = c.identityState
				hook = c.execHook
			}
			d.mu.RUnlock()
			if hook != nil {
				hook()
			}
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			_ = rw.Flush()
			payload := state + "\n"
			var hdr [8]byte
			hdr[0] = 1
			binary.BigEndian.PutUint32(hdr[4:], uint32(len(payload))) //nolint:gosec // bounded payload
			_, _ = conn.Write(hdr[:])
			_, _ = io.WriteString(conn, payload)

		case r.Method == http.MethodGet && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/json"):
			eid := strings.TrimSuffix(strings.TrimPrefix(path, "/exec/"), "/json")
			cidAny, _ := d.execOwner.LoadAndDelete(eid)
			cid, _ := cidAny.(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ID":          eid,
				"ContainerID": cid,
				"Running":     false,
				"ExitCode":    0,
			})

		case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/start"):
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
			key := strings.TrimPrefix(path, "/containers/")
			d.mu.Lock()
			if c := d.byID[key]; c != nil {
				delete(d.byID, c.id)
				delete(d.byName, containerName(c.instanceID))
			} else if c := d.byName[key]; c != nil {
				delete(d.byID, c.id)
				delete(d.byName, containerName(c.instanceID))
			}
			d.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodPost && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/stop"):
			d.stopCalls.Add(1)
			if !sleepWithCtx(r.Context(), d.stopDelay) {
				return
			}
			key := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/stop")
			d.mu.Lock()
			c := d.byID[key]
			if c == nil {
				c = d.byName[key]
			}
			if c != nil {
				c.state = "exited"
			}
			d.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		case r.Method == http.MethodGet && path == "/networks":
			d.mu.RLock()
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
			var items []netItem
			if len(d.egressManaged) > 0 {
				for i, inst := range d.egressManaged {
					items = append(items, netItem{
						Name:     "og-" + inst + "-net",
						ID:       fmt.Sprintf("net-%04d", i),
						Internal: true,
						Labels: map[string]string{
							LabelManaged:  "true",
							LabelInstance: inst,
							LabelTenant:   "tnt_bench",
						},
						IPAM: ipam{Config: []ipamCfg{{Subnet: fmt.Sprintf("10.213.%d.%d/28", i/16, (i%16)*16)}}},
					})
				}
			} else {
				for i := range d.containers {
					c := &d.containers[i]
					items = append(items, netItem{
						Name:     "og-" + c.instanceID + "-net",
						ID:       fmt.Sprintf("net-%04d", i),
						Internal: false,
						Labels: map[string]string{
							LabelManaged:  "true",
							LabelInstance: c.instanceID,
							LabelTenant:   c.tenantID,
						},
						IPAM: ipam{Config: []ipamCfg{{Subnet: fmt.Sprintf("10.213.%d.%d/28", i/16, (i%16)*16)}}},
					})
				}
			}
			d.mu.RUnlock()
			_ = json.NewEncoder(w).Encode(items)

		case r.Method == http.MethodPost && strings.HasPrefix(path, "/networks/") && strings.HasSuffix(path, "/connect"):
			d.connectCalls.Add(1)
			if !sleepWithCtx(r.Context(), d.connectDelay) {
				return
			}
			netName := strings.TrimSuffix(strings.TrimPrefix(path, "/networks/"), "/connect")
			d.mu.Lock()
			if d.egressNets == nil {
				d.egressNets = make(map[string]struct{})
			}
			d.egressNets[netName] = struct{}{}
			d.mu.Unlock()
			w.WriteHeader(http.StatusOK)

		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	})
}

func BenchmarkPerf10WHRunningUsage500Cold(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var totalRPCs, totalInspects int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		d := newPerf10WHDaemon(500, base, 10*time.Minute, true)
		d.listDelay = 1 * time.Millisecond
		d.inspectDelay = 1500 * time.Microsecond
		p := newPipeDockerProvider(b, d.handler(), Options{})
		p.usageCacheTTL = 60 * time.Second
		p.now = d.currentTime
		b.StartTimer()
		cpu, mem, n, err := p.RunningUsage(ctx)
		if err != nil || n != 500 || cpu != 500_000 || mem != 500*(1<<30) {
			b.Fatalf("RunningUsage = (%d, %d, %d, %v)", cpu, mem, n, err)
		}
		b.StopTimer()
		totalRPCs += d.rpcs.Load()
		totalInspects += d.inspectCalls.Load()
	}
	b.ReportMetric(float64(totalRPCs)/float64(b.N), "rpcs/op")
	b.ReportMetric(float64(totalInspects)/float64(b.N), "inspects/op")
}

func BenchmarkPerf10WHRunningUsage500Steady15sTicks(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var totalRPCs, totalInspects, peakSteadyInspects int64
	var peakSteadyTickNs int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		d := newPerf10WHDaemon(500, base, 10*time.Minute, true)
		d.listDelay = 1 * time.Millisecond
		d.inspectDelay = 1500 * time.Microsecond
		p := newPipeDockerProvider(b, d.handler(), Options{})
		p.usageCacheTTL = 60 * time.Second
		p.now = d.currentTime
		for tick := range 5 {
			if tick > 0 {
				d.advance(15 * time.Second)
			}
			if _, _, n, err := p.RunningUsage(ctx); err != nil || n != 500 {
				b.Fatalf("warmup tick %d RunningUsage = (%d, %v)", tick, n, err)
			}
		}
		d.resetCounters()
		var runPeakInspects int64
		var runPeakNs int64
		b.StartTimer()
		for range 8 {
			d.advance(15 * time.Second)
			beforeInsp := d.inspectCalls.Load()
			t0 := time.Now()
			cpu, mem, n, err := p.RunningUsage(ctx)
			dur := time.Since(t0).Nanoseconds()
			if err != nil || n != 500 || cpu != 500_000 || mem != 500*(1<<30) {
				b.Fatalf("RunningUsage = (%d, %d, %d, %v)", cpu, mem, n, err)
			}
			deltaInsp := d.inspectCalls.Load() - beforeInsp
			if deltaInsp > runPeakInspects {
				runPeakInspects = deltaInsp
			}
			if dur > runPeakNs {
				runPeakNs = dur
			}
		}
		b.StopTimer()
		totalRPCs += d.rpcs.Load()
		totalInspects += d.inspectCalls.Load()
		peakSteadyInspects += runPeakInspects
		peakSteadyTickNs += runPeakNs
	}
	b.ReportMetric(float64(totalRPCs)/float64(b.N), "rpcs/op")
	b.ReportMetric(float64(totalInspects)/float64(b.N), "inspects/op")
	b.ReportMetric(float64(peakSteadyInspects)/float64(b.N), "peak_inspects/tick")
	b.ReportMetric(float64(peakSteadyTickNs)/float64(b.N)/1e6, "peak_ms/tick")
}

func BenchmarkPerf10WHList500TwentyTicks(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var totalRPCs, totalInspects, totalExecs int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		d := newPerf10WHDaemon(500, base, 10*time.Minute, true)
		d.listDelay = 1 * time.Millisecond
		d.inspectDelay = 1500 * time.Microsecond
		d.execDelay = 10 * time.Millisecond
		p := newPipeDockerProvider(b, d.handler(), Options{})
		p.now = d.currentTime
		b.StartTimer()
		for tick := range 20 {
			if tick > 0 {
				d.advance(15 * time.Second)
			}
			list, err := p.List(ctx)
			if err != nil || len(list) != 500 {
				b.Fatalf("tick %d List = (%d, %v)", tick, len(list), err)
			}
		}
		b.StopTimer()
		totalRPCs += d.rpcs.Load()
		totalInspects += d.inspectCalls.Load()
		totalExecs += d.execCalls.Load()
	}
	b.ReportMetric(float64(totalRPCs)/float64(b.N), "rpcs/op")
	b.ReportMetric(float64(totalInspects)/float64(b.N), "inspects/op")
	b.ReportMetric(float64(totalExecs)/float64(b.N), "execs/op")
}

func BenchmarkPerf10WHStatusSingle(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	b.Run("Cold", func(b *testing.B) {
		var totalRPCs, totalInspects, totalExecs int64
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
			d.inspectDelay = 1500 * time.Microsecond
			d.execDelay = 10 * time.Millisecond
			p := newPipeDockerProvider(b, d.handler(), Options{})
			p.now = d.currentTime
			b.StartTimer()
			st, err := p.Status(ctx, "ins_0000")
			if err != nil || st.State != StateRunning || st.Detail != "running" {
				b.Fatalf("Status = (%+v, %v)", st, err)
			}
			b.StopTimer()
			totalRPCs += d.rpcs.Load()
			totalInspects += d.inspectCalls.Load()
			totalExecs += d.execCalls.Load()
		}
		b.ReportMetric(float64(totalRPCs)/float64(b.N), "rpcs/op")
		b.ReportMetric(float64(totalInspects)/float64(b.N), "inspects/op")
		b.ReportMetric(float64(totalExecs)/float64(b.N), "execs/op")
	})

	b.Run("Warm", func(b *testing.B) {
		d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
		d.inspectDelay = 1500 * time.Microsecond
		d.execDelay = 10 * time.Millisecond
		p := newPipeDockerProvider(b, d.handler(), Options{})
		p.now = d.currentTime
		if _, err := p.Status(ctx, "ins_0000"); err != nil {
			b.Fatal(err)
		}
		d.resetCounters()
		b.ResetTimer()
		for range b.N {
			st, err := p.Status(ctx, "ins_0000")
			if err != nil || st.State != StateRunning || st.Detail != "running" {
				b.Fatalf("Status = (%+v, %v)", st, err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(d.rpcs.Load())/float64(b.N), "rpcs/op")
		b.ReportMetric(float64(d.inspectCalls.Load())/float64(b.N), "inspects/op")
		b.ReportMetric(float64(d.execCalls.Load())/float64(b.N), "execs/op")
	})
}

func BenchmarkPerf10WHBadConditionSlowDockerd(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var totalRPCs, totalInspects, totalExecs int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		d := newPerf10WHDaemon(100, base, 10*time.Minute, true)
		d.listDelay = 5 * time.Millisecond
		d.inspectDelay = 10 * time.Millisecond
		d.execDelay = 50 * time.Millisecond
		p := newPipeDockerProvider(b, d.handler(), Options{})
		p.now = d.currentTime
		b.StartTimer()
		for tick := range 5 {
			if tick > 0 {
				d.advance(15 * time.Second)
			}
			list, err := p.List(ctx)
			if err != nil || len(list) != 100 {
				b.Fatalf("tick %d List = (%d, %v)", tick, len(list), err)
			}
		}
		b.StopTimer()
		totalRPCs += d.rpcs.Load()
		totalInspects += d.inspectCalls.Load()
		totalExecs += d.execCalls.Load()
	}
	b.ReportMetric(float64(totalRPCs)/float64(b.N), "rpcs/op")
	b.ReportMetric(float64(totalInspects)/float64(b.N), "inspects/op")
	b.ReportMetric(float64(totalExecs)/float64(b.N), "execs/op")
}

func BenchmarkPerf10WHBadConditionStopRouted200(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	var totalRPCs, totalStops int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		d := newPerf10WHDaemon(200, base, 10*time.Minute, true)
		d.inspectDelay = 1500 * time.Microsecond
		d.stopDelay = 10 * time.Millisecond
		p := newPipeDockerProvider(b, d.handler(), Options{Egress: &EgressOptions{Routed: true}})
		b.StartTimer()
		stopped, err := p.StopRoutedInstances(ctx)
		if err != nil || stopped != 200 {
			b.Fatalf("StopRoutedInstances = (%d, %v)", stopped, err)
		}
		b.StopTimer()
		totalRPCs += d.rpcs.Load()
		totalStops += d.stopCalls.Load()
	}
	b.ReportMetric(float64(totalRPCs)/float64(b.N), "rpcs/op")
	b.ReportMetric(float64(totalStops)/float64(b.N), "stops/op")
}

func BenchmarkPerf10WHBadConditionEnsureEgressOn100(b *testing.B) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	ipam := []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.213.0.0/28")}}
	var totalRPCs, totalInspects, totalConnects int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		d := newPerf10WHDaemon(0, base, 10*time.Minute, true)
		d.inspectDelay = 1500 * time.Microsecond
		d.connectDelay = 3 * time.Millisecond
		d.egressNets = make(map[string]struct{}, 100)
		d.egressManaged = make([]string, 100)
		for i := range 100 {
			inst := fmt.Sprintf("ins_%04d", i)
			d.egressManaged[i] = inst
			d.egressNets["og-"+inst+"-net"] = struct{}{}
		}
		p := newPipeDockerProvider(b, d.handler(), Options{
			Egress: &EgressOptions{Image: "egress:v1", PolicyDir: "/tmp/egress-policy"},
		})
		b.StartTimer()
		if _, err := p.ensureEgressOn(ctx, "og-ins_0000-net", ipam); err != nil {
			b.Fatalf("ensureEgressOn: %v", err)
		}
		b.StopTimer()
		totalRPCs += d.rpcs.Load()
		totalInspects += d.inspectCalls.Load()
		totalConnects += d.connectCalls.Load()
	}
	b.ReportMetric(float64(totalRPCs)/float64(b.N), "rpcs/op")
	b.ReportMetric(float64(totalInspects)/float64(b.N), "inspects/op")
	b.ReportMetric(float64(totalConnects)/float64(b.N), "connects/op")
}

func TestPerf10WHBaselineCancelPropagates(t *testing.T) {
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	d := newPerf10WHDaemon(50, base, 10*time.Minute, true)
	d.inspectDelay = 5 * time.Millisecond
	d.stopDelay = 20 * time.Millisecond
	p := newPipeDockerProvider(t, d.handler(), Options{Egress: &EgressOptions{Routed: true}})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := p.StopRoutedInstances(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || d.rpcs.Load() == 0 {
		t.Fatalf("StopRoutedInstances cancelled ctx = %v (rpcs=%d), want DeadlineExceeded with rpcs>0", err, d.rpcs.Load())
	}
}

func TestParseDockerUpDurationBoundaryMatrix(t *testing.T) {
	const hourRoundingSlack = 30 * time.Minute
	tests := []struct {
		status string
		want   time.Duration
		ok     bool
	}{
		{"", 0, false},
		{"Up", 0, false},
		{"Up ", 0, false},
		{"up 5 minutes", 0, false},
		{"UP 5 minutes", 0, false},
		{"Created", 0, false},
		{"Dead", 0, false},
		{"Removal In Progress", 0, false},
		{"Exited (0) 5 minutes ago", 0, false},
		{"Restarting (1) 2 seconds ago", 0, false},
		{"Restarting (0) 5 minutes ago", 0, false},
		{"Up Less than a second", 0, false},
		{"Up Less than a second (healthy)", 0, false},
		{"Up About a minute", 0, false},
		{"Up About a minute (healthy)", 0, false},
		{"Up 0 seconds", 0, false},
		{"Up 0 minutes", 0, false},
		{"Up -5 minutes", 0, false},
		{"Up +5 minutes", 0, false},
		{"Up 02 minutes", 0, false},
		{"Up 1 seconds", 0, false},
		{"Up 2 second", 0, false},
		{"Up 60 seconds", 0, false},
		{"Up 999 seconds", 0, false},
		{"Up 1 minute", 0, false},
		{"Up 1 minutes", 0, false},
		{"Up 60 minutes", 0, false},
		{"Up 120 minutes", 0, false},
		{"Up 1 hour", 0, false},
		{"Up 1 hours", 0, false},
		{"Up 48 hours", 0, false},
		{"Up 72 hours", 0, false},
		{"Up 1 day", 0, false},
		{"Up 1 days", 0, false},
		{"Up 14 days", 0, false},
		{"Up 30 days", 0, false},
		{"Up 1 week", 0, false},
		{"Up 1 weeks", 0, false},
		{"Up 9 weeks", 0, false},
		{"Up 12 weeks", 0, false},
		{"Up 1 month", 0, false},
		{"Up 1 months", 0, false},
		{"Up 25 months", 0, false},
		{"Up 36 months", 0, false},
		{"Up 1 year", 0, false},
		{"Up 1 years", 0, false},
		{"Up 293 years", 0, false},
		{"Up 5 minutes (Paused)", 0, false},
		{"Up 5 minutes (paused)", 0, false},
		{"Up 5 minutes (Restarting)", 0, false},
		{"Up 5 minutes (unhealthy)", 0, false},
		{"Up 5 minutes (health: starting)", 0, false},
		{"Up 5 minutes (unknown)", 0, false},
		{"Up 5 minutes (Paused) (healthy)", 0, false},
		{"Up 5 minutes (healthy) (Paused)", 0, false},
		{"Up 5 minutes (healthy) (healthy)", 0, false},
		{"Up  5 minutes", 0, false},
		{"Up 5  minutes", 0, false},
		{"Up 5 minutes ", 0, false},
		{"Up 5\tminutes", 0, false},
		{"Up 5 minutes ago", 0, false},
		{"Up 5 minutes extra", 0, false},
		{"Up 999999999999999999999 years", 0, false},
		{"Up 5 centuries", 0, false},
		{"Up 5 ms", 0, false},
		{"Up 5 s", 0, false},
		{"Up 5 mins", 0, false},
		{"Up 5 hrs", 0, false},
		{"Up 1 second", time.Second, true},
		{"Up 2 seconds", 2 * time.Second, true},
		{"Up 3 seconds", 3 * time.Second, true},
		{"Up 59 seconds", 59 * time.Second, true},
		{"Up 2 minutes", 2 * time.Minute, true},
		{"Up 59 minutes", 59 * time.Minute, true},
		{"Up About an hour", 30 * time.Minute, true},
		{"Up About an hour (healthy)", 30 * time.Minute, true},
		{"Up 2 hours", 2*time.Hour - hourRoundingSlack, true},
		{"Up 3 hours", 3*time.Hour - hourRoundingSlack, true},
		{"Up 47 hours", 47*time.Hour - hourRoundingSlack, true},
		{"Up 2 days", 48*time.Hour - hourRoundingSlack, true},
		{"Up 13 days", 13*24*time.Hour - hourRoundingSlack, true},
		{"Up 2 weeks", 14*24*time.Hour - hourRoundingSlack, true},
		{"Up 8 weeks", 56*24*time.Hour - hourRoundingSlack, true},
		{"Up 2 months", 60*24*time.Hour - hourRoundingSlack, true},
		{"Up 24 months", 720*24*time.Hour - hourRoundingSlack, true},
		{"Up 2 years", 730*24*time.Hour - hourRoundingSlack, true},
		{"Up 292 years", 292*365*24*time.Hour - hourRoundingSlack, true},
		{"Up 5 minutes (healthy)", 5 * time.Minute, true},
		{"Up 3 hours (healthy)", 3*time.Hour - hourRoundingSlack, true},
	}
	for _, tc := range tests {
		got, ok := parseDockerUpDuration(tc.status)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseDockerUpDuration(%q) = (%v, %v), want (%v, %v)", tc.status, got, ok, tc.want, tc.ok)
		}
	}

	samples := []time.Duration{
		0,
		500 * time.Millisecond,
		999 * time.Millisecond,
		time.Second,
		1999 * time.Millisecond,
		2 * time.Second,
		59*time.Second + 999*time.Millisecond,
		time.Minute,
		119*time.Second + 999*time.Millisecond,
		2 * time.Minute,
		59*time.Minute + 59*time.Second,
		60 * time.Minute,
		89*time.Minute + 59*time.Second,
		90 * time.Minute,
		149*time.Minute + 59*time.Second,
		150 * time.Minute,
		47*time.Hour + 29*time.Minute,
		47*time.Hour + 30*time.Minute,
		48 * time.Hour,
		13*24*time.Hour + 23*time.Hour + 30*time.Minute,
		14 * 24 * time.Hour,
		59*24*time.Hour + 23*time.Hour + 30*time.Minute,
		60 * 24 * time.Hour,
		729*24*time.Hour + 23*time.Hour + 30*time.Minute,
		730 * 24 * time.Hour,
		1000 * 24 * time.Hour,
	}
	for _, d := range samples {
		s := "Up " + units.HumanDuration(d)
		lb, ok := parseDockerUpDuration(s)
		if ok && lb > d {
			t.Fatalf("parseDockerUpDuration(%q) lower bound %v exceeds true duration %v", s, lb, d)
		}
	}
}

func TestIdentityValidCacheStateTransitionsMatrix(t *testing.T) {
	ctx := context.Background()

	t.Run("only valid is cached and non-valid always re-probes", func(t *testing.T) {
		for _, state := range []string{"missing", "pending", "ready", "unready", "busy"} {
			t.Run(state, func(t *testing.T) {
				base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
				d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
				d.containers[0].identityState = state
				p := newPipeDockerProvider(t, d.handler(), Options{})
				p.now = d.currentTime

				st1, err := p.Status(ctx, "ins_0000")
				if err != nil {
					t.Fatalf("Status 1: %v", err)
				}
				if state == "missing" {
					if st1.Detail != DetailIdentityMissing {
						t.Fatalf("Status missing detail = %q, want %q", st1.Detail, DetailIdentityMissing)
					}
					if d.inspectCalls.Load() != 2 {
						t.Fatalf("Status missing inspects = %d, want 2 (initial + trailing checkRun)", d.inspectCalls.Load())
					}
				}
				if d.execCalls.Load() != 1 {
					t.Fatalf("Status 1 execs = %d, want 1", d.execCalls.Load())
				}

				st2, err := p.Status(ctx, "ins_0000")
				if err != nil || st2.Detail != st1.Detail {
					t.Fatalf("Status 2 = (%+v, %v), want detail %q", st2, err, st1.Detail)
				}
				if d.execCalls.Load() != 2 {
					t.Fatalf("Status 2 for %q must not use cache: execs=%d, want 2", state, d.execCalls.Load())
				}

				list1, err := p.List(ctx)
				if err != nil || len(list1) != 1 || list1[0].Detail != st1.Detail {
					t.Fatalf("List 1 = (%+v, %v)", list1, err)
				}
				list2, err := p.List(ctx)
				if err != nil || len(list2) != 1 || list2[0].Detail != st1.Detail {
					t.Fatalf("List 2 = (%+v, %v)", list2, err)
				}
				if d.execCalls.Load() != 4 {
					t.Fatalf("List for %q must not use cache: execs=%d, want 4", state, d.execCalls.Load())
				}
			})
		}
	})

	t.Run("status cold and warm inspect counts", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.now = d.currentTime

		st, err := p.Status(ctx, "ins_0000")
		if err != nil || st.State != StateRunning || st.Detail != "running" {
			t.Fatalf("cold Status = (%+v, %v)", st, err)
		}
		if d.inspectCalls.Load() != 1 || d.execCalls.Load() != 1 {
			t.Fatalf("cold Status RPCs = (inspects=%d, execs=%d), want (1, 1)", d.inspectCalls.Load(), d.execCalls.Load())
		}

		d.advance(15 * time.Second)
		st, err = p.Status(ctx, "ins_0000")
		if err != nil || st.State != StateRunning || st.Detail != "running" {
			t.Fatalf("warm Status = (%+v, %v)", st, err)
		}
		if d.inspectCalls.Load() != 2 || d.execCalls.Load() != 1 {
			t.Fatalf("warm Status RPCs = (inspects=%d, execs=%d), want (2, 1)", d.inspectCalls.Load(), d.execCalls.Load())
		}
	})

	t.Run("external restart invalidates list and status caches immediately", func(t *testing.T) {
		restartCases := []struct {
			name           string
			advanceBy      time.Duration
			newStartOffset time.Duration
			statusOverride string
		}{
			{"less than a second", 15 * time.Second, 200 * time.Millisecond, ""},
			{"3 seconds uptime after 15s", 15 * time.Second, 3 * time.Second, ""},
			{"about a minute fail-closed", 15 * time.Second, 75 * time.Second, ""},
			{"2 minutes uptime after 125s", 125 * time.Second, 121 * time.Second, ""},
			{"paused suffix fail-closed", 15 * time.Second, 10 * time.Minute, "Up 10 minutes (Paused)"},
			{"unhealthy suffix fail-closed", 15 * time.Second, 10 * time.Minute, "Up 10 minutes (unhealthy)"},
			{"unparseable status fail-closed", 15 * time.Second, 10 * time.Minute, "Up weirdly"},
		}
		for _, tc := range restartCases {
			t.Run(tc.name, func(t *testing.T) {
				base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
				d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
				p := newPipeDockerProvider(t, d.handler(), Options{})
				p.now = d.currentTime
				p.identityValidTTL = 5 * time.Minute

				list, err := p.List(ctx)
				if err != nil || len(list) != 1 || list[0].Detail != "running" || d.execCalls.Load() != 1 {
					t.Fatalf("warmup List = (%+v, %v, execs=%d)", list, err, d.execCalls.Load())
				}

				now := d.advance(tc.advanceBy)
				d.mu.Lock()
				d.containers[0].startedAt = now.Add(-tc.newStartOffset)
				d.containers[0].statusOverride = tc.statusOverride
				d.containers[0].identityState = "missing"
				d.mu.Unlock()

				list, err = p.List(ctx)
				if err != nil || len(list) != 1 || list[0].Detail != DetailIdentityMissing {
					t.Fatalf("post-restart List = (%+v, %v), want detail=%q", list, err, DetailIdentityMissing)
				}
				if d.execCalls.Load() != 2 {
					t.Fatalf("post-restart List execs = %d, want 2", d.execCalls.Load())
				}
			})
		}

		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.now = d.currentTime
		if _, err := p.Status(ctx, "ins_0000"); err != nil {
			t.Fatal(err)
		}
		now := d.advance(10 * time.Second)
		d.mu.Lock()
		d.containers[0].startedAt = now.Add(-time.Second)
		d.containers[0].identityState = "missing"
		d.mu.Unlock()
		st, err := p.Status(ctx, "ins_0000")
		if err != nil || st.Detail != DetailIdentityMissing || d.execCalls.Load() != 2 {
			t.Fatalf("Status after external restart = (%+v, %v, execs=%d)", st, err, d.execCalls.Load())
		}

		now = d.advance(10 * time.Second)
		d.mu.Lock()
		d.containers[0].startedAt = now.Add(-time.Second)
		d.containers[0].identityState = "valid"
		d.mu.Unlock()
		st, err = p.Status(ctx, "ins_0000")
		if err != nil || st.Detail != "running" || d.execCalls.Load() != 3 {
			t.Fatalf("Status after restart to valid = (%+v, %v, execs=%d)", st, err, d.execCalls.Load())
		}
		d.advance(5 * time.Second)
		st, err = p.Status(ctx, "ins_0000")
		if err != nil || st.Detail != "running" || d.execCalls.Load() != 3 {
			t.Fatalf("cached Status after restart to valid = (%+v, %v, execs=%d), want execs=3", st, err, d.execCalls.Load())
		}
	})

	t.Run("paused restarting backward clock and prune", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(2, base, 10*time.Minute, true)
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.now = d.currentTime

		if _, err := p.List(ctx); err != nil || d.execCalls.Load() != 2 {
			t.Fatalf("initial List execs=%d", d.execCalls.Load())
		}

		d.advance(-5 * time.Second)
		if _, err := p.List(ctx); err != nil || d.execCalls.Load() != 4 {
			t.Fatalf("backward clock must miss cache: execs=%d, want 4", d.execCalls.Load())
		}

		d.advance(20 * time.Second)
		d.mu.Lock()
		d.containers[0].state = "paused"
		d.containers[1].state = "exited"
		d.mu.Unlock()
		if _, err := p.List(ctx); err != nil {
			t.Fatal(err)
		}
		p.identityValidMu.Lock()
		cachedLen := len(p.identityValidCache)
		p.identityValidMu.Unlock()
		if cachedLen != 0 {
			t.Fatalf("paused/exited containers remained in cache: len=%d", cachedLen)
		}
	})

	t.Run("lifecycle mutations invalidate cache", func(t *testing.T) {
		for _, op := range []string{"Start", "StopContainerByID", "StopContainerByName", "Delete", "EnsureWithID"} {
			t.Run(op, func(t *testing.T) {
				base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
				d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
				p := newPipeDockerProvider(t, d.handler(), Options{})
				p.now = d.currentTime
				if _, err := p.Status(ctx, "ins_0000"); err != nil || d.execCalls.Load() != 1 {
					t.Fatalf("warmup Status err=%v execs=%d", err, d.execCalls.Load())
				}
				switch op {
				case "Start":
					if err := p.Start(ctx, "ins_0000"); err != nil {
						t.Fatal(err)
					}
				case "StopContainerByID":
					if err := p.StopContainer(ctx, "ins_0000", "cid-0000", time.Second); err != nil {
						t.Fatal(err)
					}
					d.mu.Lock()
					d.containers[0].state = "running"
					d.mu.Unlock()
				case "StopContainerByName":
					if err := p.StopContainer(ctx, "ins_0000", "", time.Second); err != nil {
						t.Fatal(err)
					}
					d.mu.Lock()
					d.containers[0].state = "running"
					d.mu.Unlock()
				case "Delete":
					_ = p.Delete(ctx, "ins_0000", true)
				case "EnsureWithID":
					_, _ = p.EnsureWithID(ctx, Spec{InstanceID: "ins_0000", TenantID: "tnt_bench", Image: "runtime:v1"})
				}
				p.identityValidMu.Lock()
				cachedLen := len(p.identityValidCache)
				p.identityValidMu.Unlock()
				if cachedLen != 0 {
					t.Fatalf("%s did not invalidate identityValidCache: len=%d", op, cachedLen)
				}
			})
		}
	})

	t.Run("stale in-flight probe does not poison invalidated entry", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
		inExec := make(chan struct{})
		releaseExec := make(chan struct{})
		var once sync.Once
		d.containers[0].execHook = func() {
			once.Do(func() {
				close(inExec)
				<-releaseExec
			})
		}
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.now = d.currentTime

		done := make(chan error, 1)
		go func() {
			_, err := p.Status(ctx, "ins_0000")
			done <- err
		}()
		<-inExec
		if err := p.Start(ctx, "ins_0000"); err != nil {
			t.Fatal(err)
		}
		close(releaseExec)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		p.identityValidMu.Lock()
		cachedLen := len(p.identityValidCache)
		p.identityValidMu.Unlock()
		if cachedLen != 0 {
			t.Fatalf("stale in-flight probe populated cache after Start invalidation: len=%d", cachedLen)
		}
	})

	t.Run("deliverBootstrapTokenIfNeeded never uses cache and always runs checkRun", func(t *testing.T) {
		m := &identityMock{}
		m.state.Store("valid")
		p := m.provider(t)

		st, err := p.Status(ctx, "ins_rep")
		if err != nil || st.Detail != "running" {
			t.Fatalf("warmup Status = (%+v, %v)", st, err)
		}
		m.state.Store("missing")
		spec := Spec{InstanceID: "ins_rep", TenantID: "tnt_1", Image: "image:1"}
		if err := p.deliverBootstrapTokenIfNeeded(ctx, spec, "c1", "test-input"); err != nil {
			t.Fatalf("deliverBootstrapTokenIfNeeded = %v", err)
		}
		if m.writes.Load() != 1 {
			t.Fatalf("deliverBootstrapTokenIfNeeded skipped write due to cache: writes=%d, want 1", m.writes.Load())
		}

		m2 := &identityMock{changeStart: true}
		m2.state.Store("valid")
		p2 := m2.provider(t)
		if err := p2.deliverBootstrapTokenIfNeeded(ctx, spec, "c1", "test-input"); !errors.Is(err, errIdentityChanged) {
			t.Fatalf("deliverBootstrapTokenIfNeeded with restarted container during valid probe = %v, want errIdentityChanged", err)
		}
	})

	t.Run("staggered 2m-4m TTL spreads fleet refreshes without herd", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(100, base, 10*time.Minute, true)
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.now = d.currentTime

		if _, err := p.List(ctx); err != nil {
			t.Fatal(err)
		}
		if d.execCalls.Load() != 100 {
			t.Fatalf("cold List execs = %d, want 100", d.execCalls.Load())
		}
		for tick := 1; tick <= 7; tick++ {
			d.advance(15 * time.Second)
			before := d.execCalls.Load()
			if _, err := p.List(ctx); err != nil {
				t.Fatal(err)
			}
			if got := d.execCalls.Load() - before; got != 0 {
				t.Fatalf("tick %d (t=%ds < 120s) unexpected execs = %d, want 0", tick, tick*15, got)
			}
		}
		var refreshed, maxTick int64
		for tick := 8; tick <= 16; tick++ {
			d.advance(15 * time.Second)
			before := d.execCalls.Load()
			if _, err := p.List(ctx); err != nil {
				t.Fatal(err)
			}
			delta := d.execCalls.Load() - before
			refreshed += delta
			if delta > maxTick {
				maxTick = delta
			}
		}
		if refreshed < 100 {
			t.Fatalf("refreshed over 2m-4m window = %d, want >= 100", refreshed)
		}
		if maxTick > 35 {
			t.Fatalf("staggered refresh peak = %d/100 in single 15s tick, want <= 35 (no herd)", maxTick)
		}
	})

	t.Run("overlapping stale valid probe rejected after newer non-valid observation", func(t *testing.T) {
		for _, nonValidState := range []string{"missing", "pending", "ready", "unready", "busy"} {
			t.Run(nonValidState, func(t *testing.T) {
				base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
				d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
				probeAInExec := make(chan struct{})
				releaseProbeA := make(chan struct{})
				var execCount atomic.Int32
				d.containers[0].execHook = func() {
					if execCount.Add(1) == 1 {
						close(probeAInExec)
						<-releaseProbeA
					}
				}
				p := newPipeDockerProvider(t, d.handler(), Options{})
				p.now = d.currentTime

				doneA := make(chan error, 1)
				go func() {
					_, err := p.Status(ctx, "ins_0000")
					doneA <- err
				}()
				<-probeAInExec

				d.mu.Lock()
				d.containers[0].identityState = nonValidState
				d.mu.Unlock()

				stB, err := p.Status(ctx, "ins_0000")
				if err != nil {
					t.Fatalf("Probe B Status: %v", err)
				}
				if nonValidState == "missing" && stB.Detail != DetailIdentityMissing {
					t.Fatalf("Probe B detail = %q, want %q", stB.Detail, DetailIdentityMissing)
				}

				close(releaseProbeA)
				if err := <-doneA; err != nil {
					t.Fatalf("Probe A Status: %v", err)
				}

				p.identityValidMu.Lock()
				cachedLen := len(p.identityValidCache)
				p.identityValidMu.Unlock()
				if cachedLen != 0 {
					t.Fatalf("stale valid Probe A poisoned cache after Probe B observed %q: len=%d", nonValidState, cachedLen)
				}

				stC, err := p.Status(ctx, "ins_0000")
				if err != nil {
					t.Fatalf("Probe C Status: %v", err)
				}
				if nonValidState == "missing" && stC.Detail != DetailIdentityMissing {
					t.Fatalf("Probe C after overlap detail = %q, want %q", stC.Detail, DetailIdentityMissing)
				}
			})
		}

		t.Run("identityRun error", func(t *testing.T) {
			base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
			d := newPerf10WHDaemon(1, base, 10*time.Minute, true)
			probeAInExec := make(chan struct{})
			releaseProbeA := make(chan struct{})
			var once sync.Once
			d.containers[0].execHook = func() {
				once.Do(func() {
					close(probeAInExec)
					<-releaseProbeA
				})
			}
			p := newPipeDockerProvider(t, d.handler(), Options{})
			p.now = d.currentTime

			doneA := make(chan error, 1)
			go func() {
				_, err := p.Status(ctx, "ins_0000")
				doneA <- err
			}()
			<-probeAInExec

			d.mu.Lock()
			d.containers[0].state = "paused"
			d.mu.Unlock()
			if _, err := p.Status(ctx, "ins_0000"); err != nil {
				t.Fatalf("Probe B paused Status: %v", err)
			}

			close(releaseProbeA)
			if err := <-doneA; err != nil {
				t.Fatalf("Probe A Status: %v", err)
			}
			p.identityValidMu.Lock()
			cachedLen := len(p.identityValidCache)
			p.identityValidMu.Unlock()
			if cachedLen != 0 {
				t.Fatalf("stale valid Probe A poisoned cache after Probe B observed paused/identityRun error: len=%d", cachedLen)
			}
		})
	})

	t.Run("cache and invalidation map stay strictly bounded", func(t *testing.T) {
		p := &Provider{}
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		p.now = func() time.Time { return base }
		for i := range maxIdentityValidCacheEntries + 50 {
			cid := fmt.Sprintf("cid-%05d", i)
			inst := fmt.Sprintf("ins_%05d", i)
			p.putIdentityValid(
				identityRun{id: cid, image: "img:1", started: "2027-01-02T11:00:00Z"},
				Spec{InstanceID: inst, TenantID: "tnt_1"},
				base.Add(time.Duration(i)*time.Millisecond),
				0,
			)
		}
		p.identityValidMu.Lock()
		gotCacheLen := len(p.identityValidCache)
		p.identityValidMu.Unlock()
		if gotCacheLen > maxIdentityValidCacheEntries {
			t.Fatalf("identityValidCache len = %d, want <= %d", gotCacheLen, maxIdentityValidCacheEntries)
		}
		for i := range maxIdentityValidCacheEntries - 1 {
			p.invalidateIdentity(fmt.Sprintf("cid-single-%05d", i), "")
		}
		p.invalidateIdentity("cid-boundary-pair", "ins_boundary_pair")
		p.identityValidMu.Lock()
		boundaryLen := len(p.identityInvalidated)
		p.identityValidMu.Unlock()
		if boundaryLen > maxIdentityValidCacheEntries {
			t.Fatalf("identityInvalidated boundary len = %d, want <= %d", boundaryLen, maxIdentityValidCacheEntries)
		}
		for i := range maxIdentityValidCacheEntries + 50 {
			p.invalidateIdentity(fmt.Sprintf("cid-%05d", i), fmt.Sprintf("ins_%05d", i))
			p.identityValidMu.Lock()
			curLen := len(p.identityInvalidated)
			p.identityValidMu.Unlock()
			if curLen > maxIdentityValidCacheEntries {
				t.Fatalf("identityInvalidated len at i=%d = %d, want <= %d", i, curLen, maxIdentityValidCacheEntries)
			}
		}
	})
}

func TestRunningUsageAndExternalUsagePhaseStaggering(t *testing.T) {
	ctx := context.Background()

	t.Run("500 labeled managed containers cold-zero and staggered within TTL", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(500, base, 10*time.Minute, true)
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.usageCacheTTL = 60 * time.Second
		p.now = d.currentTime

		cpu, mem, running, err := p.RunningUsage(ctx)
		if err != nil || running != 500 || cpu != 500_000 || mem != 500*(1<<30) || d.inspectCalls.Load() != 0 {
			t.Fatalf("cold RunningUsage = (%d, %d, %d, %v) inspects=%d, want 0", cpu, mem, running, err, d.inspectCalls.Load())
		}

		for tick := 1; tick <= 2; tick++ {
			d.advance(15 * time.Second)
			if _, _, n, err := p.RunningUsage(ctx); err != nil || n != 500 || d.inspectCalls.Load() != 0 {
				t.Fatalf("within ttl/2 tick %d (t=%ds) inspects=%d, want 0", tick, tick*15, d.inspectCalls.Load())
			}
		}

		for tick := 3; tick <= 4; tick++ {
			d.advance(15 * time.Second)
			if _, _, n, err := p.RunningUsage(ctx); err != nil || n != 500 {
				t.Fatalf("ramp tick %d RunningUsage = (n=%d, err=%v)", tick, n, err)
			}
		}
		if d.inspectCalls.Load() != 500 {
			t.Fatalf("by t=60s all 500 labeled containers must have refreshed for drift: inspects=%d, want 500", d.inspectCalls.Load())
		}

		var steadyTotal, steadyPeak int64
		for tick := 5; tick <= 12; tick++ {
			d.advance(15 * time.Second)
			before := d.inspectCalls.Load()
			if _, _, n, err := p.RunningUsage(ctx); err != nil || n != 500 {
				t.Fatalf("steady tick %d RunningUsage = (n=%d, err=%v)", tick, n, err)
			}
			delta := d.inspectCalls.Load() - before
			steadyTotal += delta
			if delta > steadyPeak {
				steadyPeak = delta
			}
		}
		if steadyTotal < 900 || steadyTotal > 1100 {
			t.Fatalf("steady 2-cycle total inspects = %d, want ~1000", steadyTotal)
		}
		if steadyPeak > 180 {
			t.Fatalf("steady 15s-tick peak inspects = %d/500, want <= 180 (no 500-container herd)", steadyPeak)
		}
	})

	t.Run("legacy unlabeled RunningUsage reinspects drifted HostConfig within TTL and staggers", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(100, base, 10*time.Minute, false)
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.usageCacheTTL = 60 * time.Second
		p.now = d.currentTime

		cpu, mem, n, err := p.RunningUsage(ctx)
		if err != nil || n != 100 || cpu != 100_000 || mem != 100*(1<<30) || d.inspectCalls.Load() != 100 {
			t.Fatalf("initial legacy RunningUsage = (%d, %d, %d, %v) inspects=%d", cpu, mem, n, err, d.inspectCalls.Load())
		}

		d.mu.Lock()
		for i := range d.containers {
			d.containers[i].cpuMillis = 2000
			d.containers[i].memBytes = 2 << 30
		}
		d.mu.Unlock()

		var firstCyclePeak int64
		for tick := 1; tick <= 4; tick++ {
			d.advance(15 * time.Second)
			before := d.inspectCalls.Load()
			cpu, mem, n, err = p.RunningUsage(ctx)
			if err != nil || n != 100 {
				t.Fatalf("tick %d legacy RunningUsage = (n=%d, err=%v)", tick, n, err)
			}
			delta := d.inspectCalls.Load() - before
			if delta > firstCyclePeak {
				firstCyclePeak = delta
			}
		}
		if cpu != 200_000 || mem != 200*(1<<30) || d.inspectCalls.Load() != 200 {
			t.Fatalf("post-TTL legacy drift RunningUsage = (%d, %d) inspects=%d, want (200000, %d) inspects=200", cpu, mem, d.inspectCalls.Load(), int64(200*(1<<30)))
		}
		if firstCyclePeak >= 80 {
			t.Fatalf("legacy RunningUsage first-cycle peak = %d/100, expected staggered spread", firstCyclePeak)
		}

		var steadyPeak int64
		for tick := 5; tick <= 8; tick++ {
			d.advance(15 * time.Second)
			before := d.inspectCalls.Load()
			if _, _, n, err := p.RunningUsage(ctx); err != nil || n != 100 {
				t.Fatalf("steady tick %d legacy RunningUsage = (n=%d, err=%v)", tick, n, err)
			}
			delta := d.inspectCalls.Load() - before
			if delta > steadyPeak {
				steadyPeak = delta
			}
		}
		if steadyPeak > 45 {
			t.Fatalf("legacy RunningUsage steady peak = %d/100 in 15s tick, want <= 45", steadyPeak)
		}
	})

	t.Run("ExternalUsage staggers refreshes within TTL", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		d := newPerf10WHDaemon(100, base, 10*time.Minute, false)
		for i := range d.containers {
			d.containers[i].external = true
		}
		p := newPipeDockerProvider(t, d.handler(), Options{})
		p.usageCacheTTL = 60 * time.Second
		p.now = d.currentTime

		if _, _, err := p.ExternalUsage(ctx); err != nil || d.inspectCalls.Load() != 100 {
			t.Fatalf("initial ExternalUsage = (err=%v, inspects=%d)", err, d.inspectCalls.Load())
		}
		for tick := 1; tick <= 4; tick++ {
			d.advance(15 * time.Second)
			if _, _, err := p.ExternalUsage(ctx); err != nil {
				t.Fatalf("ramp tick %d ExternalUsage: %v", tick, err)
			}
		}
		if d.inspectCalls.Load() != 200 {
			t.Fatalf("by t=60s all 100 external containers must refresh: inspects=%d, want 200", d.inspectCalls.Load())
		}
		var steadyTotal, steadyPeak int64
		for tick := 5; tick <= 8; tick++ {
			d.advance(15 * time.Second)
			before := d.inspectCalls.Load()
			if _, _, err := p.ExternalUsage(ctx); err != nil {
				t.Fatalf("steady tick %d ExternalUsage: %v", tick, err)
			}
			delta := d.inspectCalls.Load() - before
			steadyTotal += delta
			if delta > steadyPeak {
				steadyPeak = delta
			}
		}
		if steadyTotal != 100 {
			t.Fatalf("steady 1-cycle ExternalUsage refreshes = %d, want 100", steadyTotal)
		}
		if steadyPeak > 45 {
			t.Fatalf("ExternalUsage steady peak = %d/100 in 15s tick, want <= 45", steadyPeak)
		}
	})
}

func TestConnectEgressNetworkVerifiesMembershipOnConflict(t *testing.T) {
	ctx := context.Background()
	ipam := []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.213.0.0/28")}}

	t.Run("conflict with network absent fails and does not mark reconciled", func(t *testing.T) {
		var inspectCalls, connectCalls atomic.Int64
		p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && path == "/containers/"+egressContainer+"/json":
				inspectCalls.Add(1)
				_, _ = w.Write([]byte(`{
					"Id":"egress-1",
					"Config":{"Image":"egress:v1","Labels":{"opengent.managed":"true","opengent.egress":"true"}},
					"HostConfig":{"Mounts":[{"Type":"bind","Source":"/tmp/policy","Target":"/etc/opengent-egress"}]},
					"State":{"Running":true,"Status":"running"},
					"NetworkSettings":{"Networks":{"opengent-egress-out":{"GwPriority":1}}}
				}`))
			case r.Method == http.MethodGet && path == "/networks":
				_, _ = w.Write([]byte(`[
					{"Name":"og-ins_conflict-net","Id":"net-c","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_conflict","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.213.0.0/28"}]}}
				]`))
			case r.Method == http.MethodPost && path == "/networks/og-ins_conflict-net/connect":
				connectCalls.Add(1)
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"message":"endpoint with name opengent-egress already exists in network og-ins_conflict-net"}`))
			default:
				t.Errorf("unexpected request: %s %s", r.Method, path)
				w.WriteHeader(http.StatusNotFound)
			}
		}), Options{Egress: &EgressOptions{Image: "egress:v1", PolicyDir: "/tmp/policy"}})

		if _, err := p.ensureEgressOn(ctx, "og-ins_conflict-net", ipam); err == nil {
			t.Fatal("ensureEgressOn succeeded on ambiguous conflict when network remained absent")
		}
		if p.egressReconciled {
			t.Fatal("p.egressReconciled must stay false when conflict reinspect shows network absent")
		}
		if connectCalls.Load() != 1 || inspectCalls.Load() != 2 {
			t.Fatalf("conflict-absent RPCs = (connects=%d, inspects=%d), want (1, 2)", connectCalls.Load(), inspectCalls.Load())
		}
	})

	t.Run("conflict with network confirmed attached succeeds", func(t *testing.T) {
		var inspectCalls, connectCalls atomic.Int64
		var attached atomic.Bool
		p := testProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.52")
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && path == "/containers/"+egressContainer+"/json":
				inspectCalls.Add(1)
				nets := `{"opengent-egress-out":{"GwPriority":1}}`
				if attached.Load() {
					nets = `{"opengent-egress-out":{"GwPriority":1},"og-ins_conflict-net":{"GwPriority":0}}`
				}
				_, _ = fmt.Fprintf(w, `{
					"Id":"egress-1",
					"Config":{"Image":"egress:v1","Labels":{"opengent.managed":"true","opengent.egress":"true"}},
					"HostConfig":{"Mounts":[{"Type":"bind","Source":"/tmp/policy","Target":"/etc/opengent-egress"}]},
					"State":{"Running":true,"Status":"running"},
					"NetworkSettings":{"Networks":%s}
				}`, nets)
			case r.Method == http.MethodGet && path == "/networks":
				_, _ = w.Write([]byte(`[
					{"Name":"og-ins_conflict-net","Id":"net-c","Internal":true,"Labels":{"opengent.managed":"true","opengent.instance_id":"ins_conflict","opengent.tenant_id":"tnt_a"},"IPAM":{"Config":[{"Subnet":"10.213.0.0/28"}]}}
				]`))
			case r.Method == http.MethodPost && path == "/networks/og-ins_conflict-net/connect":
				connectCalls.Add(1)
				attached.Store(true)
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"message":"endpoint already exists"}`))
			default:
				t.Errorf("unexpected request: %s %s", r.Method, path)
				w.WriteHeader(http.StatusNotFound)
			}
		}), Options{Egress: &EgressOptions{Image: "egress:v1", PolicyDir: "/tmp/policy"}})

		if _, err := p.ensureEgressOn(ctx, "og-ins_conflict-net", ipam); err != nil {
			t.Fatalf("ensureEgressOn conflict-confirmed: %v", err)
		}
		if !p.egressReconciled {
			t.Fatal("p.egressReconciled must be true once conflict reinspect confirms attachment")
		}
		if connectCalls.Load() != 1 || inspectCalls.Load() != 2 {
			t.Fatalf("conflict-confirmed RPCs = (connects=%d, inspects=%d), want (1, 2)", connectCalls.Load(), inspectCalls.Load())
		}
	})
}

func TestEnsureEgressOnSkipsAlreadyConnectedAndDuplicateInspect(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	d := newPerf10WHDaemon(0, base, 10*time.Minute, true)
	d.egressNets = make(map[string]struct{}, 10)
	d.egressManaged = make([]string, 11)
	for i := range 11 {
		inst := fmt.Sprintf("ins_%04d", i)
		d.egressManaged[i] = inst
		if i < 10 {
			d.egressNets["og-"+inst+"-net"] = struct{}{}
		}
	}
	p := newPipeDockerProvider(t, d.handler(), Options{
		Egress: &EgressOptions{Image: "egress:v1", PolicyDir: "/tmp/egress-policy"},
	})
	ipam := []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.213.0.0/28")}}
	if _, err := p.ensureEgressOn(ctx, "og-ins_0000-net", ipam); err != nil {
		t.Fatalf("ensureEgressOn already-connected target: %v", err)
	}
	if d.inspectCalls.Load() != 1 || d.connectCalls.Load() != 1 {
		t.Fatalf("first ensureEgressOn RPCs = (inspects=%d, connects=%d), want (1, 1)", d.inspectCalls.Load(), d.connectCalls.Load())
	}

	d.resetCounters()
	if _, err := p.ensureEgressOn(ctx, "og-ins_0010-net", ipam); err != nil {
		t.Fatalf("ensureEgressOn reconciled target: %v", err)
	}
	if d.inspectCalls.Load() != 1 || d.connectCalls.Load() != 0 {
		t.Fatalf("second ensureEgressOn RPCs = (inspects=%d, connects=%d), want (1, 0)", d.inspectCalls.Load(), d.connectCalls.Load())
	}
}

func TestStopRoutedInstancesParallelInvalidatesCache(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	d := newPerf10WHDaemon(32, base, 10*time.Minute, true)
	p := newPipeDockerProvider(t, d.handler(), Options{Egress: &EgressOptions{Routed: true}})
	p.now = d.currentTime

	if _, err := p.List(ctx); err != nil {
		t.Fatal(err)
	}
	p.identityValidMu.Lock()
	beforeLen := len(p.identityValidCache)
	p.identityValidMu.Unlock()
	if beforeLen != 32 {
		t.Fatalf("pre-stop cache len = %d, want 32", beforeLen)
	}

	stopped, err := p.StopRoutedInstances(ctx)
	if err != nil || stopped != 32 {
		t.Fatalf("StopRoutedInstances = (%d, %v), want (32, nil)", stopped, err)
	}
	p.identityValidMu.Lock()
	afterLen := len(p.identityValidCache)
	p.identityValidMu.Unlock()
	if afterLen != 0 {
		t.Fatalf("post-stop cache len = %d, want 0", afterLen)
	}
}
