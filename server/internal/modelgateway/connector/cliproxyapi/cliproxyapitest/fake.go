package cliproxyapitest

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/opengent7/opengent/server/internal/modelgateway/connector/conntest"
)

//go:embed testdata/*.sse
var fixtures embed.FS

type Failure struct {
	Status               int
	Body                 string
	RetryAfter           string
	CutAfterFirstEvent   bool
	DropAfterFirstEvent  bool
	EndWithoutTerminal   bool
	StallAfterFirstEvent bool
	StallBeforeHeaders   bool
}

func InvalidKey() Failure {
	return Failure{Status: http.StatusUnauthorized, Body: `{"error":"Invalid API key"}`}
}

func RateLimited(retryAfter string) Failure {
	return Failure{
		Status: http.StatusTooManyRequests, RetryAfter: retryAfter,
		Body: `{"type":"error","error":{"type":"rate_limit_error","message":"SECRET_UPSTREAM_ERROR quota of SECRET_ACCOUNT"}}`,
	}
}

func UpstreamAuthRequired() Failure {
	return Failure{
		Status: http.StatusUnauthorized,
		Body: `{"error":{"message":"SECRET_UPSTREAM_ERROR refresh token of SECRET_ACCOUNT revoked","type":"authentication_error",` +
			`"code":"upstream_authentication_required","retryable":false}}`,
	}
}

func NoAuthAvailable() Failure {
	return Failure{
		Status: http.StatusInternalServerError,
		Body: `{"error":{"message":"auth_not_found: no auth available (providers=claude, model=SECRET_MODEL; last upstream error: SECRET_UPSTREAM_ERROR)",` +
			`"type":"server_error","code":"internal_server_error"}}`,
	}
}

type Request = conntest.Request

type Options struct {
	InferenceKeys            []string
	ManagementKey            string
	ManagementKeyHash        string
	RemoteManagementDisabled bool
	Credentials              []Credential
	Version                  string
	Models                   []string
	Addr                     string
	ReloadDelay              time.Duration
}

type Credential struct {
	ID, Name, Provider, Label, Status string
	Disabled, Unavailable             bool
	AccountType, Account              string
	Success, Failed                   int64
	QuotaSignals                      map[string]string
	ModelQuotas                       map[string]map[string]string
	NextRetry                         time.Time
	LastRefresh                       time.Time
}

const (
	MaxManagementFailures = 5
	BanDuration           = 30 * time.Minute
)

type Server struct {
	conntest.Server[Failure]
	opt            Options
	mu             sync.Mutex
	failures       int
	bannedUntil    time.Time
	bans           int
	keys, active   []string
	rev            int
	activeAt       time.Time
	pending        []string
	conflictWrites int
	failWrite      int
}

func New(t testing.TB, opt Options) *Server {
	t.Helper()
	s := &Server{
		opt:    opt,
		keys:   slices.Clone(opt.InferenceKeys),
		active: slices.Clone(opt.InferenceKeys),
	}
	s.Server = conntest.NewServer[Failure](t, opt.Addr, http.HandlerFunc(s.serve))
	return s
}

func (s *Server) ConflictWrites(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conflictWrites = n
}

func (s *Server) FailConfigWrite(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failWrite = status
}

func (s *Server) APIKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.keys)
}

func (s *Server) SetAPIKeys(keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys, s.active, s.pending = slices.Clone(keys), slices.Clone(keys), nil
	s.rev++
}

func (s *Server) activeKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && !time.Now().Before(s.activeAt) {
		s.active, s.pending = s.pending, nil
	}
	return s.active
}

func (s *Server) etagLocked() string {
	sum := sha256.Sum256([]byte(strings.Join(s.keys, "\n") + "#" + strconv.Itoa(s.rev)))
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (s *Server) apiKeys(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodGet {
		w.Header().Set("ETag", s.etagLocked())
		conntest.WriteJSONValue(w, http.StatusOK, s.keys)
		return
	}
	if s.conflictWrites > 0 {
		s.conflictWrites--
		s.rev++
	}
	if st := s.failWrite; st != 0 {
		s.failWrite = 0
		conntest.WriteJSON(w, st, `{"error":"write_failed","message":"SECRET_WRITE_ERROR"}`)
		return
	}
	if v := r.Header.Values("If-Match"); len(v) > 0 && strings.TrimSpace(strings.Join(v, ",")) != s.etagLocked() {
		w.Header().Set("ETag", s.etagLocked())
		conntest.WriteJSON(w, http.StatusPreconditionFailed, `{"error":"precondition_failed"}`)
		return
	}
	var keys []string
	if err := json.NewDecoder(r.Body).Decode(&keys); err != nil {
		conntest.WriteJSON(w, http.StatusBadRequest, `{"error":"invalid_body"}`)
		return
	}
	s.keys, s.pending, s.activeAt = keys, slices.Clone(keys), time.Now().Add(s.opt.ReloadDelay)
	if s.pending == nil {
		s.pending = []string{}
	}
	s.rev++
	w.Header().Set("ETag", s.etagLocked())
	conntest.WriteJSON(w, http.StatusOK, `{"status":"ok","config-version":8}`)
}

func (s *Server) Bans() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bans
}

