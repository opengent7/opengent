// Package realupstreamtest 是三个外部 connector 的真实上游推理验收（plan-model-gateway-plugins §10“三个外部插件兼容性”）
// 的共用部分：读取真实模型供应商（只从 0600 文件读取，Key 只在内存中），按“模型家族 × 客户端协议 × 流式 × 协议转换位置”
// 经 connector 调用真实后端，断言 200、回答非空、用量完整，并核对 connector 日志与调用结果（即账本的来源）中没有正文标记与 Key。
//
// 协议转换位置与 Host 的 candidateProtocol 一致：conversion=backend 时上游协议就是客户端协议（三个 connector 都声明三种协议），
// 由后端转换；conversion=opengent 时上游协议是成员登记的协议，客户端协议不同时由 modelgateway/translate 转换。
//
// 只用于默认跳过的集成测试；所有输出都经 Redact，不写出任何 Key。
package realupstreamtest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// EnvProviders 是真实模型供应商文件的路径（JSON 数组 {type, name, base_url, api_key, models}，权限必须是 0600）。
const EnvProviders = "OPENGENT_REAL_UPSTREAM_PROVIDERS"

// 正文标记：系统提示、用户提示与要求模型回答的词。它们不能出现在 OpenGent 的日志与调用结果中。
const (
	// MarkerSystem 用于检测系统提示是否泄漏到日志与调用结果。
	MarkerSystem = "OGREALSYSMARK"
	// MarkerPrompt 用于检测用户提示是否泄漏到日志与调用结果。
	MarkerPrompt = "OGREALPROMPTMARK"
	// MarkerAnswer 用于检测模型回答是否泄漏到日志与调用结果。
	MarkerAnswer = "OGREALANSWERZEBRA"
)

// Markers 是全部正文标记。
var Markers = []string{MarkerSystem, MarkerPrompt, MarkerAnswer}

// Provider 是一个真实模型供应商（type 为 openai 或 anthropic）。
type Provider struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	BaseURL string   `json:"base_url"`
	APIKey  string   `json:"api_key"`
	Models  []string `json:"models"`
}

// Providers 读取 EnvProviders 指向的文件；没有设置时跳过测试。Key 加入 Redact 的替换表。
func Providers(t *testing.T) []Provider {
	t.Helper()
	p := os.Getenv(EnvProviders)
	if p == "" {
		t.Skip(EnvProviders + " is not set (real upstream inference)")
	}
	st, err := os.Stat(p) //nolint:gosec // test-only path from the operator's environment
	if err != nil {
		t.Fatalf("providers file: %v", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("providers file must not be readable by group or others (mode %v)", st.Mode().Perm())
	}
	raw, err := os.ReadFile(p) //nolint:gosec // test-only path from the operator's environment
	if err != nil {
		t.Fatalf("providers file: %v", err)
	}
	var out []Provider
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal("providers file is not a JSON array of providers")
	}
	for _, v := range out {
		AddSecret(v.APIKey)
	}
	return out
}

// Of returns the first provider of type typ (openai / anthropic), or skips.
func Of(t *testing.T, ps []Provider, typ string) Provider {
	t.Helper()
	for _, p := range ps {
		if p.Type == typ && p.BaseURL != "" && p.APIKey != "" && len(p.Models) > 0 {
			return p
		}
	}
	t.Skipf("no %s provider in the providers file", typ)
	return Provider{}
}

// SecretFile reads a secret (a backend inference key) from a file the operator wrote with mode 0600.
func SecretFile(t *testing.T, env string) string {
	t.Helper()
	p := os.Getenv(env)
	if p == "" {
		t.Skipf("%s is not set (real upstream inference)", env)
	}
	raw, err := os.ReadFile(p) //nolint:gosec // test-only path from the operator's environment
	if err != nil {
		t.Fatalf("%s: %v", env, err)
	}
	s := strings.TrimSpace(string(raw))
	AddSecret(s)
	return s
}

var (
	secretsMu sync.Mutex
	secrets   []string
)

