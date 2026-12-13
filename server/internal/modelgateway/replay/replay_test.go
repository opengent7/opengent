package replay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func sampleGateBFixture(t *testing.T) (Fixture, string) {
	t.Helper()
	b0 := []byte(`{"model":"gpt-replay","messages":[{"role":"user","content":"step0"}]}`)
	b1 := []byte(`{"model":"gpt-replay","messages":[{"role":"user","content":"step1"}]}`)
	f := Fixture{
		FixtureVersion:     "gate-b-v1",
		FixtureID:          "gate-b-basic",
		Protocol:           wire.Chat,
		RequiredT3Restarts: 1,
		Steps: []Step{
			{
				Seq:                   0,
				Method:                http.MethodPost,
				Path:                  "v1/chat/completions",
				ExpectedRequestDigest: CanonicalRequestDigest(wire.Chat, http.MethodPost, "v1/chat/completions", b0),
				SSEChunks:             []string{"data: {\"choices\":[{\"delta\":{\"content\":\"ok-0\"}}]}\n\n", "data: [DONE]\n\n"},
				Usage:                 meter.Usage{Input: 10, Output: 5},
				RestartT3After:        true,
			},
			{
				Seq:                   1,
				Method:                http.MethodPost,
				Path:                  "v1/chat/completions",
				ExpectedRequestDigest: CanonicalRequestDigest(wire.Chat, http.MethodPost, "v1/chat/completions", b1),
				ResponseBody:          `{"id":"rep_1","choices":[{"message":{"role":"assistant","content":"ok-1"}}]}`,
				Usage:                 meter.Usage{Input: 12, Output: 7},
			},
		},
	}
	d, err := f.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return f, d
}

func TestReplayFullConsumptionDuplicateRetryMismatch502AndGatewayRestart(t *testing.T) {
	f, digest := sampleGateBFixture(t)
	store := NewMemorySessionStore()
	p1 := New(Options{Sessions: store, Fixtures: []Fixture{f}})

	key := SessionKey{TenantID: "tnt_v", VerificationRunID: "rvf_01", InstanceCertID: "cert_serial_1"}
	ctx := WithSessionContext(context.Background(), SessionContext{Key: key, FixtureDigest: digest})

	// Step 0 with differently ordered JSON keys must still match via CanonicalRequestDigest!
	req0 := modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"messages":[{"content":"step0","role":"user"}],"model":"gpt-replay"}`),
	}
	w0 := httptest.NewRecorder()
	res0, err := p1.Call(ctx, req0, w0)
	if err != nil || res0.StatusCode != http.StatusOK || !res0.Wrote {
		t.Fatalf("step 0: res=%+v err=%v", res0, err)
	}
	if !strings.Contains(w0.Body.String(), "ok-0") {
		t.Fatalf("step 0 body = %q", w0.Body.String())
	}

	// Exact retry of step 0 counts as duplicate (not unmatched) and replays step 0 safely.
	wDup := httptest.NewRecorder()
	if _, err := p1.Call(ctx, req0, wDup); err != nil {
		t.Fatalf("duplicate retry err = %v", err)
	}
	if wDup.Header().Get("X-OpenGent-Replay-Duplicate") != "true" {
		t.Fatalf("expected duplicate header, got %q", wDup.Header().Get("X-OpenGent-Replay-Duplicate"))
	}

	// Simulate Gateway process restart: fresh Plugin p2 backed by persisted store + scripted T3 restart.
	if _, err := store.RecordT3Restart(ctx, key); err != nil {
		t.Fatal(err)
	}
	p2 := New(Options{Sessions: store, Fixtures: []Fixture{f}})

	// Step 1 continues seamlessly across Gateway & T3 restart!
	req1 := modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-replay","messages":[{"role":"user","content":"step1"}]}`),
	}
	w1 := httptest.NewRecorder()
	if _, err := p2.Call(ctx, req1, w1); err != nil {
		t.Fatalf("step 1 after restart err = %v", err)
	}

	st, err := store.GetSession(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if st.DuplicateHits != 1 || st.ConsumedSteps != 2 || st.UnmatchedHits != 0 || st.T3RestartsObserved != 1 {
		t.Fatalf("unexpected session state: %+v", st)
	}
	if err := ValidateCompletion(st, f); err != nil {
		t.Fatalf("ValidateCompletion failed: %v", err)
	}

	// Any extra / unmatched request fails closed with 502 and non-retryable ErrorReplayUnmatched.
	wBad := httptest.NewRecorder()
	_, err = p2.Call(ctx, modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Body:     []byte(`{"model":"gpt-replay","messages":[{"role":"user","content":"unexpected"}]}`),
	}, wBad)
	if err == nil || wBad.Code != http.StatusBadGateway {
		t.Fatalf("unmatched request must fail closed with 502, got code=%d err=%v", wBad.Code, err)
	}
	stAfter, _ := store.GetSession(ctx, key)
	if stAfter.UnmatchedHits != 1 {
		t.Fatalf("expected unmatched_hits=1, got %d", stAfter.UnmatchedHits)
	}
	if err := ValidateCompletion(stAfter, f); err == nil {
		t.Fatal("ValidateCompletion must fail when unmatched_hits > 0")
	}

	// Reject any upstream credential on replay route by construction.
	wCred := httptest.NewRecorder()
	_, err = p2.Call(ctx, modelgateway.CallRequest{
		Protocol: wire.Chat,
		Method:   http.MethodPost,
		Path:     "v1/chat/completions",
		Upstream: modelgateway.Upstream{Credential: modelgateway.Credential{Header: "Authorization", Value: "Bearer sk-real"}},
	}, wCred)
	if err == nil || wCred.Code != http.StatusBadGateway {
		t.Fatalf("upstream credential on replay must fail closed with 502, got code=%d err=%v", wCred.Code, err)
	}
}

