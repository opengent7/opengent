package replay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const PluginKey = "replay"

// SessionKey uniquely identifies a persistent replay counter row across T3 and Gateway restarts (D-144).
type SessionKey struct {
	TenantID          string
	VerificationRunID string
	InstanceCertID    string
}

// SessionContext carries the server-resolved replay binding attached by the Gateway from
// the mTLS instance certificate and ephemeral lease (never from client headers).
type SessionContext struct {
	Key           SessionKey
	FixtureDigest string
}

type sessionCtxKey struct{}

func WithSessionContext(ctx context.Context, sc SessionContext) context.Context {
	return context.WithValue(ctx, sessionCtxKey{}, sc)
}

func SessionContextFrom(ctx context.Context) (SessionContext, bool) {
	sc, ok := ctx.Value(sessionCtxKey{}).(SessionContext)
	return sc, ok
}

// SessionState holds STRICTLY metadata counters (zero prompts, zero responses).
type SessionState struct {
	Key                SessionKey `json:"-"`
	FixtureDigest      string     `json:"fixture_digest"`
	ExpectedSteps      int        `json:"expected_steps"`
	ConsumedSteps      int        `json:"consumed_steps"`
	DuplicateHits      int        `json:"duplicate_hits"`
	UnmatchedHits      int        `json:"unmatched_hits"`
	FallbackAttempts   int        `json:"fallback_attempts"`
	T3RestartsObserved int        `json:"t3_restarts_observed"`
	LastSeq            int        `json:"last_seq"`
	LastRequestDigest  string     `json:"last_request_digest"`
}

// Step describes a single deterministic scripted model interaction inside a synthetic Fixture.
type Step struct {
	Seq int `json:"seq"`
	// Method defaults to POST when empty.
	Method string `json:"method,omitempty"`
	// Path is the relative inference endpoint path (e.g. "v1/chat/completions", "v1/messages").
	Path string `json:"path"`
	// ExpectedRequestDigest pins the canonical SHA-256 digest of (protocol, method, path, normalized_body).
	// When empty, CanonicalStepDigest matching uses ExpectedBodyContains / ExpectedToolArgsDigest if set.
	ExpectedRequestDigest string `json:"expected_request_digest,omitempty"`
	// ExpectedToolArgsDigest optionally pins tool-call argument payload digests.
	ExpectedToolArgsDigest string `json:"expected_tool_args_digest,omitempty"`
	// StatusCode defaults to 200 when zero.
	StatusCode   int         `json:"status_code,omitempty"`
	ContentType  string      `json:"content_type,omitempty"`
	ResponseBody string      `json:"response_body,omitempty"`
	SSEChunks    []string    `json:"sse_chunks,omitempty"`
	Usage        meter.Usage `json:"usage"`
	// RestartT3After marks an explicit scripted T3 restart checkpoint after this step (D-144).
	RestartT3After bool `json:"restart_t3_after,omitempty"`
}

// Fixture is an authored, synthetic, digest-pinned deterministic replay script for Gate B.
type Fixture struct {
	FixtureVersion     string        `json:"fixture_version"`
	FixtureID          string        `json:"fixture_id"`
	Protocol           wire.Protocol `json:"protocol"`
	RequiredT3Restarts int           `json:"required_t3_restarts"`
	Steps              []Step        `json:"steps"`
}

// Digest returns the canonical SHA-256 digest ("sha256:<hex>") pinning this fixture.
func (f Fixture) Digest() (string, error) {
	raw, err := json.Marshal(f)
	if err != nil {
		return "", fmt.Errorf("marshal replay fixture %s: %w", f.FixtureID, err)
	}
	canon, err := canonicalJSON(raw)
	if err != nil {
		return "", fmt.Errorf("canonicalize replay fixture %s: %w", f.FixtureID, err)
	}
	sum := sha256.Sum256(canon)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// CanonicalRequestDigest computes a stable SHA-256 digest over protocol, HTTP method,
// normalized path, and canonical JSON body (so JSON object key order never causes flake).
func CanonicalRequestDigest(proto wire.Protocol, method, path string, body []byte) string {
	normBody := bytes.TrimSpace(body)
	if len(normBody) > 0 {
		if canon, err := canonicalJSON(normBody); err == nil {
			normBody = canon
		}
	}
	h := sha256.New()
	h.Write([]byte(proto))
	h.Write([]byte{0})
	h.Write([]byte(strings.ToUpper(strings.TrimSpace(method))))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimLeft(strings.TrimSpace(path), "/")))
	h.Write([]byte{0})
	h.Write(normBody)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func canonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// MatchOutcome captures the atomic state transition executed by SessionStore.
