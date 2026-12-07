package litellmtest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"github.com/opengent7/opengent/server/internal/modelgateway/connector/litellm"
)

type Server struct {
	*httptest.Server
	mu         sync.Mutex
	apiKey     string
	version    string
	traceID    string
	models     []string
	keyInfo    any
	modelInfo  any
	calls      []Call
	failStatus map[string]int
}

type Call struct {
	Method string
	Path   string
}

func New(apiKey string) *Server {
	s := &Server{
		apiKey:     apiKey,
		version:    litellm.BackendVersion,
		traceID:    "litellm-call-001",
		models:     []string{"gpt-4o", "claude-sonnet-4-5"},
		failStatus: map[string]int{},
		keyInfo: map[string]any{
			"key": "sk-litellm-secret-should-not-leak",
			"info": map[string]any{
				"spend":           12.5,
				"max_budget":      100.0,
				"budget_duration": "30d",
				"budget_reset_at": "2026-12-31T00:00:00Z",
				"expires":         "2027-01-15T00:00:00Z",
				"blocked":         false,
				"user_id":         "usr_internal_secret",
				"metadata":        map[string]any{"secret_note": "must-drop"},
			},
		},
		modelInfo: map[string]any{
			"data": []map[string]any{
				{
					"model_name": "gpt-4o",
					"litellm_params": map[string]any{
						"api_base": "https://internal-upstream.example/v1",
						"api_key":  "sk-upstream-secret-must-drop",
					},
					"model_info": map[string]any{
						"input_cost_per_token":            0.0000025,
						"output_cost_per_token":           0.00001,
						"cache_read_input_token_cost":     0.00000125,
						"cache_creation_input_token_cost": 0.000003125,
					},
				},
				{
					"model_name": "claude-sonnet-4-5",
					"model_info": map[string]any{
						"input_cost_per_token":  0.000003,
						"output_cost_per_token": 0.000015,
					},
				},
			},
		},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

func (s *Server) SetVersion(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = v
}

func (s *Server) SetKeyInfo(v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keyInfo = v
}

func (s *Server) SetModelInfo(v any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modelInfo = v
}

func (s *Server) SetFailStatus(path string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == 0 {
		delete(s.failStatus, path)
		return
	}
	s.failStatus[path] = status
}

func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Call, len(s.calls))
	copy(out, s.calls)
	return out
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.calls = append(s.calls, Call{Method: r.Method, Path: r.URL.Path})
	apiKey := s.apiKey
	version := s.version
	traceID := s.traceID
	models := append([]string(nil), s.models...)
	keyInfo := s.keyInfo
	modelInfo := s.modelInfo
	failCode := s.failStatus[r.URL.Path]
	s.mu.Unlock()

	if version != "" {
		w.Header().Set(litellm.VersionHeader, version)
	}
	if r.Header.Get("Authorization") != "Bearer "+apiKey {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Authentication Error, invalid key","type":"auth_error"}}`))
		return
	}
	if failCode != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(failCode)
		_, _ = w.Write([]byte(`{"error":{"message":"injected error secret detail","type":"server_error"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		items := make([]map[string]any, 0, len(models))
		for _, m := range models {
			items = append(items, map[string]any{"id": m, "object": "model"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": items})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		w.Header().Set("X-LiteLLM-Call-Id", traceID)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-litellm-1",
			"model": "gpt-4o",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/responses":
		w.Header().Set("X-LiteLLM-Call-Id", traceID)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "resp_litellm_1",
			"model":  "gpt-4o",
			"status": "completed",
			"output": []map[string]any{{
				"type":    "message",
				"role":    "assistant",
				"content": []map[string]any{{"type": "output_text", "text": "ok"}},
			}},
			"usage": map[string]any{"input_tokens": 8, "output_tokens": 4, "total_tokens": 12},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		w.Header().Set("X-LiteLLM-Call-Id", traceID)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_litellm_1",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-sonnet-4-5",
			"content":     []map[string]any{{"type": "text", "text": "ok"}},
			"stop_reason": "end_turn",
			"usage":       map[string]any{"input_tokens": 12, "output_tokens": 6},
		})
	case r.Method == http.MethodGet && r.URL.Path == litellm.KeyInfoPath:
		_ = json.NewEncoder(w).Encode(keyInfo)
	case r.Method == http.MethodGet && r.URL.Path == litellm.ModelInfoPath:
		_ = json.NewEncoder(w).Encode(modelInfo)
	default:
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
}