func (s *Server) ManagementRequests() []Request {
	return s.FilterRequests(func(r Request) bool {
		return strings.HasPrefix(r.Path, "/v8/management") || strings.HasPrefix(r.Path, "/v0/management")
	})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	rec, _ := s.Record(r)
	path := r.URL.Path
	switch {
	case path == "/healthz":
		conntest.WriteJSON(w, http.StatusOK, `{"status":"ok"}`)
		return
	case strings.HasPrefix(path, "/v8/management") || strings.HasPrefix(path, "/v0/management"):
		s.management(w, r)
		return
	case !strings.HasPrefix(path, "/v1/") && !strings.HasPrefix(path, "/v1beta/"):
		http.NotFound(w, r)
		return
	}
	if code, body := s.authenticate(r); code != 0 {
		conntest.WriteJSON(w, code, body)
		return
	}
	switch {
	case r.Method == http.MethodGet && path == "/v1/models":
		s.models(w)
	case r.Method == http.MethodGet && path == "/v1beta/models":
		s.geminiModels(w)
	case r.Method == http.MethodPost && conntest.ProtocolName(path) != "":
		s.infer(w, r, path, rec.Model, rec.Stream)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) authenticate(r *http.Request) (int, string) {
	auth := conntest.BearerToken(r)
	if auth == "" {
		auth = r.Header.Get("Authorization")
	}
	q := r.URL.Query()
	cands := []string{auth, r.Header.Get("X-Goog-Api-Key"), r.Header.Get("X-Api-Key"), q.Get("key"), q.Get("auth_token")}
	sent := false
	for _, c := range cands {
		if c == "" {
			continue
		}
		sent = true
		if slices.Contains(s.activeKeys(), c) {
			return 0, ""
		}
	}
	if !sent {
		return http.StatusUnauthorized, `{"error":"Missing API key"}`
	}
	return http.StatusUnauthorized, `{"error":"Invalid API key"}`
}

func (s *Server) management(w http.ResponseWriter, r *http.Request) {
	if s.opt.ManagementKey == "" && s.opt.ManagementKeyHash == "" {
		http.NotFound(w, r)
		return
	}
	version := s.opt.Version
	if version == "" {
		version = "v8.0.36"
	}
	w.Header().Set("X-CPA-VERSION", version)
	if status, msg := s.authenticateManagement(r); status != 0 {
		conntest.WriteJSONValue(w, status, map[string]string{"error": msg})
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v8/management/credentials" {
		s.credentials(w, r)
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodPut) && r.URL.Path == "/v8/management/config/access/api-keys" {
		s.apiKeys(w, r)
		return
	}
	conntest.WriteJSON(w, http.StatusOK, `{"SECRET_CONFIG":"api-keys: [SECRET_CLIENT_KEY]"}`)
}

func (s *Server) authenticateManagement(r *http.Request) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.bannedUntil.IsZero() {
		if now.Before(s.bannedUntil) {
			return http.StatusForbidden, "IP banned due to too many failed attempts. Try again in 30m0s"
		}
		s.bannedUntil, s.failures = time.Time{}, 0
	}
	if s.opt.RemoteManagementDisabled {
		return http.StatusForbidden, "remote management disabled"
	}
	provided := conntest.BearerToken(r)
	if provided == "" {
		provided = r.Header.Get("Authorization")
	}
	if provided == "" {
		provided = r.Header.Get("X-Management-Key")
	}
	fail := func(msg string) (int, string) {
		s.failures++
		if s.failures >= MaxManagementFailures {
			s.bannedUntil, s.failures = now.Add(BanDuration), 0
			s.bans++
		}
		return http.StatusUnauthorized, msg
	}
	switch {
	case provided == "":
		return fail("missing management key")
	case s.opt.ManagementKey != "" && provided == s.opt.ManagementKey:
	case s.opt.ManagementKeyHash != "" && bcrypt.CompareHashAndPassword([]byte(s.opt.ManagementKeyHash), []byte(provided)) == nil:
	default:
		return fail("invalid management key")
	}
	s.failures = 0
	return 0, ""
}

