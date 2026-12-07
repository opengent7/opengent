package connector

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

type breakerKey struct {
	tenant string
	addr   string
}

type breakerShadow struct {
	count   int
	last    time.Time
	digests map[string]struct{}
}

func (s *breakerShadow) applyCooldown(limit AuthFailureLimit, now time.Time) {
	if limit.Cooldown > 0 && s.count >= limit.Limit-1 && s.count > 0 && !now.Before(s.last.Add(limit.Cooldown)) {
		s.count = 0
		clear(s.digests)
	}
}

type inflightHold struct {
	tenant string
	addr   string
	digest string
	entry  *hostFailures
}

type managementBreakerMachine struct {
	client      *ManagementClient
	clk         *clocktest.Fake
	canceledCtx context.Context
	limit       AuthFailureLimit
	maxEntries  int

	victims     []breakerKey
	victimModel map[breakerKey]*breakerShadow
	spamFixed   []string
	spamSeq     int
	digests     []string
	holds       []inflightHold
}

func newManagementBreakerMachine(g *proptest.Gen) proptest.Machine {
	limit := g.Int(1, 5)
	cooldown := proptest.OneOf(g, time.Duration(0), 5*time.Minute, DefaultAuthFailureCooldown)
	maxEntries := g.Int(4, 10)
	clk := clocktest.New(time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC))

	c := &ManagementClient{
		clock:      clk.Now,
		limit:      AuthFailureLimit{Limit: limit, Cooldown: cooldown},
		maxEntries: maxEntries,
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Victim tenants each own strictly fewer addresses than maxEntries, so their own
	// buckets can never legitimately overflow — any loss of victim state indicates a
	// cross-tenant isolation bug.
	victims := []breakerKey{
		{tenant: "tnt_b", addr: "victim-b1.example:443"},
		{tenant: "tnt_b", addr: "victim-b2.example:443"},
		{tenant: "tnt_c", addr: "victim-c1.example:443"},
	}
	victimModel := make(map[breakerKey]*breakerShadow, len(victims))
	for _, k := range victims {
		victimModel[k] = &breakerShadow{digests: map[string]struct{}{}}
	}
	return &managementBreakerMachine{
		client:      c,
		clk:         clk,
		canceledCtx: cctx,
		limit:       c.limit,
		maxEntries:  maxEntries,
		victims:     victims,
		victimModel: victimModel,
		spamFixed:   []string{"spam-hot-1.example:443", "spam-hot-2.example:443"},
		digests:     []string{"dig-0", "dig-1", "dig-2", "dig-3", "dig-4", "dig-5"},
	}
}

func (m *managementBreakerMachine) inflightCount(tenant, addr string) int {
	n := 0
	for _, h := range m.holds {
		if h.tenant == tenant && h.addr == addr {
			n++
		}
	}
	return n
}

func (m *managementBreakerMachine) nextSpamAddr() string {
	m.spamSeq++
	return fmt.Sprintf("spam-u-%d.example:443", m.spamSeq)
}

func (m *managementBreakerMachine) Step(g *proptest.Gen) proptest.Action {
	choice := g.Int(0, 99)
	switch {
	case choice < 30:
		return m.stepVictimAdmit(g)
	case choice < 52 && len(m.holds) > 0:
		return m.stepSettleHold(g)
	case choice < 72:
		return m.stepSpammerAdmit(g)
	case choice < 86:
		return m.stepSpammerMassBurst(g)
	default:
		return m.stepAdvanceClock(g)
	}
}