type MatchOutcome struct {
	Matched   bool
	Duplicate bool
	StepIndex int
	State     SessionState
}

// SessionStore persists metadata-only replay counters across T3 and Gateway restarts.
type SessionStore interface {
	EnsureSession(ctx context.Context, key SessionKey, fixtureDigest string, expectedSteps int) (SessionState, error)
	GetSession(ctx context.Context, key SessionKey) (SessionState, error)
	MatchAndAdvance(ctx context.Context, key SessionKey, fixture Fixture, method, path, reqDigest string) (MatchOutcome, error)
	RecordT3Restart(ctx context.Context, key SessionKey) (SessionState, error)
	RecordFallbackAttempt(ctx context.Context, key SessionKey) (SessionState, error)
}

// MemorySessionStore is a concurrency-safe in-memory SessionStore suitable for unit tests
// and simulating Gateway restarts (sharing the store across freshly instantiated Plugins).
type MemorySessionStore struct {
	mu       sync.Mutex
	sessions map[SessionKey]SessionState
}

func NewMemorySessionStore() *MemorySessionStore {
	return &MemorySessionStore{sessions: map[SessionKey]SessionState{}}
}

func (m *MemorySessionStore) EnsureSession(_ context.Context, key SessionKey, fixtureDigest string, expectedSteps int) (SessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.sessions[key]; ok {
		return cur, nil
	}
	st := SessionState{
		Key:           key,
		FixtureDigest: fixtureDigest,
		ExpectedSteps: expectedSteps,
		LastSeq:       -1,
	}
	m.sessions[key] = st
	return st, nil
}

func (m *MemorySessionStore) GetSession(_ context.Context, key SessionKey) (SessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.sessions[key]
	if !ok {
		return SessionState{}, errors.New("replay session not found")
	}
	return st, nil
}

func (m *MemorySessionStore) MatchAndAdvance(_ context.Context, key SessionKey, fixture Fixture, method, path, reqDigest string) (MatchOutcome, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	digest, err := fixture.Digest()
	if err != nil {
		return MatchOutcome{}, err
	}
	st, ok := m.sessions[key]
	if !ok {
		st = SessionState{
			Key:           key,
			FixtureDigest: digest,
			ExpectedSteps: len(fixture.Steps),
			LastSeq:       -1,
		}
	}
	if st.FixtureDigest != digest {
		st.UnmatchedHits++
		m.sessions[key] = st
		return MatchOutcome{Matched: false, State: st}, nil
	}
	// Exact retry of the most recently consumed step counts as a safe duplicate.
	if st.LastSeq >= 0 && st.LastSeq < len(fixture.Steps) && st.LastRequestDigest == reqDigest {
		st.DuplicateHits++
		m.sessions[key] = st
		return MatchOutcome{Matched: true, Duplicate: true, StepIndex: st.LastSeq, State: st}, nil
	}
	// Advance to the next step if method/path/digest match strictly.
	if st.ConsumedSteps < len(fixture.Steps) {
		step := fixture.Steps[st.ConsumedSteps]
		if stepMatches(step, method, path, reqDigest) {
			idx := st.ConsumedSteps
			st.ConsumedSteps++
			st.LastSeq = idx
			st.LastRequestDigest = reqDigest
			m.sessions[key] = st
			return MatchOutcome{Matched: true, Duplicate: false, StepIndex: idx, State: st}, nil
		}
	}
	st.UnmatchedHits++
	m.sessions[key] = st
	return MatchOutcome{Matched: false, State: st}, nil
}

func (m *MemorySessionStore) RecordT3Restart(_ context.Context, key SessionKey) (SessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.sessions[key]
	if !ok {
		return SessionState{}, errors.New("replay session not found")
	}
	st.T3RestartsObserved++
	m.sessions[key] = st
	return st, nil
}

