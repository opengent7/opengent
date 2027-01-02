package nodeagent

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func makePerfPairs(n int) []Pair {
	pairs := make([]Pair, n)
	for i := range n {
		hi := byte(i / 64)
		lo := byte((i%64)*4 + 2)
		pairs[i] = Pair{
			Instance:   netip.AddrFrom4([4]byte{10, 213, hi, lo}),
			Proxy:      netip.AddrFrom4([4]byte{10, 213, hi, lo + 1}),
			InstanceID: fmt.Sprintf("ins_%04d", i),
			TenantID:   fmt.Sprintf("tnt_%02d", i%16),
		}
	}
	return pairs
}

func makeRealisticNftJSON(pairs []Pair, elemsPerSet int, terse bool, packetBase uint64) []byte {
	var b bytes.Buffer
	if terse {
		b.Grow(320 << 10)
	} else {
		b.Grow(16 << 20)
	}
	b.WriteString(`{"nftables":[{"metainfo":{"version":"1.0.9","release_name":"Old Doc Yak #3","json_schema_version":1}},`)
	b.WriteString(`{"table":{"family":"inet","name":"opengent","handle":1}},`)
	b.WriteString(`{"set":{"family":"inet","name":"instance_proxy","table":"opengent","type":["ipv4_addr","ipv4_addr"],"handle":2`)
	if !terse && len(pairs) > 0 {
		b.WriteString(`,"elem":[`)
		for i, p := range pairs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"concat":["`)
			b.WriteString(p.Instance.String())
			b.WriteString(`","`)
			b.WriteString(p.Proxy.String())
			b.WriteString(`"]}`)
		}
		b.WriteByte(']')
	}
	b.WriteString(`}},`)
	handle := 3
	for i, p := range pairs {
		name := counterName(p.Instance)
		b.WriteString(`{"set":{"family":"inet","name":"`)
		b.WriteString(name)
		b.WriteString(`","table":"opengent","type":["ipv4_addr","inet_service"],"handle":`)
		b.WriteString(strconv.Itoa(handle))
		b.WriteString(`,"flags":["dynamic","timeout"],"timeout":3600,"gc-interval":60,"size":4096`)
		handle++
		if !terse && elemsPerSet > 0 {
			b.WriteString(`,"elem":[`)
			for j := range elemsPerSet {
				if j > 0 {
					b.WriteByte(',')
				}
				pkts := packetBase
				if (i+j)%100 == 0 {
					pkts += uint64(j%7 + 1)
				}
				b.WriteString(`{"elem":{"val":{"concat":["198.51.`)
				b.WriteString(strconv.Itoa(100 + (j/200)%100))
				b.WriteByte('.')
				b.WriteString(strconv.Itoa(1 + j%200))
				b.WriteString(`",`)
				b.WriteString(strconv.Itoa(1000 + j))
				b.WriteString(`]},"timeout":3600,"expires":3540,"counter":{"packets":`)
				b.WriteString(strconv.FormatUint(pkts, 10))
				b.WriteString(`,"bytes":`)
				b.WriteString(strconv.FormatUint(pkts*64, 10))
				b.WriteString(`}}}`)
			}
			b.WriteByte(']')
		}
		b.WriteString(`}},`)
	}
	b.WriteString(`{"chain":{"family":"inet","name":"forward","table":"opengent","handle":`)
	b.WriteString(strconv.Itoa(handle))
	b.WriteString(`,"type":"filter","hook":"forward","prio":-10,"policy":"accept"}},`)
	handle++
	b.WriteString(`{"chain":{"family":"inet","name":"input","table":"opengent","handle":`)
	b.WriteString(strconv.Itoa(handle))
	b.WriteString(`,"type":"filter","hook":"input","prio":-10,"policy":"accept"}}`)
	handle++
	for range 4 + 2*len(pairs) {
		b.WriteString(`,{"rule":{"family":"inet","table":"opengent","chain":"forward","handle":`)
		b.WriteString(strconv.Itoa(handle))
		b.WriteString(`,"expr":[{"drop":null}]}}`)
		handle++
	}
	for range 2 + 2*len(pairs) {
		b.WriteString(`,{"rule":{"family":"inet","table":"opengent","chain":"input","handle":`)
		b.WriteString(strconv.Itoa(handle))
		b.WriteString(`,"expr":[{"drop":null}]}}`)
		handle++
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func BenchmarkPerf10WHHostFirewallEnsure(b *testing.B) {
	pairs := makePerfPairs(500)
	fullJSON := makeRealisticNftJSON(pairs, 200, false, 1)
	terseJSON := makeRealisticNftJSON(pairs, 200, true, 1)
	var nftExecs atomic.Int64
	var readBytes atomic.Int64
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run:  func(context.Context, string) error { return nil },
		ReadCounters: func(context.Context) ([]byte, error) {
			nftExecs.Add(1)
			readBytes.Add(int64(len(fullJSON)))
			return fullJSON, nil
		},
		ReadHealth: func(context.Context) ([]byte, error) {
			nftExecs.Add(1)
			readBytes.Add(int64(len(terseJSON)))
			return terseJSON, nil
		},
	}
	ctx := context.Background()
	if err := f.Apply(ctx, pairs); err != nil {
		b.Fatal(err)
	}
	nftExecs.Store(0)
	readBytes.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := f.Ensure(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(nftExecs.Load())/float64(b.N), "nft-execs/op")
	b.ReportMetric(float64(readBytes.Load())/float64(b.N), "read-bytes/op")
}

func BenchmarkPerf10WHHostFirewallApplyUnchanged(b *testing.B) {
	pairs := makePerfPairs(500)
	fullJSON := makeRealisticNftJSON(pairs, 200, false, 1)
	terseJSON := makeRealisticNftJSON(pairs, 200, true, 1)
	var nftExecs atomic.Int64
	var readBytes atomic.Int64
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			nftExecs.Add(1)
			return nil
		},
		ReadCounters: func(context.Context) ([]byte, error) {
			nftExecs.Add(1)
			readBytes.Add(int64(len(fullJSON)))
			return fullJSON, nil
		},
		ReadHealth: func(context.Context) ([]byte, error) {
			nftExecs.Add(1)
			readBytes.Add(int64(len(terseJSON)))
			return terseJSON, nil
		},
	}
	ctx := context.Background()
	if err := f.Apply(ctx, pairs); err != nil {
		b.Fatal(err)
	}
	nftExecs.Store(0)
	readBytes.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := f.Apply(ctx, pairs); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(nftExecs.Load())/float64(b.N), "nft-execs/op")
	b.ReportMetric(float64(readBytes.Load())/float64(b.N), "read-bytes/op")
}

