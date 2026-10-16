package nodeagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeLogs struct{ text string }

func (f fakeLogs) EgressLogs(context.Context, time.Time) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.text)), nil
}

func TestBlockCollector(t *testing.T) {
	now := time.Now().Add(time.Second).UTC()
	line := func(offset time.Duration, extra string) string {
		return `{"time":"` + now.Add(offset).Format(time.RFC3339Nano) + `","level":"INFO","msg":"egress blocked",` + extra + "}\n"
	}
	logs := line(0, `"reason":"dns_not_allowed","instance_id":"ins_1","tenant_id":"tnt_1","host":"example.org","port":0`) +
		line(time.Millisecond, `"reason":"dns_not_allowed","instance_id":"ins_1","tenant_id":"tnt_1","host":"example.org","port":0`) +
		line(2*time.Millisecond, `"reason":"address_not_allowed","instance_id":"ins_1","tenant_id":"tnt_1","host":"","addr":"10.0.0.1","port":5432`) +
		line(3*time.Millisecond, `"reason":"unknown_client","client_ip":"172.30.0.9"`) + // 没有实例：不上报
		`{"time":"` + now.Add(4*time.Millisecond).Format(time.RFC3339Nano) + `","msg":"egress policy loaded"}` + "\n" +
		"not json\n"
	var (
		mu    sync.Mutex
		sent  []*tunnelv1.EgressBlock
		fails = 1
	)
	c := &BlockCollector{
		Source: fakeLogs{logs}, Interval: 20 * time.Millisecond, Logger: slog.New(slog.DiscardHandler),
		Send: func(_ context.Context, msg *tunnelv1.AgentMessage) error {
			mu.Lock()
			defer mu.Unlock()
			if fails > 0 { // 第一次发送失败：记录保留到下次
				fails--
				return errors.New("not connected")
			}
			sent = append(sent, msg.GetEgressBlocks().GetBlocks()...)
			return nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go c.Run(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(sent)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("blocks: %v", sent)
	}
	for _, b := range sent {
		switch b.GetReason() {
		case "dns_not_allowed":
			if b.GetCount() != 2 || b.GetHost() != "example.org" || b.GetInstanceId() != "ins_1" {
				t.Fatalf("dns block: %v", b)
			}
		case "address_not_allowed":
			if b.GetAddr() != "10.0.0.1" || b.GetPort() != 5432 || b.GetCount() != 1 {
				t.Fatalf("address block: %v", b)
			}
		default:
			t.Fatalf("unexpected block: %v", b)
		}
	}
}

func TestBlockCollectorFlushKeepsConcurrentIncrement(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	c := &BlockCollector{
		Logger: slog.New(slog.DiscardHandler),
		Send: func(_ context.Context, msg *tunnelv1.AgentMessage) error {
			block := msg.GetEgressBlocks().GetBlocks()[0]
			close(entered)
			for {
				select {
				case <-release:
					return nil
				default:
					_ = block.GetCount()
				}
			}
		},
	}
	line := blockLine{
		Time:       time.Now().UTC(),
		Msg:        "egress blocked",
		Reason:     "dns_not_allowed",
		InstanceID: "ins_1",
		TenantID:   "tnt_1",
		Host:       "example.org",
	}
	c.add(line)
	done := make(chan struct{})
	go func() {
		c.flush(context.Background())
		close(done)
	}()
	<-entered
	for range 1000 {
		c.add(line)
	}
	close(release)
	<-done

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 1 || c.pending[blockKey{"ins_1", "tnt_1", "example.org", "", "dns_not_allowed", 0}].GetCount() != 1000 {
		t.Fatalf("increments added during Send were not retained: %+v", c.pending)
	}
}

func TestBlockCollectorFlushChunksReports(t *testing.T) {
	var batchSizes []int
	accepted := map[string]bool{}
	c := &BlockCollector{
		Logger: slog.New(slog.DiscardHandler),
		Send: func(_ context.Context, msg *tunnelv1.AgentMessage) error {
			blocks := msg.GetEgressBlocks().GetBlocks()
			batchSizes = append(batchSizes, len(blocks))
			if len(blocks) > maxBlocksPerReport {
				t.Fatalf("oversized report: %d", len(blocks))
			}
			for _, block := range blocks {
				accepted[block.GetHost()] = true
			}
			return nil
		},
	}
	for i := range maxBlocksPerReport + 1 {
		c.add(blockLine{
			Time:       time.Now().UTC(),
			Msg:        "egress blocked",
			Reason:     "dns_not_allowed",
			InstanceID: "ins_1",
			TenantID:   "tnt_1",
			Host:       fmt.Sprintf("host-%03d.example", i),
		})
	}
	c.flush(context.Background())

	if fmt.Sprint(batchSizes) != "[500 1]" || len(accepted) != maxBlocksPerReport+1 {
		t.Fatalf("batch sizes = %v, accepted = %d", batchSizes, len(accepted))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 0 {
		t.Fatalf("sent records remain pending: %d", len(c.pending))
	}
}

func TestBlockCollectorFlushMergesFailedBatch(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	c := &BlockCollector{
		Logger: slog.New(slog.DiscardHandler),
		Send: func(context.Context, *tunnelv1.AgentMessage) error {
			close(entered)
			<-release
			return errors.New("not connected")
		},
	}
	line := blockLine{
		Time:       time.Now().UTC(),
		Msg:        "egress blocked",
		Reason:     "dns_not_allowed",
		InstanceID: "ins_1",
		TenantID:   "tnt_1",
		Host:       "example.org",
	}
	c.add(line)
	done := make(chan struct{})
	go func() {
		c.flush(context.Background())
		close(done)
	}()
	<-entered
	c.add(line)
	close(release)
	<-done

	c.mu.Lock()
	defer c.mu.Unlock()
	key := blockKey{"ins_1", "tnt_1", "example.org", "", "dns_not_allowed", 0}
	if len(c.pending) != 1 || c.pending[key].GetCount() != 2 {
		t.Fatalf("failed batch was not merged with new records: %+v", c.pending)
	}
}

func TestBlockCollectorFailedFlushRemainsBounded(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	c := &BlockCollector{
		Logger: slog.New(slog.DiscardHandler),
		Send: func(context.Context, *tunnelv1.AgentMessage) error {
			close(entered)
			<-release
			return errors.New("not connected")
		},
	}
	line := func(host string) blockLine {
		return blockLine{
			Time:       time.Now().UTC(),
			Msg:        "egress blocked",
			Reason:     "dns_not_allowed",
			InstanceID: "ins_1",
			TenantID:   "tnt_1",
			Host:       host,
		}
	}
	for i := range maxBlockKeys {
		c.add(line(fmt.Sprintf("existing-%04d.example", i)))
	}
	done := make(chan struct{})
	go func() {
		c.flush(context.Background())
		close(done)
	}()
	<-entered
	// 同键增量必须保留；不同的新键不能越过仍由 in-flight 占位占用的 2000 键上限。
	for i := range maxBlockKeys {
		c.add(line(fmt.Sprintf("existing-%04d.example", i)))
		c.add(line(fmt.Sprintf("new-%04d.example", i)))
	}
	close(release)
	<-done

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != maxBlockKeys {
		t.Fatalf("pending keys = %d, want bounded at %d", len(c.pending), maxBlockKeys)
	}
	for key, block := range c.pending {
		if block == nil || block.GetCount() != 2 {
			t.Fatalf("pending %s = %v, want merged count 2", key.host, block)
		}
	}
}

func TestBlockCollectorContainsFirewallFailureAndReportsRecovery(t *testing.T) {
	pair := Pair{
		Instance: netip.MustParseAddr("10.213.1.2"), Proxy: netip.MustParseAddr("10.213.1.14"),
		InstanceID: "ins_1", TenantID: "tnt_1",
	}
	var (
		raw         []byte
		failRestore bool
		containRuns int
		recoverRuns int
		reportRuns  int
		reported    []FirewallHealth
		logs        bytes.Buffer
	)
	firewall := &HostFirewall{
		Pool: netip.MustParsePrefix("10.213.0.0/16"),
		Run: func(context.Context, string) error {
			if failRestore {
				return errors.New("nft permission denied")
			}
			raw = healthyNftJSON(counterName(pair.Instance), nil)
			return nil
		},
		ReadCounters: func(context.Context) ([]byte, error) { return raw, nil },
	}
	if err := firewall.Apply(context.Background(), []Pair{pair}); err != nil {
		t.Fatal(err)
	}
	collector := &BlockCollector{
		Firewall: firewall,
		Logger:   slog.New(slog.NewTextHandler(&logs, nil)),
		OnFirewallFailure: func(context.Context, error) error {
			containRuns++
			if containRuns == 1 {
				return errors.New("docker temporarily unavailable")
			}
			return nil
		},
		OnFirewallRecovered: func(context.Context) { recoverRuns++ },
		OnFirewallHealth: func(_ context.Context, health FirewallHealth) error {
			reportRuns++
			if reportRuns == 1 {
				return errors.New("tunnel disconnected")
			}
			reported = append(reported, health)
			return nil
		},
	}
	if initial := collector.FirewallHealth(); !initial.Healthy || initial.TransitionSequence != 1 {
		t.Fatalf("initial health = %+v", initial)
	}
	raw = []byte(`{"nftables":[]}`)
	failRestore = true
	collector.collectFirewall(context.Background())
	first := collector.FirewallHealth()
	if first.Healthy || first.IncidentID == "" || first.TransitionSequence != 2 || containRuns != 1 ||
		!strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("first failure: health=%+v contain=%d logs=%s", first, containRuns, logs.String())
	}
	collector.collectFirewall(context.Background())
	collector.collectFirewall(context.Background())
	if got := collector.FirewallHealth(); got.Healthy || got.IncidentID != first.IncidentID || containRuns != 2 ||
		len(reported) != 1 || reported[0] != first {
		t.Fatalf("continued failure: health=%+v contain=%d reported=%+v", got, containRuns, reported)
	}
	failRestore = false
	collector.collectFirewall(context.Background())
	if got := collector.FirewallHealth(); !got.Healthy || got.IncidentID != first.IncidentID || recoverRuns != 1 ||
		got.TransitionSequence != 3 || len(reported) != 2 || !reported[1].Healthy ||
		reported[1].IncidentID != first.IncidentID || reported[1].TransitionSequence != 3 {
		t.Fatalf("recovery: health=%+v callbacks=%d reported=%+v", got, recoverRuns, reported)
	}
}
