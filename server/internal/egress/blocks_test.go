package egress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestBlockBatcherFlushKeepsConcurrentIncrement(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	c := &BlockBatcher{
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
	line := BlockLine{
		Time:       time.Now().UTC(),
		Msg:        "egress blocked",
		Reason:     "dns_not_allowed",
		InstanceID: "ins_1",
		TenantID:   "tnt_1",
		Host:       "example.org",
	}
	c.Add(line)
	done := make(chan struct{})
	go func() {
		c.Flush(context.Background())
		close(done)
	}()
	<-entered
	for range 1000 {
		c.Add(line)
	}
	close(release)
	<-done

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 1 || c.pending[blockKey{"ins_1", "tnt_1", "example.org", "", "dns_not_allowed", 0}].GetCount() != 1000 {
		t.Fatalf("increments added during Send were not retained: %+v", c.pending)
	}
}

func TestBlockBatcherFlushChunksReports(t *testing.T) {
	var batchSizes []int
	accepted := map[string]bool{}
	c := &BlockBatcher{
		Logger: slog.New(slog.DiscardHandler),
		Send: func(_ context.Context, msg *tunnelv1.AgentMessage) error {
			blocks := msg.GetEgressBlocks().GetBlocks()
			batchSizes = append(batchSizes, len(blocks))
			if len(blocks) > MaxBlocksPerReport {
				t.Fatalf("oversized report: %d", len(blocks))
			}
			for _, block := range blocks {
				accepted[block.GetHost()] = true
			}
			return nil
		},
	}
	for i := range MaxBlocksPerReport + 1 {
		c.Add(BlockLine{
			Time:       time.Now().UTC(),
			Msg:        "egress blocked",
			Reason:     "dns_not_allowed",
			InstanceID: "ins_1",
			TenantID:   "tnt_1",
			Host:       fmt.Sprintf("host-%03d.example", i),
		})
	}
	c.Flush(context.Background())

	if fmt.Sprint(batchSizes) != "[500 1]" || len(accepted) != MaxBlocksPerReport+1 {
		t.Fatalf("batch sizes = %v, accepted = %d", batchSizes, len(accepted))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 0 {
		t.Fatalf("sent records remain pending: %d", len(c.pending))
	}
}

func TestBlockBatcherFlushMergesFailedBatch(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	c := &BlockBatcher{
		Logger: slog.New(slog.DiscardHandler),
		Send: func(context.Context, *tunnelv1.AgentMessage) error {
			close(entered)
			<-release
			return errors.New("not connected")
		},
	}
	line := BlockLine{
		Time:       time.Now().UTC(),
		Msg:        "egress blocked",
		Reason:     "dns_not_allowed",
		InstanceID: "ins_1",
		TenantID:   "tnt_1",
		Host:       "example.org",
	}
	c.Add(line)
	done := make(chan struct{})
	go func() {
		c.Flush(context.Background())
		close(done)
	}()
	<-entered
	c.Add(line)
	close(release)
	<-done

	c.mu.Lock()
	defer c.mu.Unlock()
	key := blockKey{"ins_1", "tnt_1", "example.org", "", "dns_not_allowed", 0}
	if len(c.pending) != 1 || c.pending[key].GetCount() != 2 {
		t.Fatalf("failed batch was not merged with new records: %+v", c.pending)
	}
}

func TestBlockBatcherFailedFlushRemainsBounded(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	c := &BlockBatcher{
		Logger: slog.New(slog.DiscardHandler),
		Send: func(context.Context, *tunnelv1.AgentMessage) error {
			close(entered)
			<-release
			return errors.New("not connected")
		},
	}
	line := func(host string) BlockLine {
		return BlockLine{
			Time:       time.Now().UTC(),
			Msg:        "egress blocked",
			Reason:     "dns_not_allowed",
			InstanceID: "ins_1",
			TenantID:   "tnt_1",
			Host:       host,
		}
	}
	for i := range MaxBlockKeys {
		c.Add(line(fmt.Sprintf("existing-%04d.example", i)))
	}
	done := make(chan struct{})
	go func() {
		c.Flush(context.Background())
		close(done)
	}()
	<-entered
	// 同键增量必须保留；不同的新键不能越过仍由 in-flight 占位占用的 2000 键上限。
	for i := range MaxBlockKeys {
		c.Add(line(fmt.Sprintf("existing-%04d.example", i)))
		c.Add(line(fmt.Sprintf("new-%04d.example", i)))
	}
	close(release)
	<-done

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != MaxBlockKeys {
		t.Fatalf("pending keys = %d, want bounded at %d", len(c.pending), MaxBlockKeys)
	}
	for key, block := range c.pending {
		if block == nil || block.GetCount() != 2 {
			t.Fatalf("pending %s = %v, want merged count 2", key.host, block)
		}
	}
}