func BenchmarkPerf10WHHostFirewallApplyChanged(b *testing.B) {
	pairsA := makePerfPairs(500)
	pairsB := makePerfPairs(500)
	pairsB[499].InstanceID = "ins_0499_new"
	fullJSON := makeRealisticNftJSON(pairsA, 200, false, 1)
	var nftExecs atomic.Int64
	var readExecs atomic.Int64
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			nftExecs.Add(1)
			return nil
		},
		ReadCounters: func(context.Context) ([]byte, error) {
			nftExecs.Add(1)
			readExecs.Add(1)
			return fullJSON, nil
		},
	}
	ctx := context.Background()
	if err := f.Apply(ctx, pairsA); err != nil {
		b.Fatal(err)
	}
	nftExecs.Store(0)
	readExecs.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		target := pairsB
		if i%2 == 1 {
			target = pairsA
		}
		if err := f.Apply(ctx, target); err != nil {
			b.Fatal(err)
		}
		f.mu.Lock()
		f.pending = nil
		f.mu.Unlock()
	}
	b.ReportMetric(float64(nftExecs.Load())/float64(b.N), "nft-execs/op")
	b.ReportMetric(float64(readExecs.Load())/float64(b.N), "read-execs/op")
}

func BenchmarkPerf10WHHostFirewallBlocked(b *testing.B) {
	pairs := makePerfPairs(500)
	jsonA := makeRealisticNftJSON(pairs, 200, false, 10)
	jsonB := makeRealisticNftJSON(pairs, 200, false, 12)
	var toggle atomic.Int64
	var nftExecs atomic.Int64
	f := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run:  func(context.Context, string) error { return nil },
		ReadCounters: func(context.Context) ([]byte, error) {
			nftExecs.Add(1)
			if toggle.Add(1)%2 == 0 {
				return jsonB, nil
			}
			return jsonA, nil
		},
	}
	ctx := context.Background()
	if err := f.Apply(ctx, pairs); err != nil {
		b.Fatal(err)
	}
	if _, err := f.blocked(ctx); err != nil {
		b.Fatal(err)
	}
	nftExecs.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := f.blocked(ctx); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(nftExecs.Load())/float64(b.N), "nft-execs/op")
}