func (m *managementBreakerMachine) stepVictimAdmit(g *proptest.Gen) proptest.Action {
	vk := proptest.OneOf(g, m.victims...)
	sh := m.victimModel[vk]
	digest := proptest.OneOf(g, m.digests...)
	if len(sh.digests) > 0 && g.Bool() {
		// Pick a deterministic already-failed digest to exercise the limit-1 gate.
		keys := make([]string, 0, len(sh.digests))
		for d := range sh.digests {
			keys = append(keys, d)
		}
		slices.Sort(keys)
		digest = keys[g.Int(0, len(keys)-1)]
	}
	holdOnly := g.Int(0, 2) == 0
	outcome := proptest.OneOf(g, authRejected, authRejected, authAccepted, authUnknown)

	return proptest.Action{
		Name: fmt.Sprintf("victim_admit(%s,%s,%s,hold=%v)", vk.tenant, vk.addr, digest, holdOnly),
		Run: func(t *testing.T) {
			now := m.clk.Now()
			sh.applyCooldown(m.limit, now)
			_, failedBefore := sh.digests[digest]
			inflight := m.inflightCount(vk.tenant, vk.addr)
			used := sh.count + inflight

			entry, err := m.client.admit(WithTenant(m.canceledCtx, vk.tenant), vk.addr, digest)

			switch {
			case sh.count >= m.limit.Limit, sh.count >= m.limit.Limit-1 && failedBefore:
				if !errors.Is(err, ErrAuthFailureLimit) {
					t.Fatalf("victim %+v count=%d failedBefore=%v: got (%v, %v), want ErrAuthFailureLimit",
						vk, sh.count, failedBefore, entry, err)
				}
			case used < m.limit.Limit-1, used < m.limit.Limit && !failedBefore:
				if err != nil || entry == nil {
					t.Fatalf("victim %+v count=%d inflight=%d failedBefore=%v: expected admit, got (%v, %v)",
						vk, sh.count, inflight, failedBefore, entry, err)
				}
				if holdOnly {
					m.holds = append(m.holds, inflightHold{tenant: vk.tenant, addr: vk.addr, digest: digest, entry: entry})
				} else {
					m.client.settle(entry, digest, outcome)
					m.applyOutcome(sh, digest, outcome)
				}
			default:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("victim %+v saturated (count=%d inflight=%d): got (%v, %v), want context.Canceled",
						vk, sh.count, inflight, entry, err)
				}
			}
		},
	}
}

func (m *managementBreakerMachine) stepSpammerAdmit(g *proptest.Gen) proptest.Action {
	addr := m.nextSpamAddr()
	if g.Int(0, 3) == 0 {
		addr = proptest.OneOf(g, m.spamFixed...)
	}
	digest := proptest.OneOf(g, m.digests...)
	holdOnly := g.Int(0, 2) == 0
	outcome := proptest.OneOf(g, authRejected, authAccepted, authUnknown)

	return proptest.Action{
		Name: fmt.Sprintf("spam_admit(%s,hold=%v)", addr, holdOnly),
		Run: func(_ *testing.T) {
			entry, err := m.client.admit(WithTenant(m.canceledCtx, "tnt_a"), addr, digest)
			if err != nil {
				return
			}
			if holdOnly {
				m.holds = append(m.holds, inflightHold{tenant: "tnt_a", addr: addr, digest: digest, entry: entry})
			} else {
				m.client.settle(entry, digest, outcome)
			}
		},
	}
}

func (m *managementBreakerMachine) stepSpammerMassBurst(g *proptest.Gen) proptest.Action {
	burst := m.maxEntries + g.Int(2, m.maxEntries*2)
	allReject := g.Bool()
	return proptest.Action{
		Name: fmt.Sprintf("spam_burst(n=%d,allReject=%v)", burst, allReject),
		Run: func(t *testing.T) {
			ctx := WithTenant(m.canceledCtx, "tnt_a")
			for i := range burst {
				addr := m.nextSpamAddr()
				entry, err := m.client.admit(ctx, addr, "spam-dig")
				if err != nil {
					t.Fatalf("unique spam address %s failed admit: %v", addr, err)
				}
				out := authRejected
				if !allReject && i%2 == 1 {
					out = authAccepted
				}
				m.client.settle(entry, "spam-dig", out)
			}
		},
	}
}

func (m *managementBreakerMachine) stepSettleHold(g *proptest.Gen) proptest.Action {
	idx := g.Int(0, len(m.holds)-1)
	outcome := proptest.OneOf(g, authRejected, authAccepted, authUnknown)
	h := m.holds[idx]
	return proptest.Action{
		Name: fmt.Sprintf("settle(%s,%s,%d)", h.tenant, h.addr, outcome),
		Run: func(_ *testing.T) {
			m.holds = append(m.holds[:idx], m.holds[idx+1:]...)
			m.client.settle(h.entry, h.digest, outcome)
			if sh, ok := m.victimModel[breakerKey{tenant: h.tenant, addr: h.addr}]; ok {
				m.applyOutcome(sh, h.digest, outcome)
			}
		},
	}
}