// AddSecret adds a value Redact replaces (keys created during a test, such as a backend's inference token).
func AddSecret(s string) {
	if len(s) < 8 {
		return
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	if !slices.Contains(secrets, s) {
		secrets = append(secrets, s)
	}
}

// Redact replaces every known secret, and the last 8 characters of each (vendors echo masked keys), in s.
func Redact(s string) string {
	secretsMu.Lock()
	defer secretsMu.Unlock()
	for _, k := range secrets {
		s = strings.ReplaceAll(s, k, "<redacted>")
		s = strings.ReplaceAll(s, k[len(k)-8:], "<redacted>")
	}
	return s
}

// LeaksSecret reports whether s holds a known secret.
func LeaksSecret(s string) bool { return Redact(s) != s }

// Logs is a concurrency-safe buffer for the connector's slog output.
type Logs struct {
	mu  sync.Mutex
	buf strings.Builder
}

// Write appends a log record while serializing concurrent logger writes.
func (l *Logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// String returns the accumulated log text for leak assertions, synchronized with writes.
func (l *Logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Logger returns a Debug-level JSON logger writing to l (the connector's Options.Logger).
func (l *Logs) Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// Family is a backend model that reaches one real provider.
type Family struct {
	// Name labels the family in the results (anthropic / openai).
	Name string
	// Model is the backend's model name (the route member's backend model).
	Model string
	// Member is the protocol the route member registers (the upstream protocol under conversion=opengent).
	Member wire.Protocol
	// Key is the backend inference key this family is reached with (a Sub2API key belongs to one group).
	Key string
}

// ErrorCase is a deliberate error: the call must fail before the first byte with one of Want.
type ErrorCase struct {
	Name   string
	Family Family
	Model  string
	Want   []modelgateway.ErrorClass
}

// Matrix is one backend's real-upstream run.
type Matrix struct {
	Backend  string
	Plugin   modelgateway.Plugin
	BaseURL  *url.URL
	Logs     *Logs
	Families []Family
	Errors   []ErrorCase
	// Known are cells with a known backend defect ("<family>/client=<p>/stream=<b>/conversion=<c>" → why): the cell
	// must end the way OpenGent handles that defect — a stream cut short (upstream_stream, usage not complete) —
	// and is reported as KNOWN; if it passes instead, it is reported as PASS with a note to update the record.
	Known map[string]string
	// Timeout of one call; 0 is 3 minutes.
	Timeout time.Duration
}

// Conversion locations (domain.GatewayConversion*).
const (
	// ConversionOpenGent selects protocol conversion inside the OpenGent gateway.
	ConversionOpenGent = "opengent"
	// ConversionBackend delegates protocol conversion to the external backend.
	ConversionBackend = "backend"
)

// Run runs the matrix: every family × client protocol × stream × conversion, then the error cases, then the
// leak checks over the connector's logs. It logs one result line per cell (PASS / KNOWN / FAIL) and returns the lines.
func Run(t *testing.T, m Matrix) []string {
	t.Helper()
	timeout := m.Timeout
	if timeout == 0 {
		timeout = 3 * time.Minute
	}
	var rows []string
	results := []any{}
	for _, f := range m.Families {
		for _, client := range []wire.Protocol{wire.Chat, wire.Responses, wire.Anthropic} {
			for _, stream := range []bool{false, true} {
				for _, conv := range []string{ConversionOpenGent, ConversionBackend} {
					up := f.Member
					if conv == ConversionBackend {
						up = client
					}
					cell := fmt.Sprintf("%s/client=%s/stream=%v/conversion=%s", f.Name, client, stream, conv)
					name := m.Backend + "/" + cell
					known, isKnown := m.Known[cell]
					t.Run(name, func(t *testing.T) {
						ctx, cancel := context.WithTimeout(context.Background(), timeout)
						defer cancel()
						w, res, err := call(ctx, m, f, f.Model, client, up, stream)
						results = append(results, res, fmt.Sprint(err))
						answer, perr := Answer(client, stream, w.Body.String())
						verdict := "PASS"
						var why []string
						switch {
						case err != nil:
							why = append(why, "error "+string(modelgateway.Classify(err))+": "+Redact(err.Error()))
						case res.StatusCode != http.StatusOK:
							why = append(why, fmt.Sprintf("status %d", res.StatusCode))
						}
						if perr != nil {
							why = append(why, "reply: "+perr.Error())
						} else if strings.TrimSpace(answer) == "" {
							why = append(why, "empty answer")
						}
						if !res.Complete {
							why = append(why, "usage not complete")
						}
						if res.Usage.Input <= 0 || res.Usage.Output <= 0 {
							why = append(why, fmt.Sprintf("usage input=%d output=%d", res.Usage.Input, res.Usage.Output))
						}
						if s := fmt.Sprintf("%+v", res); containsAny(s, Markers) || LeaksSecret(s) {
							why = append(why, "call result holds content or a key")
						}
						switch {
						case isKnown && len(why) == 0:
							t.Logf("%s: the known backend defect did not show (%s); update the compatibility record", name, known)
						case isKnown && modelgateway.Classify(err) == modelgateway.ErrorUpstreamStream && res.Wrote && !res.Complete:
							verdict, why = "KNOWN", nil
							t.Logf("%s: known backend defect (%s), handled as a stream cut short", name, known)
						}
						if len(why) > 0 {
							verdict = "FAIL"
							t.Errorf("%s: %s\nreply (redacted, tail): %s", name, strings.Join(why, "; "), tail(Redact(w.Body.String()), 600))
						}
						row := fmt.Sprintf("RESULT %s %s upstream=%s status=%d usage{in=%d out=%d reasoning=%d cache_read=%d served=%q stop=%q} complete=%v trace=%v answer=%q",
							verdict, name, up, res.StatusCode, res.Usage.Input, res.Usage.Output, res.Usage.Reasoning, res.Usage.CacheRead,
							res.Usage.Served, res.Usage.Stop, res.Complete, res.BackendTraceID != "", tail(Redact(strings.TrimSpace(answer)), 40))
						t.Log(row)
						rows = append(rows, row)
					})
				}
			}
		}
	}
	for _, e := range m.Errors {
		for _, stream := range []bool{false, true} {
			client := e.Family.Member
			name := fmt.Sprintf("%s/error/%s/%s/client=%s/stream=%v", m.Backend, e.Family.Name, e.Name, client, stream)
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				w, res, err := call(ctx, m, e.Family, e.Model, client, client, stream)
				results = append(results, res, fmt.Sprint(err))
				class := modelgateway.Classify(err)
				status := res.StatusCode
				var me *modelgateway.Error
				if errors.As(err, &me) {
					status = me.StatusCode
				}
				verdict := "PASS"
				if err == nil || res.Wrote || !slices.Contains(e.Want, class) || containsAny(err.Error(), Markers) || LeaksSecret(err.Error()) {
					verdict = "FAIL"
					t.Errorf("%s: class %s (want %v) status %d wrote %v err %s\nreply: %s", name, class, e.Want, status, res.Wrote,
						Redact(fmt.Sprint(err)), tail(Redact(w.Body.String()), 300))
				}
				row := fmt.Sprintf("RESULT %s %s backend_status=%d class=%s retryable=%v wrote=%v", verdict, name, status, class, class.Retryable(), res.Wrote)
				t.Log(row)
				rows = append(rows, row)
			})
		}
	}
	logs := m.Logs.String()
	if containsAny(logs, Markers) || LeaksSecret(logs) {
		t.Errorf("content or a key reached the connector's logs:\n%s", Redact(logs))
	}
	if s := fmt.Sprintf("%+v", results); containsAny(s, Markers) || LeaksSecret(s) {
		t.Error("content or a key reached a call result or an error")
	}
	t.Logf("connector log lines %d, content markers in logs/results: none", strings.Count(logs, "\n"))
	return rows
}

func call(ctx context.Context, m Matrix, f Family, model string, client, up wire.Protocol, stream bool) (*httptest.ResponseRecorder, modelgateway.CallResult, error) {
	b := Body(client, stream)
	meta, _ := meter.ReadRequestMeta(b)
	w := httptest.NewRecorder()
	res, err := m.Plugin.Call(ctx, modelgateway.CallRequest{
		Upstream: modelgateway.Upstream{BaseURL: m.BaseURL, Protocol: up, Model: model, Credential: modelgateway.Credential{Value: f.Key}},
		Protocol: client, Method: http.MethodPost, Path: Path(client), Body: b, Meta: meta,
		RequestID: "lrq_REALUPSTREAM", AttemptID: "lat_REALUPSTREAM",
	}, w)
	return w, res, err
}

// Path is the client protocol's inference path.
func Path(p wire.Protocol) string {
	return map[wire.Protocol]string{wire.Anthropic: "v1/messages", wire.Chat: "v1/chat/completions", wire.Responses: "v1/responses"}[p]
}

const instruction = "Reply with exactly one word: " + MarkerAnswer + ". " + MarkerPrompt

// Body is a small request of protocol p carrying the content markers. The output budget leaves room for
// models that think before they answer.
func Body(p wire.Protocol, stream bool) []byte {
	var v map[string]any
	switch p {
	case wire.Anthropic:
		v = map[string]any{
			"model": "slug", "max_tokens": 1024, "system": "You are a test. " + MarkerSystem,
			"messages": []any{map[string]any{"role": "user", "content": instruction}},
		}
	case wire.Chat:
		v = map[string]any{"model": "slug", "max_tokens": 1024, "messages": []any{
			map[string]any{"role": "system", "content": "You are a test. " + MarkerSystem},
			map[string]any{"role": "user", "content": instruction},
		}}
	default:
		v = map[string]any{"model": "slug", "max_output_tokens": 1024, "instructions": "You are a test. " + MarkerSystem, "input": instruction}
	}
	if stream {
		v["stream"] = true
	}
	b, _ := json.Marshal(v)
	return b
}

// Answer extracts the answer text from a reply of the client's protocol (streaming or not).
func Answer(p wire.Protocol, stream bool, body string) (string, error) {
	if !stream {
		var v struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Output []struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			return "", errors.New("not a JSON reply")
		}
		var sb strings.Builder
		switch p {
		case wire.Anthropic:
			for _, c := range v.Content {
				if c.Type == "text" {
					sb.WriteString(c.Text)
				}
			}
		case wire.Chat:
			for _, c := range v.Choices {
				sb.WriteString(c.Message.Content)
			}
		default:
			for _, o := range v.Output {
				for _, c := range o.Content {
					if c.Type == "output_text" {
						sb.WriteString(c.Text)
					}
				}
			}
		}
		return sb.String(), nil
	}
	var sb strings.Builder
	ended := false
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			ended = true
			continue
		}
		var ev struct {
			Type    string          `json:"type"`
			Delta   json.RawMessage `json:"delta"`
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		switch p {
		case wire.Anthropic:
			var d struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if ev.Type == "content_block_delta" && json.Unmarshal(ev.Delta, &d) == nil && d.Type == "text_delta" {
				sb.WriteString(d.Text)
			}
			ended = ended || ev.Type == "message_stop"
		case wire.Chat:
			for _, c := range ev.Choices {
				sb.WriteString(c.Delta.Content)
			}
		default:
			var d string
			if ev.Type == "response.output_text.delta" && json.Unmarshal(ev.Delta, &d) == nil {
				sb.WriteString(d)
			}
			ended = ended || ev.Type == "response.completed"
		}
	}
	if err := sc.Err(); err != nil {
		return sb.String(), fmt.Errorf("scan reply stream: %w", err)
	}
	if !ended {
		return sb.String(), errors.New("stream has no terminal event")
	}
	return sb.String(), nil
}

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
