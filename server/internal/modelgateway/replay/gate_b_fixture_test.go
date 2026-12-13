package replay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestDefaultGateBFixturesDeterministicAndReplayable(t *testing.T) {
	fixtures := DefaultGateBFixtures()
	if len(fixtures) != 34 {
		t.Fatalf("expected 34 standard D-143 + legacy variant fixtures, got %d", len(fixtures))
	}

	// Normalization & order invariance.
	f1 := DefaultGateBFixtureForCLIs([]string{"codex", "claude", "codex"})
	f2 := DefaultGateBFixtureForCLIs([]string{"claude", "codex"})
	d1, err := f1.Digest()
	if err != nil {
		t.Fatal(err)
	}
	d2, err := f2.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("digest drift on normalized CLI set: %s != %s", d1, d2)
	}
	if f1.RequiredT3Restarts != 2 || len(f1.Steps) != 2 {
		t.Fatalf("unexpected full variant fixture shape: steps=%d restarts=%d", len(f1.Steps), f1.RequiredT3Restarts)
	}

	store := NewMemorySessionStore()
	p := New(Options{Sessions: store, Fixtures: fixtures})
	key := SessionKey{TenantID: "tnt_1", VerificationRunID: "ver_1", InstanceCertID: "cert_1"}
	ctx := WithSessionContext(context.Background(), SessionContext{Key: key, FixtureDigest: d1})

	// Unmatched payload must fail closed with 502 and never advance.
	wBad := httptest.NewRecorder()
	if _, err := p.Call(ctx, modelgateway.CallRequest{
		Protocol: wire.Chat, Method: http.MethodPost, Path: "v1/chat/completions",
		Body: []byte(`{"model":"gpt-4o"}`),
	}, wBad); err == nil || wBad.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on unmatched payload, got status=%d err=%v", wBad.Code, err)
	}

	// Fresh session replays both steps deterministically and satisfies ValidateCompletion after restarts.
	key2 := SessionKey{TenantID: "tnt_1", VerificationRunID: "ver_2", InstanceCertID: "cert_2"}
	ctx2 := WithSessionContext(context.Background(), SessionContext{Key: key2, FixtureDigest: d1})
	if _, err := store.EnsureSession(ctx2, key2, d1, len(f1.Steps)); err != nil {
		t.Fatal(err)
	}
	for _, cli := range []string{"claude", "codex"} {
		w := httptest.NewRecorder()
		res, err := p.Call(ctx2, modelgateway.CallRequest{
			Protocol: wire.Chat, Method: http.MethodPost, Path: "v1/chat/completions",
			Body: GateBStepRequestBody(cli),
		}, w)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("replay call for %s failed: status=%d err=%v", cli, res.StatusCode, err)
		}
		if _, err := store.RecordT3Restart(ctx2, key2); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.GetSession(ctx2, key2)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateCompletion(st, f1); err != nil {
		t.Fatalf("ValidateCompletion failed: %v", err)
	}
}