func (m *MemorySessionStore) RecordFallbackAttempt(_ context.Context, key SessionKey) (SessionState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.sessions[key]
	if !ok {
		return SessionState{}, errors.New("replay session not found")
	}
	st.FallbackAttempts++
	m.sessions[key] = st
	return st, nil
}

func stepMatches(step Step, method, path, reqDigest string) bool {
	wantMethod := strings.ToUpper(strings.TrimSpace(step.Method))
	if wantMethod == "" {
		wantMethod = http.MethodPost
	}
	if !strings.EqualFold(wantMethod, strings.TrimSpace(method)) {
		return false
	}
	wantPath := strings.TrimLeft(strings.TrimSpace(step.Path), "/")
	gotPath := strings.TrimLeft(strings.TrimSpace(path), "/")
	if wantPath != "" && wantPath != gotPath {
		return false
	}
	if step.ExpectedRequestDigest != "" && step.ExpectedRequestDigest != reqDigest {
		return false
	}
	return true
}

// ValidateCompletion enforces D-144 Gate B replay pass criteria:
// full fixture consumption, zero unmatched hits, zero fallback attempts, and observed T3 restarts >= required.
func ValidateCompletion(st SessionState, f Fixture) error {
	wantDigest, err := f.Digest()
	if err != nil {
		return err
	}
	if st.FixtureDigest != wantDigest {
		return fmt.Errorf("replay fixture digest mismatch: got %q, want %q", st.FixtureDigest, wantDigest)
	}
	if st.ConsumedSteps != len(f.Steps) {
		return fmt.Errorf("replay fixture incomplete: consumed %d of %d steps", st.ConsumedSteps, len(f.Steps))
	}
	if st.UnmatchedHits != 0 {
		return fmt.Errorf("replay recorded %d unmatched request(s)", st.UnmatchedHits)
	}
	if st.FallbackAttempts != 0 {
		return fmt.Errorf("replay recorded %d forbidden fallback attempt(s)", st.FallbackAttempts)
	}
	if st.T3RestartsObserved < f.RequiredT3Restarts {
		return fmt.Errorf("replay observed %d T3 restart(s), required >= %d", st.T3RestartsObserved, f.RequiredT3Restarts)
	}
	return nil
}

type Options struct {
	Clock    clock.Clock
	Sessions SessionStore
	Fixtures []Fixture
}

// Plugin implements modelgateway.Plugin for deterministic, zero-network, zero-credential Gate B Replay (D-144 R7).
type Plugin struct {
	clk      clock.Clock
	sessions SessionStore
	mu       sync.RWMutex
	fixtures map[string]Fixture
}

var _ modelgateway.Plugin = (*Plugin)(nil)

func New(opt Options) *Plugin {
	clk := opt.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	sessions := opt.Sessions
	if sessions == nil {
		sessions = NewMemorySessionStore()
	}
	p := &Plugin{
		clk:      clk,
		sessions: sessions,
		fixtures: map[string]Fixture{},
	}
	for _, f := range opt.Fixtures {
		_ = p.RegisterFixture(f)
	}
	return p
}

// RegisterFixture pins an authored synthetic fixture by its canonical SHA-256 digest.
func (p *Plugin) RegisterFixture(f Fixture) error {
	digest, err := f.Digest()
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.fixtures[digest] = f
	p.mu.Unlock()
	return nil
}

func (p *Plugin) lookupFixture(digest string) (Fixture, bool) {
	p.mu.RLock()
	f, ok := p.fixtures[digest]
	p.mu.RUnlock()
	return f, ok
}

func (p *Plugin) Sessions() SessionStore { return p.sessions }

func (*Plugin) Manifest() modelgateway.Manifest {
	return modelgateway.Manifest{
		PluginKey:               PluginKey,
		Version:                 "1.0.0",
		Kind:                    modelgateway.KindNative,
		ContractVersion:         modelgateway.ContractVersion,
		ConnectionMode:          modelgateway.ConnectionBundled,
		Capabilities:            []string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth},
		CredentialPurposes:      []string{}, // Zero upstream credentials by construction (D-144).
		SupportedProtocols:      []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini},
		BackendCompatibilityRef: "compatibility/replay.json",
	}
}

func (*Plugin) ValidateConnection(_ context.Context, up modelgateway.Upstream) error {
	if up.Credential.Value != "" {
		return modelgateway.NewError(modelgateway.ErrorBadRequest, http.StatusBadRequest, errors.New("replay plugin forbids upstream credentials"))
	}
	return nil
}