func (m *managementBreakerMachine) stepAdvanceClock(g *proptest.Gen) proptest.Action {
	var delta time.Duration
	if m.limit.Cooldown == 0 {
		delta = time.Duration(g.Int(1, 3600)) * time.Second
	} else if g.Bool() {
		// Strictly partial step (< cooldown) so tripped entries must remain tripped.
		maxSec := int(m.limit.Cooldown/time.Second) - 1
		delta = time.Duration(g.Int(1, max(1, maxSec/2))) * time.Second
	} else {
		delta = m.limit.Cooldown + time.Duration(g.Int(0, 60))*time.Second
	}
	return proptest.Action{
		Name: fmt.Sprintf("clock(+%s)", delta),
		Run: func(_ *testing.T) {
			m.clk.Advance(delta)
		},
	}
}

func (m *managementBreakerMachine) applyOutcome(sh *breakerShadow, digest string, outcome authOutcome) {
	switch outcome {
	case authRejected:
		sh.count++
		sh.digests[digest] = struct{}{}
		sh.last = m.clk.Now()
	case authAccepted:
		sh.count = 0
		clear(sh.digests)
	}
}

func (m *managementBreakerMachine) Check(t *testing.T) {
	t.Helper()
	now := m.clk.Now()

	m.client.mu.Lock()
	// 1. Every in-flight hold across ALL tenants (including spammer tnt_a) MUST still reside
	//    in c.failures[tenant][addr] with the exact *hostFailures pointer returned by admit.
	expectedInflight := make(map[breakerKey]int, len(m.holds))
	for _, h := range m.holds {
		k := breakerKey{tenant: h.tenant, addr: h.addr}
		expectedInflight[k]++
		got := m.client.failures[h.tenant][h.addr]
		if got != h.entry {
			m.client.mu.Unlock()
			t.Fatalf("in-flight entry dropped/replaced for %+v: map has %p, hold has %p", k, got, h.entry)
		}
	}

	// 2. Every map entry has exact non-negative inflight matching shadow holds, and
	//    every tenant bucket keeps idle entries bounded.
	for tenant, bucket := range m.client.failures {
		for addr, e := range bucket {
			wantInflight := expectedInflight[breakerKey{tenant: tenant, addr: addr}]
			if e.inflight != wantInflight || e.inflight < 0 {
				m.client.mu.Unlock()
				t.Fatalf("entry (%s,%s) inflight=%d, want %d", tenant, addr, e.inflight, wantInflight)
			}
		}
	}

	// 3. Victim entries MUST match shadow count/digests/last verbatim (never evicted/reset by tnt_a).
	type probeCheck struct {
		vk     breakerKey
		digest string
		reason string
	}
	var probes []probeCheck
	for _, vk := range m.victims {
		sh := m.victimModel[vk]
		e := m.client.failures[vk.tenant][vk.addr]
		if sh.count == 0 && expectedInflight[vk] == 0 {
			if e != nil && e.count != 0 {
				m.client.mu.Unlock()
				t.Fatalf("victim %+v expected clean count=0, got %d", vk, e.count)
			}
			continue
		}
		if e == nil {
			m.client.mu.Unlock()
			t.Fatalf("victim %+v was evicted while active (shadow count=%d inflight=%d)", vk, sh.count, expectedInflight[vk])
		}
		if e.count != sh.count || !e.last.Equal(sh.last) || len(e.digests) != len(sh.digests) {
			m.client.mu.Unlock()
			t.Fatalf("victim %+v diverged: got count=%d last=%v digests=%d, want count=%d last=%v digests=%d",
				vk, e.count, e.last, len(e.digests), sh.count, sh.last, len(sh.digests))
		}
		for d := range sh.digests {
			if _, ok := e.digests[d]; !ok {
				m.client.mu.Unlock()
				t.Fatalf("victim %+v missing failed digest %q", vk, d)
			}
		}

		// Check tripped-until-cooldown invariant via non-mutating reject probes.
		expired := m.limit.Cooldown > 0 && sh.count >= m.limit.Limit-1 && sh.count > 0 && !now.Before(sh.last.Add(m.limit.Cooldown))
		if !expired && sh.count >= m.limit.Limit {
			probes = append(probes, probeCheck{vk: vk, digest: "never-seen-digest", reason: "tripped>=limit"})
		} else if !expired && sh.count == m.limit.Limit-1 && sh.count > 0 {
			for d := range sh.digests {
				probes = append(probes, probeCheck{vk: vk, digest: d, reason: "seen-at-limit-1"})
				break
			}
		}
	}
	m.client.mu.Unlock()

	for _, p := range probes {
		entry, err := m.client.admit(WithTenant(m.canceledCtx, p.vk.tenant), p.vk.addr, p.digest)
		if !errors.Is(err, ErrAuthFailureLimit) {
			if entry != nil {
				m.client.settle(entry, p.digest, authUnknown)
			}
			t.Fatalf("victim %+v (%s) admitted unexpectedly: entry=%v err=%v", p.vk, p.reason, entry, err)
		}
	}
}