func TestReplayPropertyUnmatchedNeverAdvances(t *testing.T) {
	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		stepsN := g.Int(1, 4)
		steps := make([]Step, stepsN)
		bodies := make([][]byte, stepsN)
		for i := range stepsN {
			bodies[i] = []byte(`{"step":` + string(rune('0'+i)) + `}`)
			steps[i] = Step{
				Seq:                   i,
				Method:                http.MethodPost,
				Path:                  "v1/chat/completions",
				ExpectedRequestDigest: CanonicalRequestDigest(wire.Chat, http.MethodPost, "v1/chat/completions", bodies[i]),
				ResponseBody:          `{"ok":true}`,
			}
		}
		f := Fixture{FixtureVersion: "v1", FixtureID: "prop", Protocol: wire.Chat, Steps: steps}
		digest, err := f.Digest()
		if err != nil {
			t.Fatal(err)
		}
		store := NewMemorySessionStore()
		p := New(Options{Sessions: store, Fixtures: []Fixture{f}})
		key := SessionKey{TenantID: "t1", VerificationRunID: "rvf_p", InstanceCertID: "c1"}
		ctx := WithSessionContext(context.Background(), SessionContext{Key: key, FixtureDigest: digest})

		consumed := 0
		unmatched := 0
		for range 12 {
			choice := g.Int(0, 2)
			var body []byte
			expectMatch := false
			expectDup := false
			switch choice {
			case 0: // Next expected step
				if consumed < stepsN {
					body = bodies[consumed]
					expectMatch = true
				} else {
					body = []byte(`{"step":"overflow"}`)
				}
			case 1: // Duplicate of last step
				if consumed > 0 {
					body = bodies[consumed-1]
					expectMatch = true
					expectDup = true
				} else {
					body = []byte(`{"step":"early-dup"}`)
				}
			default: // Tampered request
				body = []byte(`{"tampered":` + g.AlphaNum(1, 8) + `}`)
			}
			w := httptest.NewRecorder()
			_, callErr := p.Call(ctx, modelgateway.CallRequest{
				Protocol: wire.Chat, Method: http.MethodPost, Path: "v1/chat/completions", Body: body,
			}, w)
			if expectMatch {
				if callErr != nil || w.Code != http.StatusOK {
					t.Fatalf("expected match (dup=%v) at consumed=%d, got code=%d err=%v", expectDup, consumed, w.Code, callErr)
				}
				if !expectDup {
					consumed++
				}
			} else {
				if callErr == nil || w.Code != http.StatusBadGateway {
					t.Fatalf("expected fail-closed 502 for unmatched request, got code=%d err=%v", w.Code, callErr)
				}
				unmatched++
			}
		}
		st, err := store.GetSession(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if st.ConsumedSteps != consumed || st.UnmatchedHits != unmatched {
			t.Fatalf("state mismatch: got consumed=%d unmatched=%d, want %d/%d", st.ConsumedSteps, st.UnmatchedHits, consumed, unmatched)
		}
	})
}

