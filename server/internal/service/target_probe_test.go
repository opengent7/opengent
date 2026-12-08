package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSanitizeAuditURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://user:secret@api.e2b.app/v1?api_key=sk-123#frag", "https://api.e2b.app/v1"},
		{"http://10.0.0.5:3000/api?token=abc", "http://10.0.0.5:3000/api"},
		{"http://10.0.0.5:80", "http://10.0.0.5:80"},
		{"not a url", ""},
	}
	for _, tc := range cases {
		if got := sanitizeAuditURL(tc.in); got != tc.want {
			t.Errorf("sanitizeAuditURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTargetProbeSlotConcurrencyAndRateLimit(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC))
	svc := NewTargetService(nil, nil, clk, InstallInfo{}, nil)
	svc.SetProbeLimiter(memoryProbeLimiter{mem: ratelimit.NewMemory(5, time.Minute, clk)})

	ctx := context.Background()
	var releases []func()
	for i := range targetProbeMaxConcurrent {
		rel, err := svc.acquireProbeSlot(ctx, "tnt_a")
		if err != nil {
			t.Fatalf("slot %d failed unexpectedly: %v", i, err)
		}
		releases = append(releases, rel)
	}
	// 5th concurrent probe is rejected without consuming a rate-limit token.
	if _, err := svc.acquireProbeSlot(ctx, "tnt_a"); err == nil {
		t.Fatal("expected concurrency limit error on 5th concurrent probe")
	} else {
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.CodeRateLimited {
			t.Fatalf("expected RATE_LIMITED, got %v", err)
		}
	}
	for _, rel := range releases {
		rel()
	}
	// 5th probe in the minute window still succeeds; 6th hits the per-minute limit.
	rel5, err := svc.acquireProbeSlot(ctx, "tnt_a")
	if err != nil {
		t.Fatalf("expected 5th minute probe to succeed after releasing slots: %v", err)
	}
	rel5()
	if _, err := svc.acquireProbeSlot(ctx, "tnt_a"); err == nil {
		t.Fatal("expected minute rate limit error after 5 probes")
	}
	// Another tenant is unaffected.
	relB, err := svc.acquireProbeSlot(ctx, "tnt_b")
	if err != nil {
		t.Fatalf("tenant B should have independent quota: %v", err)
	}
	relB()
}

func TestTargetProbeSlotConcurrentFirstAccessRace(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	// Test both NewTargetService and zero-value TargetService with concurrent first calls under -race.
	for _, svc := range []*TargetService{
		NewTargetService(nil, nil, clk, InstallInfo{}, nil),
		{clock: clk},
	} {
		const workers = 16
		start := make(chan struct{})
		hold := make(chan struct{})
		var acquired atomic.Int32
		var rejected atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				<-start
				rel, err := svc.acquireProbeSlot(context.Background(), "tnt_race")
				if err != nil {
					rejected.Add(1)
					return
				}
				acquired.Add(1)
				<-hold
				rel()
			}()
		}
		close(start)
		// Wait briefly for all workers to attempt acquisition while slots are held.
		deadline := time.Now().Add(2 * time.Second)
		for int(acquired.Load()+rejected.Load()) < workers && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		if got := acquired.Load(); got != targetProbeMaxConcurrent {
			close(hold)
			wg.Wait()
			t.Fatalf("concurrent acquired = %d, want %d", got, targetProbeMaxConcurrent)
		}
		close(hold)
		wg.Wait()
	}
}

type panickingSandboxDriver struct{}

func (panickingSandboxDriver) Capabilities() provider.Capabilities { return provider.Capabilities{} }

func (panickingSandboxDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	panic("boom")
}

func TestRunSandboxProbeReleasesSlotOnPanic(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	svc := NewTargetService(nil, nil, clk, InstallInfo{}, nil)
	svc.SetSandboxDrivers(map[string]SandboxDriver{"e2b": panickingSandboxDriver{}})

	for range targetProbeMaxConcurrent + 2 {
		func() {
			defer func() { _ = recover() }()
			_, _ = svc.runSandboxProbe(context.Background(), "tnt_panic", sqlc.TargetSandboxConfig{Driver: "e2b"}, "key")
		}()
	}
	// If slots leaked on panic, acquiring targetProbeMaxConcurrent slots would fail.
	var rels []func()
	for i := range targetProbeMaxConcurrent {
		rel, err := svc.acquireProbeSlot(context.Background(), "tnt_panic")
		if err != nil {
			t.Fatalf("slot %d leaked after panic: %v", i, err)
		}
		rels = append(rels, rel)
	}
	for _, rel := range rels {
		rel()
	}
}

func TestOpenK8sCredentialRespectsProductionTLSPolicy(t *testing.T) {
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"Kind":"token","APIServer":"https://10.0.0.1:6443","Token":"tok-12345678","Insecure":true}`)
	enc, err := box.Seal(raw, k8sCredentialPurpose("tnt_1", "tgt_1"))
	if err != nil {
		t.Fatal(err)
	}
	row := sqlc.TargetK8sCredential{TenantID: "tnt_1", TargetID: "tgt_1", CredentialEnc: enc}

	prodSvc := NewTargetService(nil, nil, nil, InstallInfo{Development: false}, nil)
	prodSvc.SetK8sCredentials(box)
	if _, err := prodSvc.openK8sCredential(row); !errors.Is(err, k8s.ErrInsecureCredential) {
		t.Fatalf("production openK8sCredential must reject insecure credential, got %v", err)
	}

	devSvc := NewTargetService(nil, nil, nil, InstallInfo{Development: true}, nil)
	devSvc.SetK8sCredentials(box)
	if p, err := devSvc.openK8sCredential(row); err != nil || !p.Insecure {
		t.Fatalf("development openK8sCredential should accept insecure credential, got %+v %v", p, err)
	}
}