func (s *Server) credentials(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	paged := page > 0 || size > 0
	page, size = max(page, 1), max(size, 0)
	if size == 0 {
		size = 50
	}
	all := s.opt.Credentials
	from, to := 0, len(all)
	if paged {
		from, to = conntest.PageBounds(page, size, len(all))
	}
	files := []map[string]any{}
	for i, c := range all[from:to] {
		e := map[string]any{
			"id": c.ID, "auth_index": from + i, "name": c.Name, "type": c.Provider, "provider": c.Provider, "label": c.Label,
			"status": c.Status, "status_message": "SECRET_STATUS_MESSAGE refresh token revoked", "disabled": c.Disabled,
			"unavailable": c.Unavailable, "runtime_only": false, "source": "file", "size": 1024, "success": c.Success, "failed": c.Failed,
			"recent_requests": []any{}, "path": "/root/.cli-proxy-api/SECRET_PATH-" + c.Name, "project_id": "SECRET_PROJECT",
			"note": "SECRET_NOTE", "priority": 1, "email": "SECRET_EMAIL@example.com",
			"id_token": map[string]any{"chatgpt_account_id": "SECRET_CLAIM_ACCOUNT", "plan_type": "SECRET_CLAIM_PLAN"},
			"quota":    map[string]any{"observed_at": time.Now().UTC(), "signals": c.QuotaSignals},
		}
		if c.AccountType != "" {
			e["account_type"], e["account"] = c.AccountType, c.Account
		}
		if len(c.ModelQuotas) > 0 {
			mq := map[string]any{}
			for m, sig := range c.ModelQuotas {
				mq[m] = map[string]any{"observed_at": time.Now().UTC(), "signals": sig}
			}
			e["model_quotas"] = mq
		}
		if !c.NextRetry.IsZero() {
			e["next_retry_after"] = c.NextRetry
		}
		if !c.LastRefresh.IsZero() {
			e["last_refresh"] = c.LastRefresh
		}
		files = append(files, e)
	}
	out := map[string]any{"observed_at": time.Now().UTC(), "files": files}
	if paged {
		out["total"], out["page"], out["page_size"], out["has_more"] = len(all), page, size, to < len(all)
	}
	conntest.WriteJSONValue(w, http.StatusOK, out)
}

func HashKey(t testing.TB, key string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(key), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func (s *Server) models(w http.ResponseWriter) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
	}
	data := make([]model, 0, len(s.opt.Models))
	for _, m := range s.opt.Models {
		data = append(data, model{ID: m, Object: "model", OwnedBy: "cliproxyapi"})
	}
	conntest.WriteJSONValue(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (s *Server) geminiModels(w http.ResponseWriter) {
	type model struct {
		Name                       string   `json:"name"`
		DisplayName                string   `json:"displayName"`
		SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
	}
	models := make([]model, 0, len(s.opt.Models))
	for _, m := range s.opt.Models {
		models = append(models, model{Name: "models/" + m, DisplayName: m, SupportedGenerationMethods: []string{"generateContent"}})
	}
	conntest.WriteJSONValue(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) infer(w http.ResponseWriter, r *http.Request, path, model string, stream bool) {
	if len(s.opt.Models) > 0 && !slices.Contains(s.opt.Models, model) {
		conntest.WriteJSON(w, http.StatusNotFound, `{"error":{"message":"unknown provider for model SECRET_MODEL","type":"invalid_request_error","code":"model_not_found"}}`)
		return
	}
	f, failing := s.Failure(model)
	name := conntest.ProtocolName(path)
	conntest.ServeInference(w, r, fixtures, name, "CPAFAKE", model, 11, stream, failing, conntest.StreamFailure{
		Status: f.Status, Body: f.Body, RetryAfter: f.RetryAfter, StreamError: streamError[name],
		CutAfterFirstEvent: f.CutAfterFirstEvent, DropAfterFirstEvent: f.DropAfterFirstEvent,
		EndWithoutTerminal: f.EndWithoutTerminal, StallAfterFirstEvent: f.StallAfterFirstEvent,
		StallBeforeHeaders: f.StallBeforeHeaders,
	})
}

var streamError = map[string]string{
	"messages":  "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"SECRET_UPSTREAM_ERROR upstream stream closed before message_stop\"}}\n\n",
	"chat":      "data: {\"error\":{\"message\":\"SECRET_UPSTREAM_ERROR stream closed\",\"type\":\"server_error\",\"code\":\"internal_server_error\"}}\n\n",
	"responses": "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"SECRET_UPSTREAM_ERROR stream closed\",\"sequence_number\":1}\n\n",
	"gemini":    "data: {\"error\":{\"code\":500,\"status\":\"INTERNAL\",\"message\":\"SECRET_UPSTREAM_ERROR stream closed\"}}\n\n",
}
