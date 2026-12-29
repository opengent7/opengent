package oginit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

type benchNoopAgent struct {
	*fakeAgent
	projection *domain.ManagedProjection
}

func (a *benchNoopAgent) WriteFiles(context.Context, []File) error         { return nil }
func (a *benchNoopAgent) WriteSecrets(context.Context, []SecretFile) error { return nil }
func (a *benchNoopAgent) SyncCapabilities(context.Context, json.RawMessage) (CapabilityReport, error) {
	return CapabilityReport{}, nil
}
func (a *benchNoopAgent) SignalProviderReload(context.Context, int64) error { return nil }
func (a *benchNoopAgent) ScrubSubscriptions(context.Context, bool, []string) ([]string, error) {
	return nil, nil
}

func (a *benchNoopAgent) readManagedProjection(context.Context, *domain.ManagedProjection) (*domain.PolicyReceipt, error) {
	return t3Receipt(a.projection), nil
}

func buildBenchCapabilityPlan(skillCount, rawZipBytes int, revision int64, withMCP bool) json.RawMessage {
	raw := make([]byte, rawZipBytes)
	for i := range raw {
		raw[i] = byte((i*31 + 17) & 0xff)
	}
	b64 := base64.StdEncoding.EncodeToString(raw)

	var buf bytes.Buffer
	buf.Grow(skillCount*(len(b64)+128) + 1024)
	fmt.Fprintf(&buf, `{"managed_only":false,"revision":%d,"skills":[`, revision)
	for i := range skillCount {
		if i > 0 {
			buf.WriteByte(',')
		}
		fmt.Fprintf(&buf, `{"id":"skl_%06d","name":"skill-%04d","agents":["codex","claude"],"tag":"v1.2.%d","zip":"`, i, i, i%10)
		buf.WriteString(b64)
		buf.WriteString(`"}`)
	}
	buf.WriteString(`],"mcp":[`)
	if withMCP {
		buf.WriteString(`{"id":"mcp_001","name":"docs","kind":"remote","url":"https://mcp.example.internal/sse"}`)
	}
	buf.WriteString(`],"plugins":[],"instructions":[{"id":"ins_001","name":"default","content":"Always run tests before shipping."}],"subagents":[]}`)
	return json.RawMessage(buf.Bytes())
}

type benchTier struct {
	name        string
	skillCount  int
	rawZipBytes int
}

var capabilityPlanBenchTiers = []benchTier{
	{name: "Normal_20Skills_2MB", skillCount: 20, rawZipBytes: 75 << 10},
	{name: "Bad_500Skills_32MB", skillCount: 500, rawZipBytes: 48 << 10},
	{name: "Bad_1000Skills_64MB", skillCount: 1000, rawZipBytes: 48 << 10},
}

func BenchmarkPlanDigest(b *testing.B) {
	for _, tier := range capabilityPlanBenchTiers {
		plan := buildBenchCapabilityPlan(tier.skillCount, tier.rawZipBytes, 42, true)
		b.Run(tier.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(plan)))
			b.ResetTimer()
			var last string
			for range b.N {
				last = planDigest(plan)
			}
			if len(last) != 64 {
				b.Fatalf("unexpected digest: %q", last)
			}
		})
	}
}

func BenchmarkStartRuntimeCapabilityPlan(b *testing.B) {
	ctx := context.Background()
	for _, tier := range capabilityPlanBenchTiers {
		plan := buildBenchCapabilityPlan(tier.skillCount, tier.rawZipBytes, 42, true)
		b.Run(tier.name, func(b *testing.B) {
			s := &Server{
				Runtime: &fakeRuntime{},
				Agent:   &benchNoopAgent{fakeAgent: &fakeAgent{}},
				Logger:  quiet,
			}
			req := Request{
				Op:           OpStartRuntime,
				RunOpID:      "run-bench",
				Env:          map[string]string{"MODEL": "gpt"},
				Capabilities: plan,
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(plan)))
			b.ResetTimer()
			for range b.N {
				res := s.Handle(ctx, req)
				if !res.OK {
					b.Fatalf("start runtime failed: %+v", res)
				}
			}
		})
	}
}

func BenchmarkSyncCapabilitiesPlan(b *testing.B) {
	ctx := context.Background()
	for _, tier := range capabilityPlanBenchTiers {
		plan := buildBenchCapabilityPlan(tier.skillCount, tier.rawZipBytes, 42, false)
		b.Run(tier.name, func(b *testing.B) {
			s := &Server{
				Runtime: &fakeRuntime{running: true},
				Agent:   &benchNoopAgent{fakeAgent: &fakeAgent{}},
				Logger:  quiet,
			}
			req := Request{
				Op:           OpSyncCapabilities,
				Capabilities: plan,
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(plan)))
			b.ResetTimer()
			for range b.N {
				s.appliedPlan = ""
				res := s.Handle(ctx, req)
				if !res.OK {
					b.Fatalf("sync capabilities failed: %+v", res)
				}
			}
		})
	}
}

func BenchmarkSyncCapabilitiesWithProjection(b *testing.B) {
	ctx := context.Background()
	for _, tier := range capabilityPlanBenchTiers {
		plan := buildBenchCapabilityPlan(tier.skillCount, tier.rawZipBytes, 42, false)
		b.Run(tier.name, func(b *testing.B) {
			dir := b.TempDir()
			proj := &domain.ManagedProjection{
				Version:            domain.ManagedProjectionVersion,
				RunOpID:            "run-bench",
				ConfigSeq:          4,
				PolicyGeneration:   3,
				CapabilityRevision: 42,
				Providers:          []domain.ProjectedProvider{},
				MCP:                domain.ProjectedMCP{Rules: []domain.ProjectedMCPRule{}},
			}
			digest, err := domain.ManagedProjectionDigest(proj)
			if err != nil {
				b.Fatal(err)
			}
			proj.NormalizedDigest = digest
			rawPolicy, err := domain.MarshalManagedPolicy(domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{}))
			if err != nil {
				b.Fatal(err)
			}
			agent := &benchNoopAgent{fakeAgent: &fakeAgent{}, projection: proj}
			s := &Server{
				Runtime:               &fakeRuntime{},
				Agent:                 agent,
				Logger:                quiet,
				ManagedPolicyPath:     dir + "/policy.json",
				ManagedProjectionPath: dir + "/projection.json",
				RuntimeReady:          func(context.Context) bool { return true },
			}
			startReq := Request{
				Op:                OpStartRuntime,
				RunOpID:           "run-bench",
				ConfigSeq:         4,
				ManagedPolicy:     rawPolicy,
				ManagedProjection: proj,
				Capabilities:      plan,
			}
			if res := s.Handle(ctx, startReq); !res.OK {
				b.Fatalf("setup start runtime failed: %+v", res)
			}
			syncReq := Request{
				Op:           OpSyncCapabilities,
				RunOpID:      "run-bench",
				ConfigSeq:    4,
				Capabilities: plan,
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(plan)))
			b.ResetTimer()
			for range b.N {
				s.appliedPlan = ""
				res := s.Handle(ctx, syncReq)
				if !res.OK {
					b.Fatalf("sync capabilities with projection failed: %+v", res)
				}
			}
		})
	}
}
