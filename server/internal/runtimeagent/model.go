package runtimeagent

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

const (
	CredentialProxyReady   = "ready"
	CredentialProxyPending = "pending"
)

const placeholderFile = "placeholder"

const PlaceholderPrefix = "og-ph-"

var errPlaceholderUnavailable = errors.New("placeholder credential is unavailable")

func placeholderMatchesStat(cached *cachedPlaceholder, cur os.FileInfo) bool {
	return cached != nil && cur != nil &&
		os.SameFile(cached.info, cur) &&
		cur.Size() == cached.info.Size() &&
		cur.ModTime().Equal(cached.info.ModTime()) &&
		cur.Mode() == cached.info.Mode()
}

func readValidPlaceholder(p string) (*cachedPlaceholder, error) {
	f, err := os.Open(p) //nolint:gosec // 固定的本机目录
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPlaceholderUnavailable, err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPlaceholderUnavailable, err)
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPlaceholderUnavailable, err)
	}
	v := strings.TrimSpace(string(b))
	if !strings.HasPrefix(v, PlaceholderPrefix) || len(v) <= len(PlaceholderPrefix) {
		return nil, errPlaceholderUnavailable
	}
	return &cachedPlaceholder{value: v, info: st}, nil
}

func (i *Identity) PlaceholderReadOnly() (string, error) {
	if i == nil {
		return "", errPlaceholderUnavailable
	}
	p := filepath.Join(i.dir, placeholderFile)
	st, err := os.Stat(p)
	if err != nil {
		i.placeholder.Store(nil)
		return "", fmt.Errorf("%w: %w", errPlaceholderUnavailable, err)
	}
	if cached := i.placeholder.Load(); placeholderMatchesStat(cached, st) {
		return cached.value, nil
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	st, err = os.Stat(p)
	if err != nil {
		i.placeholder.Store(nil)
		return "", fmt.Errorf("%w: %w", errPlaceholderUnavailable, err)
	}
	if cached := i.placeholder.Load(); placeholderMatchesStat(cached, st) {
		return cached.value, nil
	}
	entry, err := readValidPlaceholder(p)
	if err != nil {
		i.placeholder.Store(nil)
		return "", err
	}
	i.placeholder.Store(entry)
	return entry.value, nil
}

func (i *Identity) Placeholder() (string, error) {
	if i == nil {
		return "", errPlaceholderUnavailable
	}
	p := filepath.Join(i.dir, placeholderFile)
	if st, err := os.Stat(p); err == nil {
		if cached := i.placeholder.Load(); placeholderMatchesStat(cached, st) {
			return cached.value, nil
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if st, err := os.Stat(p); err == nil {
		if cached := i.placeholder.Load(); placeholderMatchesStat(cached, st) {
			return cached.value, nil
		}
	}
	if entry, err := readValidPlaceholder(p); err == nil {
		i.placeholder.Store(entry)
		return entry.value, nil
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		i.placeholder.Store(nil)
		return "", err
	}
	v := PlaceholderPrefix + hex.EncodeToString(buf)
	if err := writeFileAtomic(p, []byte(v), 0o600); err != nil {
		i.placeholder.Store(nil)
		return "", err
	}
	if i.afterPlaceholderWrite != nil {
		i.afterPlaceholderWrite()
	}
	if entry, err := readValidPlaceholder(p); err == nil {
		i.placeholder.Store(entry)
		return entry.value, nil
	}
	i.placeholder.Store(nil)
	return v, nil
}

const modelProxyBufSize = 32 * 1024

type modelProxyBufferPool struct {
	pool sync.Pool
}

func (p *modelProxyBufferPool) Get() []byte {
	if bp, ok := p.pool.Get().(*[modelProxyBufSize]byte); ok && bp != nil {
		return bp[:]
	}
	return new([modelProxyBufSize]byte)[:]
}

func (p *modelProxyBufferPool) Put(b []byte) {
	if cap(b) < modelProxyBufSize {
		return
	}
	b = b[:modelProxyBufSize]
	p.pool.Put((*[modelProxyBufSize]byte)(b))
}

var sharedModelProxyBufferPool httputil.BufferPool = &modelProxyBufferPool{}

type modelProxy struct {
	a  *Agent
	mu sync.RWMutex
	rp *httputil.ReverseProxy
	id *Identity
}

func (a *Agent) credentialProxyState() string {
	if a.cfg.CredentialEndpoint == "" || a.mdl == nil {
		return ""
	}
	if a.activeIdentity(time.Now()) == nil {
		return CredentialProxyPending
	}
	return CredentialProxyReady
}

func (a *Agent) ModelBaseURL() string {
	if a.mdl == nil {
		return ""
	}
	return "http://" + a.mdl.Addr().String()
}

// external: Claude SDK appends /v1/messages while Codex/OpenAI SDKs append /responses or /chat/completions.
func gatewayPath(protocol string) (string, bool) {
	switch protocol {
	case adapter.GatewayAnthropic:
		return "/m/anthropic", true
	case adapter.GatewayResponses:
		return "/m/responses/v1", true
	case adapter.GatewayChat:
		return "/m/chat/v1", true
	}
	return "", false
}

func (a *Agent) substituteProviders(providers []adapter.ModelProvider) ([]adapter.ModelProvider, bool, error) {
	return a.substituteProvidersWithMode(providers, false)
}

func (a *Agent) substituteProvidersWithMode(providers []adapter.ModelProvider, readOnly bool) ([]adapter.ModelProvider, bool, error) {
	out := make([]adapter.ModelProvider, len(providers))
	used := false
	var (
		id *Identity
		ph string
	)
	for i, p := range providers {
		if p.Managed() {
			if a.cfg.CredentialEndpoint == "" || a.mdl == nil {
				return nil, false, errors.New("model credential substitution is not ready")
			}
			if id == nil {
				id = a.activeIdentity(time.Now())
				if id == nil {
					return nil, false, errors.New("model credential substitution is not ready")
				}
				var err error
				if readOnly {
					ph, err = id.PlaceholderReadOnly()
				} else {
					ph, err = id.Placeholder()
				}
				if err != nil {
					return nil, false, fmt.Errorf("placeholder credential: %w", err)
				}
			}
			if p.Gateway != "" {
				pPath, ok := gatewayPath(p.Gateway)
				if !ok || p.Substitute || p.Type != adapter.GatewayType(p.Gateway) {
					return nil, false, fmt.Errorf("invalid model gateway entry %q", p.Gateway)
				}
				p.BaseURL, p.APIKey, used = a.ModelBaseURL()+pPath, ph, true
				out[i] = p
				continue
			}
			if p.ID == "" || strings.ContainsAny(p.ID, "/?#") {
				return nil, false, fmt.Errorf("invalid model provider id %q", p.ID)
			}
			p.BaseURL, p.APIKey, used = a.ModelBaseURL()+"/p/"+p.ID, ph, true
		}
		out[i] = p
	}
	return out, used, nil
}

func (a *Agent) substituteMCPCapabilities(caps *Capabilities) (*Capabilities, bool, error) {
	return a.substituteMCPCapabilitiesWithMode(caps, false)
}

func (a *Agent) substituteMCPCapabilitiesWithMode(caps *Capabilities, readOnly bool) (*Capabilities, bool, error) {
	if caps == nil {
		return nil, false, nil
	}
	if !hasGatewayProxyMCP(caps) {
		return caps, false, nil
	}
	if a.cfg.CredentialEndpoint == "" || a.mdl == nil {
		return nil, false, errors.New("mcp gateway proxy is not ready")
	}
	id := a.activeIdentity(time.Now())
	if id == nil {
		return nil, false, errors.New("mcp gateway proxy is not ready")
	}
	var (
		ph  string
		err error
	)
	if readOnly {
		ph, err = id.PlaceholderReadOnly()
	} else {
		ph, err = id.Placeholder()
	}
	if err != nil {
		return nil, false, fmt.Errorf("placeholder credential: %w", err)
	}
	cloned := *caps
	cloned.MCP = append([]MCPPayload(nil), caps.MCP...)
	used := false
	for i := range cloned.MCP {
		m := &cloned.MCP[i]
		if m.Kind != "remote" || !m.GatewayProxy {
			continue
		}
		if m.ID == "" || strings.ContainsAny(m.ID, "/?#") {
			return nil, false, fmt.Errorf("invalid mcp server id %q", m.ID)
		}
		m.URL = a.ModelBaseURL() + "/mcp/" + m.ID
		m.Headers = []MCPValue{{Name: "Authorization", Value: "Bearer " + ph, Secret: true}}
		used = true
	}
	return &cloned, used, nil
}

func hasUnsafeModelProxyPath(rawURLPath, rawEscaped string) bool {
	if strings.ContainsAny(rawURLPath, "\\\x00") || strings.ContainsAny(rawEscaped, "\\\x00") {
		return true
	}
	for _, seg := range strings.Split(rawURLPath, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	cleaned := path.Clean(rawURLPath)
	if !strings.HasPrefix(cleaned, "/p/") && !strings.HasPrefix(cleaned, "/m/") && !strings.HasPrefix(cleaned, "/mcp/") {
		return true
	}
	if rawEscaped != "" {
		lower := strings.ToLower(rawEscaped)
		if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
			return true
		}
		for _, seg := range strings.Split(lower, "/") {
			if seg == "." || seg == ".." || seg == "%2e" || seg == "%2e%2e" || seg == ".%2e" || seg == "%2e." {
				return true
			}
		}
	}
	return false
}

func (m *modelProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if (!strings.HasPrefix(r.URL.Path, "/p/") && !strings.HasPrefix(r.URL.Path, "/m/") && !strings.HasPrefix(r.URL.Path, "/mcp/")) ||
		hasUnsafeModelProxyPath(r.URL.Path, r.URL.RawPath) {
		http.NotFound(w, r)
		return
	}
	id := m.a.activeIdentity(time.Now())
	if id == nil {
		http.Error(w, "model credential substitution is not ready", http.StatusServiceUnavailable)
		return
	}
	ph, err := id.Placeholder()
	if err != nil {
		http.Error(w, "model credential substitution is not ready", http.StatusServiceUnavailable)
		return
	}
	token := r.Header.Get("X-Api-Key")
	if auth := r.Header.Get("Authorization"); len(auth) >= len("Bearer ") && strings.EqualFold(auth[:len("Bearer ")], "Bearer ") {
		token = auth[len("Bearer "):]
	}
	if token == "" {
		token = strings.TrimSpace(r.Header.Get("X-Goog-Api-Key"))
	}
	if token == "" && r.URL != nil && r.URL.RawQuery != "" {
		token = queryParamValue(r.URL.RawQuery, "key")
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(ph)) != 1 {
		http.Error(w, "invalid credential", http.StatusUnauthorized)
		return
	}
	rp, err := m.proxy(id)
	if err != nil {
		m.a.cfg.Logger.Error("model endpoint", "error", err)
		http.Error(w, "model credential substitution is not ready", http.StatusServiceUnavailable)
		return
	}
	rp.ServeHTTP(w, r)
}

func (m *modelProxy) proxy(id *Identity) (*httputil.ReverseProxy, error) {
	m.mu.RLock()
	if m.rp != nil && m.id == id {
		rp := m.rp
		m.mu.RUnlock()
		return rp, nil
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rp != nil && m.id == id {
		return m.rp, nil
	}
	client, err := id.CredentialClient(m.a.cfg.CredentialServerName, m.a.cfg.EgressProxy)
	if err != nil {
		return nil, err
	}
	endpoint := m.a.cfg.CredentialEndpoint
	logger := m.a.cfg.Logger
	m.rp = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "https", endpoint
			pr.Out.Host = endpoint
			if strings.HasPrefix(pr.In.URL.Path, "/mcp/") {
				pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			} else {
				pr.Out.URL.RawQuery = stripPlaceholderQueryKeys(pr.In.URL.RawQuery)
			}
			pr.Out.URL.RawPath = pr.In.URL.RawPath
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del("X-Api-Key")
			pr.Out.Header.Del("X-Goog-Api-Key")
			pr.Out.Header.Del("Api-Key")
			pr.Out.Header.Del("Proxy-Authorization")
		},
		FlushInterval: -1,
		BufferPool:    sharedModelProxyBufferPool,
		Transport:     client.Transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			logger.Warn("credential endpoint unreachable", "error", err)
			w.WriteHeader(http.StatusBadGateway)
		},
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
	}
	m.id = id
	return m.rp, nil
}

func queryParamValue(rawQuery, name string) string {
	for _, part := range strings.FieldsFunc(rawQuery, func(c rune) bool { return c == '&' || c == ';' }) {
		k, v, hasEq := strings.Cut(part, "=")
		if !hasEq {
			continue
		}
		if uk, err := url.QueryUnescape(k); err == nil {
			k = uk
		}
		if strings.EqualFold(strings.TrimSpace(k), name) {
			if uv, err := url.QueryUnescape(v); err == nil {
				return strings.TrimSpace(uv)
			}
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isPlaceholderQueryKey(rawKey string) bool {
	lowerRaw := strings.ToLower(strings.TrimSpace(rawKey))
	if lowerRaw == "key" || lowerRaw == "api_key" {
		return true
	}
	if unescaped, err := url.QueryUnescape(rawKey); err == nil {
		lowerUnescaped := strings.ToLower(strings.TrimSpace(unescaped))
		if lowerUnescaped == "key" || lowerUnescaped == "api_key" {
			return true
		}
	}
	return false
}

func stripPlaceholderQueryKeys(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	type querySeg struct {
		sep  byte
		part string
	}
	var kept []querySeg
	removed := false
	i := 0
	var pendingSep byte
	for i <= len(rawQuery) {
		start := i
		for i < len(rawQuery) && rawQuery[i] != '&' && rawQuery[i] != ';' {
			i++
		}
		part := rawQuery[start:i]
		var nextSep byte
		if i < len(rawQuery) {
			nextSep = rawQuery[i]
		}
		i++
		if part != "" {
			rawKey, _, _ := strings.Cut(part, "=")
			if isPlaceholderQueryKey(rawKey) {
				removed = true
			} else {
				kept = append(kept, querySeg{sep: pendingSep, part: part})
			}
		}
		pendingSep = nextSep
		if start == len(rawQuery) {
			break
		}
	}
	if !removed {
		return rawQuery
	}
	var b strings.Builder
	b.Grow(len(rawQuery))
	for idx, seg := range kept {
		if idx > 0 {
			sep := seg.sep
			if sep == 0 {
				sep = '&'
			}
			b.WriteByte(sep)
		}
		b.WriteString(seg.part)
	}
	return b.String()
}

func noProxyLoopback(env map[string]string) {
	parts := []string{"127.0.0.1", "localhost"}
	if v := env["NO_PROXY"]; v != "" {
		parts = append([]string{v}, parts...)
	}
	env["NO_PROXY"] = strings.Join(parts, ",")
}

func hasNoProxyEntry(raw, host string) bool {
	for _, entry := range strings.Split(raw, ",") {
		e := strings.TrimSpace(entry)
		if e == "" {
			continue
		}
		if e == "*" || strings.EqualFold(e, host) {
			return true
		}
	}
	return false
}

func agentProxyEnv(env map[string]string, proxy string) {
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		if env[k] == "" {
			env[k] = proxy
		}
	}
	if env["NODE_USE_ENV_PROXY"] == "" {
		env["NODE_USE_ENV_PROXY"] = "1"
	}
}
