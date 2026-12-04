package route

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestPhase1ModelScopedCooldownAndIsolation(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk})
	sA := reg.Tenant("tnt_a")
	sB := reg.Tenant("tnt_b")

	cModelA := Candidate{Member: 0, ProviderID: "mgw_1", AccountID: "mga_1", Protocol: wire.Anthropic, BackendModel: "claude-opus-5"}
	cModelB := Candidate{Member: 1, ProviderID: "mgw_1", AccountID: "mga_1", Protocol: wire.Anthropic, BackendModel: "claude-sonnet-5"}
	cBackup := Candidate{Member: 2, ProviderID: "mgw_2", AccountID: "mga_2", Protocol: wire.Anthropic, BackendModel: "claude-opus-5"}

	errModel := modelgateway.NewError(modelgateway.ErrorRateLimited, 429, nil)
	errModel.ModelScoped = true

	// Dispatch on modelA fails over to cBackup and rests only (mga_1 × claude-opus-5).
	out := sA.Dispatch(context.Background(), []Candidate{cModelA, cBackup}, 2, func(_ context.Context, c Candidate) (bool, error) {
		if c.AccountID == "mga_1" {
			return false, errModel
		}
		return true, nil
	})
	if out.Err != nil || out.Last.AccountID != "mga_2" || out.Tried != 2 {
		t.Fatalf("unexpected dispatch outcome: %+v", out)
	}

	r, resting := sA.RestOf(cModelA)
	if !resting || r.Model != "claude-opus-5" {
		t.Fatalf("expected model-scoped rest for claude-opus-5, got %+v resting=%v", r, resting)
	}
	// Same account on a different model must NOT be resting.
	if _, resting := sA.RestOf(cModelB); resting {
		t.Fatal("different model on same account must not be rested by model-scoped failure")
	}
	// Different tenant must NOT see tenant A's rest.
	if _, resting := sB.RestOf(cModelA); resting {
		t.Fatal("tenant B must not see tenant A's model-scoped rest")
	}
	// Serving modelB must NOT clear modelA's rest.
	sA.Served(cModelB)
	if _, resting := sA.RestOf(cModelA); !resting {
		t.Fatal("serving modelB cleared modelA's model-scoped rest")
	}
	// Serving modelA clears modelA's rest.
	sA.Served(cModelA)
	if _, resting := sA.RestOf(cModelA); resting {
		t.Fatal("serving modelA did not clear modelA's rest")
	}
}

func TestPhase1BoundedMaxRestsEviction(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	reg := NewRegistry(Options{Clock: clk, MaxRests: 3})
	s := reg.Tenant("tnt_cap")

	for i := range 5 {
		c := Candidate{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: fmt.Sprintf("model-%d", i)}
		s.failedWithScope(c, modelgateway.ErrorRateLimited, 429, time.Duration(i+1)*time.Minute, true)
	}
	s.rests.mu.Lock()
	gotLen := len(s.rests.m)
	s.rests.mu.Unlock()
	if gotLen != 3 {
		t.Fatalf("rests len = %d, want 3 (bounded by MaxRests)", gotLen)
	}
	// Earliest-expiring model-0 and model-1 should have been evicted; model-2..4 retained.
	if _, ok := s.RestOf(Candidate{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "model-0"}); ok {
		t.Fatal("model-0 should have been evicted")
	}
	if _, ok := s.RestOf(Candidate{ProviderID: "mgw_1", AccountID: "mga_1", BackendModel: "model-4"}); !ok {
		t.Fatal("model-4 should be retained")
	}
}