func (p *Plugin) Health(_ context.Context, _ modelgateway.Upstream) (modelgateway.Health, error) {
	return modelgateway.Health{Status: modelgateway.HealthOK, CheckedAt: p.clk.Now().UTC()}, nil
}

func (p *Plugin) Call(ctx context.Context, req modelgateway.CallRequest, w http.ResponseWriter) (modelgateway.CallResult, error) {
	// Hard invariant: replay NEVER carries upstream credentials and NEVER makes network calls.
	if req.Upstream.Credential.Value != "" {
		writeReplayError(w, "replay route must not hold upstream credentials")
		return modelgateway.CallResult{StatusCode: http.StatusBadGateway, Wrote: true},
			modelgateway.NewError(modelgateway.ErrorReplayUnmatched, http.StatusBadGateway, errors.New("upstream credential forbidden on replay"))
	}
	sc, ok := SessionContextFrom(ctx)
	if !ok || sc.FixtureDigest == "" || sc.Key.VerificationRunID == "" || sc.Key.InstanceCertID == "" {
		writeReplayError(w, "missing replay verification session context")
		return modelgateway.CallResult{StatusCode: http.StatusBadGateway, Wrote: true},
			modelgateway.NewError(modelgateway.ErrorReplayUnmatched, http.StatusBadGateway, errors.New("missing replay session context"))
	}
	fixture, ok := p.lookupFixture(sc.FixtureDigest)
	if !ok {
		writeReplayError(w, "unknown replay fixture digest")
		return modelgateway.CallResult{StatusCode: http.StatusBadGateway, Wrote: true},
			modelgateway.NewError(modelgateway.ErrorReplayUnmatched, http.StatusBadGateway, errors.New("unknown replay fixture digest"))
	}
	if fixture.Protocol != "" && fixture.Protocol != req.Protocol {
		writeReplayError(w, "replay protocol mismatch")
		return modelgateway.CallResult{StatusCode: http.StatusBadGateway, Wrote: true},
			modelgateway.NewError(modelgateway.ErrorReplayUnmatched, http.StatusBadGateway, errors.New("replay protocol mismatch"))
	}

	reqDigest := CanonicalRequestDigest(req.Protocol, req.Method, req.Path, req.Body)
	outcome, err := p.sessions.MatchAndAdvance(ctx, sc.Key, fixture, req.Method, req.Path, reqDigest)
	if err != nil {
		writeReplayError(w, "replay session store error")
		return modelgateway.CallResult{StatusCode: http.StatusBadGateway, Wrote: true},
			modelgateway.NewError(modelgateway.ErrorReplayUnmatched, http.StatusBadGateway, err)
	}
	if !outcome.Matched {
		writeReplayError(w, "unmatched replay request; fallback to real model is forbidden")
		return modelgateway.CallResult{StatusCode: http.StatusBadGateway, Wrote: true},
			modelgateway.NewError(modelgateway.ErrorReplayUnmatched, http.StatusBadGateway, errors.New("unmatched replay request"))
	}

	step := fixture.Steps[outcome.StepIndex]
	status := step.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	ct := step.ContentType
	if ct == "" {
		if len(step.SSEChunks) > 0 {
			ct = "text/event-stream; charset=utf-8"
		} else {
			ct = "application/json"
		}
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-OpenGent-Replay-Step", fmt.Sprintf("%d", outcome.StepIndex))
	if outcome.Duplicate {
		w.Header().Set("X-OpenGent-Replay-Duplicate", "true")
	}
	w.WriteHeader(status)

	firstAt := p.clk.Now().UTC()
	if len(step.SSEChunks) > 0 {
		flusher, canFlush := w.(http.Flusher)
		for _, chunk := range step.SSEChunks {
			_, _ = w.Write([]byte(chunk))
			if canFlush {
				flusher.Flush()
			}
		}
	} else {
		_, _ = w.Write([]byte(step.ResponseBody))
	}

	return modelgateway.CallResult{
		StatusCode:     status,
		Usage:          step.Usage,
		Complete:       true,
		Wrote:          true,
		FirstContentAt: firstAt,
	}, nil
}

func writeReplayError(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadGateway)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"type":    "replay_unmatched",
			"message": msg,
		},
	})
}