func TestManagementBreakerStateMachineProp(t *testing.T) {
	proptest.RunStateMachine(t, 120, 60, newManagementBreakerMachine)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestManagementBreakerTenantSpamIsolationProp(t *testing.T) {
	proptest.Check(t, 60, func(t *testing.T, g *proptest.Gen) {
		limit := g.Int(1, 5)
		cooldown := proptest.OneOf(g, time.Duration(0), 10*time.Minute, DefaultAuthFailureCooldown)
		maxEntries := g.Int(4, 16)
		spamCount := maxEntries + g.Int(4, maxEntries*3)

		var victimHits atomic.Int32
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "victim.backend.test:443" {
				victimHits.Add(1)
			}
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		})
		clk := clocktest.New(time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC))
		ep := Endpoint{Method: http.MethodGet, Path: "/api/x"}
		conn := New(Backend{
			PluginKey:           "test",
			Version:             "1.0.0",
			ManagementEndpoints: []Endpoint{ep},
			AuthFailures:        AuthFailureLimit{Limit: limit, Cooldown: cooldown},
		}, Options{
			Client: &http.Client{Transport: rt},
			Clock:  clk,
		})
		c := conn.mgmt
		c.maxEntries = maxEntries

		victimBase, _ := url.Parse("https://victim.backend.test:443")
		victimCtx := WithTenant(context.Background(), "tnt_b")
		for i := range limit {
			_, err := c.Do(victimCtx, victimBase, ManagementRequest{
				Method: http.MethodGet,
				Path:   "/api/x",
				Header: http.Header{"Authorization": {fmt.Sprintf("Bearer victim-bad-%d", i)}},
			})
			if errors.Is(err, ErrAuthFailureLimit) || modelgateway.Classify(err) != modelgateway.ErrorManagementForbidden {
				t.Fatalf("trip attempt %d/%d: unexpected err %v", i+1, limit, err)
			}
		}
		if got := int(victimHits.Load()); got != limit {
			t.Fatalf("victim hits=%d, want %d", got, limit)
		}

		// Tenant A floods unique addresses well past maxEntries (both same host and distinct hosts).
		spamCtx := WithTenant(context.Background(), "tnt_a")
		for i := range spamCount {
			spamBase, _ := url.Parse(fmt.Sprintf("https://spam-%d.backend.test:443", i))
			_, _ = c.Do(spamCtx, spamBase, ManagementRequest{
				Method: http.MethodGet,
				Path:   "/api/x",
				Header: http.Header{"Authorization": {"Bearer spam-bad"}},
			})
		}
		// Tenant A's own bucket stays bounded by maxEntries.
		c.mu.Lock()
		spamBucketLen := len(c.failures["tnt_a"])
		c.mu.Unlock()
		if spamBucketLen == 0 || spamBucketLen > maxEntries {
			t.Fatalf("tenant A bucket len=%d, want in [1, %d]", spamBucketLen, maxEntries)
		}

		// Tenant B MUST still be tripped and MUST NOT hit the upstream transport.
		_, err := c.Do(victimCtx, victimBase, ManagementRequest{
			Method: http.MethodGet,
			Path:   "/api/x",
			Header: http.Header{"Authorization": {"Bearer victim-fresh-key"}},
		})
		if !errors.Is(err, ErrAuthFailureLimit) || int(victimHits.Load()) != limit {
			t.Fatalf("tenant B was un-tripped by tenant A spam: err=%v hits=%d (want %d)", err, victimHits.Load(), limit)
		}

		// Advance strictly less than cooldown (or arbitrary span when cooldown == 0): MUST stay tripped.
		waitSpan := cooldown
		if waitSpan == 0 {
			waitSpan = DefaultAuthFailureCooldown
		}
		clk.Advance(waitSpan - time.Second)
		_, err = c.Do(victimCtx, victimBase, ManagementRequest{
			Method: http.MethodGet,
			Path:   "/api/x",
			Header: http.Header{"Authorization": {"Bearer victim-before-cooldown"}},
		})
		if !errors.Is(err, ErrAuthFailureLimit) || int(victimHits.Load()) != limit {
			t.Fatalf("tenant B released before cooldown: err=%v hits=%d", err, victimHits.Load())
		}

		// Advance the final second: released iff cooldown > 0.
		clk.Advance(time.Second)
		_, err = c.Do(victimCtx, victimBase, ManagementRequest{
			Method: http.MethodGet,
			Path:   "/api/x",
			Header: http.Header{"Authorization": {"Bearer victim-after-cooldown"}},
		})
		if cooldown == 0 {
			if !errors.Is(err, ErrAuthFailureLimit) || int(victimHits.Load()) != limit {
				t.Fatalf("cooldown=0 released breaker: err=%v hits=%d", err, victimHits.Load())
			}
		} else if errors.Is(err, ErrAuthFailureLimit) || int(victimHits.Load()) != limit+1 {
			t.Fatalf("cooldown=%s did not release breaker: err=%v hits=%d", cooldown, err, victimHits.Load())
		}
	})
}