func TestDefaultGateBFixturesCoversAllD143Variants(t *testing.T) {
	fixtures := DefaultGateBFixtures()
	// 2^5 = 32 D-143 subsets (including base/t3 + full 5-CLI) + 2 legacy aliases (claude, claude+codex).
	if len(fixtures) != 34 {
		t.Fatalf("DefaultGateBFixtures count = %d, want 34", len(fixtures))
	}

	store := NewMemorySessionStore()
	p := New(Options{Sessions: store, Fixtures: fixtures})

	cases := []struct {
		name      string
		clis      []string
		wantSteps int
	}{
		{name: "base-empty", clis: nil, wantSteps: 1},
		{name: "base-t3", clis: []string{"t3"}, wantSteps: 1},
		{name: "full-d143", clis: []string{"claude-code", "codex", "opencode", "pi", "antigravity"}, wantSteps: 5},
		{name: "subset-claude-code-codex", clis: []string{"codex", "claude-code"}, wantSteps: 2},
		{name: "legacy-claude-codex", clis: []string{"claude", "codex"}, wantSteps: 2},
	}

	seenDigests := make(map[string]string, len(cases))
	for _, tc := range cases {
		f := DefaultGateBFixtureForCLIs(tc.clis)
		if len(f.Steps) != tc.wantSteps || f.RequiredT3Restarts != tc.wantSteps {
			t.Fatalf("%s: steps=%d restarts=%d, want %d", tc.name, len(f.Steps), f.RequiredT3Restarts, tc.wantSteps)
		}
		d, err := f.Digest()
		if err != nil {
			t.Fatalf("%s: digest err=%v", tc.name, err)
		}
		if prev, ok := seenDigests[d]; ok && (prev != "base-empty" || tc.name != "base-t3") {
			t.Fatalf("digest collision between %s and %s: %s", prev, tc.name, d)
		}
		seenDigests[d] = tc.name

		key := SessionKey{TenantID: "tnt_v", VerificationRunID: "rvf_" + tc.name, InstanceCertID: "cert_" + tc.name}
		if _, err := store.EnsureSession(context.Background(), key, d, len(f.Steps)); err != nil {
			t.Fatalf("%s: ensure session: %v", tc.name, err)
		}
		ctx := WithSessionContext(context.Background(), SessionContext{Key: key, FixtureDigest: d})
		clis := tc.clis
		if len(clis) == 0 {
			clis = []string{"t3"}
		}
		sorted := append([]string(nil), clis...)
		// Replay fixture steps are canonically sorted by CLI name.
		for i := range sorted {
			for j := i + 1; j < len(sorted); j++ {
				if sorted[j] < sorted[i] {
					sorted[i], sorted[j] = sorted[j], sorted[i]
				}
			}
		}
		for _, cli := range sorted {
			w := httptest.NewRecorder()
			res, err := p.Call(ctx, modelgateway.CallRequest{
				Protocol: wire.Chat,
				Method:   http.MethodPost,
				Path:     "v1/chat/completions",
				Body:     GateBStepRequestBody(cli),
			}, w)
			if err != nil || res.StatusCode != http.StatusOK {
				t.Fatalf("%s cli=%s: replay call failed status=%d err=%v", tc.name, cli, res.StatusCode, err)
			}
			if _, err := store.RecordT3Restart(context.Background(), key); err != nil {
				t.Fatalf("%s cli=%s: record restart: %v", tc.name, cli, err)
			}
		}
		st, err := store.GetSession(context.Background(), key)
		if err != nil {
			t.Fatalf("%s: get session: %v", tc.name, err)
		}
		if err := ValidateCompletion(st, f); err != nil {
			t.Fatalf("%s: ValidateCompletion: %v", tc.name, err)
		}
	}
}