func makePerfEgressPolicy(n int) (*tunnelv1.EgressPolicy, map[string]netip.Addr) {
	instances := make([]*tunnelv1.EgressInstance, n)
	static := make(map[string]netip.Addr, n)
	policies := make(map[string]*tunnelv1.EgressRules, 10)
	for p := range 10 {
		key := fmt.Sprintf("tnt_%02d/prj_%02d", p, p)
		policies[key] = &tunnelv1.EgressRules{
			Rules: []*tunnelv1.EgressRule{
				{Domain: "github.com", Action: "allow", Ports: []uint32{443}},
				{Domain: "api.openai.com", Action: "allow", Ports: []uint32{443}},
				{Domain: "*.npmjs.org", Action: "allow", Ports: []uint32{443}},
				{Cidr: "10.20.0.0/16", Action: "allow", Ports: []uint32{5432}},
				{Cidr: "10.30.0.0/16", Action: "allow", Ports: []uint32{6379}},
			},
		}
	}
	for i := range n {
		id := fmt.Sprintf("ins_%04d", i)
		pIdx := i % 10
		instances[i] = &tunnelv1.EgressInstance{
			InstanceId: id,
			TenantId:   fmt.Sprintf("tnt_%02d", pIdx),
			ProjectId:  fmt.Sprintf("prj_%02d", pIdx),
			Policy:     fmt.Sprintf("tnt_%02d/prj_%02d", pIdx, pIdx),
		}
		hi := byte(i / 64)
		lo := byte((i%64)*4 + 2)
		static[id] = netip.AddrFrom4([4]byte{10, 213, hi, lo})
	}
	return &tunnelv1.EgressPolicy{
		Version:   "v1",
		Instances: instances,
		Policies:  policies,
	}, static
}

func BenchmarkPerf10WHEgressWriterRenderWithUnchanged(b *testing.B) {
	dir := b.TempDir()
	policy, static := makePerfEgressPolicy(500)
	w := &EgressWriter{Dir: dir, Addr: fakeAddrs{}}
	ctx := context.Background()
	if n, err := w.RenderWith(ctx, policy, static); err != nil || n != 500 {
		b.Fatalf("initial render: n=%d err=%v", n, err)
	}
	policyPath := filepath.Join(dir, "policy.json")
	prevInfo, err := os.Stat(policyPath)
	if err != nil {
		b.Fatal(err)
	}
	var rewrites int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		n, err := w.RenderWith(ctx, policy, static)
		if err != nil || n != 500 {
			b.Fatalf("render: n=%d err=%v", n, err)
		}
		curInfo, err := os.Stat(policyPath)
		if err != nil {
			b.Fatal(err)
		}
		if !os.SameFile(prevInfo, curInfo) {
			rewrites++
			prevInfo = curInfo
		}
	}
	b.ReportMetric(float64(rewrites)/float64(b.N), "rewrites/op")
}