func TestManagementBreakerInFlightPreservedOnResetProp(t *testing.T) {
	proptest.Check(t, 60, func(t *testing.T, g *proptest.Gen) {
		limit := g.Int(2, 5)
		maxEntries := g.Int(3, 8)
		inFlightCount := g.Int(1, maxEntries+3)
		clk := clocktest.New(time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC))
		c := &ManagementClient{
			clock:      clk.Now,
			limit:      AuthFailureLimit{Limit: limit, Cooldown: DefaultAuthFailureCooldown},
			maxEntries: maxEntries,
		}
		ctxA := WithTenant(context.Background(), "tnt_a")

		type held struct {
			addr   string
			digest string
			entry  *hostFailures
		}
		holds := make([]held, 0, inFlightCount)
		for i := range inFlightCount {
			addr := fmt.Sprintf("inflight-%d.example:443", i)
			dig := fmt.Sprintf("dig-%d", i)
			entry, err := c.admit(ctxA, addr, dig)
			if err != nil || entry == nil {
				t.Fatalf("admit inflight %d: (%v, %v)", i, entry, err)
			}
			holds = append(holds, held{addr: addr, digest: dig, entry: entry})
		}

		// Force multiple Pass-2 resets inside tnt_a with failing unique addresses.
		for i := range maxEntries * 3 {
			addr := fmt.Sprintf("flood-%d.example:443", i)
			entry, err := c.admit(ctxA, addr, "flood-dig")
			if err != nil || entry == nil {
				t.Fatalf("admit flood %d: (%v, %v)", i, entry, err)
			}
			c.settle(entry, "flood-dig", authRejected)
		}

		// Every single in-flight entry MUST still exist with identical pointer and inflight == 1.
		c.mu.Lock()
		for _, h := range holds {
			got := c.failures["tnt_a"][h.addr]
			if got != h.entry || got.inflight != 1 {
				c.mu.Unlock()
				t.Fatalf("in-flight entry %s lost on reset: got=%p (inflight=%v) want=%p",
					h.addr, got, got != nil && got.inflight == 1, h.entry)
			}
		}
		c.mu.Unlock()

		// Settling the preserved holds must update the live entries in the map.
		for _, h := range holds {
			c.settle(h.entry, h.digest, authRejected)
		}
		c.mu.Lock()
		for _, h := range holds {
			got := c.failures["tnt_a"][h.addr]
			if got != h.entry || got.inflight != 0 || got.count != 1 {
				c.mu.Unlock()
				t.Fatalf("settled entry %s mismatch: got=%p count=%d inflight=%d", h.addr, got, got.count, got.inflight)
			}
		}
		c.mu.Unlock()
	})
}
