package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

var ErrVirtualKeyDenied = errors.New("virtual key denied")

type VirtualKeyAuthenticator interface {
	AuthenticateVirtualKey(ctx context.Context, token string) (ModelCaller, error)
	TouchVirtualKey(ctx context.Context, tenantID, keyID string, at time.Time) error
}

const (
	modelKeyTouchShardCount          = 256
	modelKeyTouchShardEvictThreshold = 40
	modelKeyTouchShardHardMax        = 512
	modelKeyTouchShardSweepInterval  = 5 * time.Second
	modelKeyTouchShardSweepBudget    = 32
	modelKeyTouchMaxWorkers          = 64
	modelKeyTouchQueueLimit          = 4096
)

type modelKeyTouchShard struct {
	mu        sync.Mutex
	entries   map[string]time.Time
	lastSweep time.Time
	_         [88]byte
}

type modelKeyTouchJob struct {
	tenantID string
	keyID    string
	at       time.Time
}

type ModelKeyEntry struct {
	Proxy          *CredentialProxy
	Keys           VirtualKeyAuthenticator
	TouchEvery     time.Duration
	IPLimiter      RateLimiter
	Failures       FailureLimiter
	TrustedProxies []*net.IPNet

	touched      [modelKeyTouchShardCount]modelKeyTouchShard
	touchQMu     sync.Mutex
	touchQ       []modelKeyTouchJob
	touchQHead   int
	touchQCount  int
	touchWorkers int
	touchBusy    int
}

var modelKeyStripHeaders = []string{
	"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key", "Proxy-Authorization", "Cookie",
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip",
}

func (e *ModelKeyEntry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-store")
	rest, ok := strings.CutPrefix(r.URL.Path, "/m/")
	p := e.Proxy
	if !ok || p == nil || p.ModelGateway == nil || e.Keys == nil {
		http.NotFound(w, r)
		return
	}
	seg, path, _ := strings.Cut(rest, "/")
	proto, ok := wire.ParseProtocol(seg)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !wire.AllowedEndpoint(proto, r.Method, path) {
		p.ModelGateway.Metrics.endpointBlocked(p.Logger, proto, r.Method, path, entryVirtualKey, "")
		writeEndpointNotFound(w, proto)
		return
	}
	start := time.Now()
	ip := clientIP(r, e.TrustedProxies)
	if e.IPLimiter != nil {
		if ok, retry := e.IPLimiter.Allow("ip:" + ip); !ok {
			writeKeyRateLimited(w, proto, retry)
			return
		}
	}
	if e.Failures != nil {
		if blocked, retry := e.Failures.Blocked(ip); blocked {
			writeKeyRateLimited(w, proto, retry)
			return
		}
	}
	token := virtualKeyFrom(r)
	stripModelKeyHeaders(r.Header)
	stripModelKeyQuery(r)
	caller, err := e.Keys.AuthenticateVirtualKey(r.Context(), token)
	if err != nil {
		if !errors.Is(err, ErrVirtualKeyDenied) {
			p.Logger.ErrorContext(r.Context(), "authenticate model virtual key", "error", err)
			wire.WriteError(w, proto, http.StatusServiceUnavailable, errs.CodeUnavailable, "model gateway unavailable")
			return
		}
		if e.Failures != nil {
			e.Failures.Allow(ip)
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="opengent-model-gateway"`)
		wire.WriteError(w, proto, http.StatusUnauthorized, errs.CodeUnauthenticated, "invalid model API key")
		return
	}
	if !p.allow(w, "mvk:"+caller.VirtualKeyID, proto) {
		return
	}
	e.touch(r.Context(), caller.TenantID, caller.VirtualKeyID)
	p.dispatchModel(w, r, proto, path, caller, nil, start)
}

type FailureLimiter interface {
	Allow(key string) (bool, time.Duration)
	Blocked(key string) (bool, time.Duration)
}

func writeKeyRateLimited(w http.ResponseWriter, proto wire.Protocol, retry time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
	wire.WriteError(w, proto, http.StatusTooManyRequests, errs.CodeRateLimited, "too many model requests from this client")
}

func clientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	host = strings.TrimSpace(host)
	peerIP := net.ParseIP(host)
	if peerIP != nil {
		host = peerIP.String()
	}
	isTrusted := func(ip net.IP) bool {
		if ip == nil {
			return false
		}
		for _, n := range trusted {
			if n.Contains(ip) {
				return true
			}
		}
		return false
	}
	if len(trusted) == 0 || !isTrusted(peerIP) {
		return host
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hops = append(hops, h)
			}
		}
	}
	var firstIP net.IP
	for i := len(hops) - 1; i >= 0; i-- {
		ip := net.ParseIP(hops[i])
		if ip == nil {
			return host
		}
		firstIP = ip
		if !isTrusted(ip) {
			return ip.String()
		}
	}
	if firstIP != nil {
		return firstIP.String()
	}
	return host
}

func virtualKeyFrom(r *http.Request) string {
	h := r.Header
	if scheme, token, ok := strings.Cut(h.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(token)
	}
	if k := strings.TrimSpace(h.Get("X-Api-Key")); k != "" {
		return k
	}
	if k := strings.TrimSpace(h.Get("X-Goog-Api-Key")); k != "" {
		return k
	}
	if r.URL != nil && r.URL.RawQuery != "" {
		return strings.TrimSpace(r.URL.Query().Get("key"))
	}
	return ""
}

func stripModelKeyQuery(r *http.Request) {
	if r.URL == nil || r.URL.RawQuery == "" {
		return
	}
	parts := strings.FieldsFunc(r.URL.RawQuery, func(c rune) bool { return c == '&' || c == ';' })
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		rawKey, _, _ := strings.Cut(part, "=")
		lowerRaw := strings.ToLower(strings.TrimSpace(rawKey))
		if lowerRaw == "key" || lowerRaw == "api_key" {
			continue
		}
		if unescaped, err := url.QueryUnescape(rawKey); err == nil {
			lowerUnescaped := strings.ToLower(strings.TrimSpace(unescaped))
			if lowerUnescaped == "key" || lowerUnescaped == "api_key" {
				continue
			}
		}
		kept = append(kept, part)
	}
	r.URL.RawQuery = strings.Join(kept, "&")
}

func stripModelKeyHeaders(h http.Header) {
	for _, k := range modelKeyStripHeaders {
		h.Del(k)
	}
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-opengent-") {
			delete(h, k)
		}
	}
}

func modelKeyTouchShardIndex(keyID string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := range len(keyID) {
		h ^= uint64(keyID[i])
		h *= prime64
	}
	return (h ^ (h >> 32)) & (modelKeyTouchShardCount - 1)
}

func (s *modelKeyTouchShard) record(keyID string, now time.Time, every time.Duration) bool {
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[string]time.Time)
	}
	if last, ok := s.entries[keyID]; ok && now.Sub(last) < every {
		s.mu.Unlock()
		return false
	}
	s.entries[keyID] = now
	if len(s.entries) > modelKeyTouchShardEvictThreshold {
		elapsed := now.Sub(s.lastSweep)
		if s.lastSweep.IsZero() || elapsed >= modelKeyTouchShardSweepInterval || elapsed < 0 {
			checked := 0
			deleted := 0
			for k, v := range s.entries {
				if now.Sub(v) >= every {
					delete(s.entries, k)
					deleted++
				}
				checked++
				if checked >= modelKeyTouchShardSweepBudget {
					break
				}
			}
			if deleted == 0 || len(s.entries) <= modelKeyTouchShardEvictThreshold {
				s.lastSweep = now
			}
		}
		if len(s.entries) > modelKeyTouchShardHardMax {
			evicted := 0
			for k := range s.entries {
				if k == keyID {
					continue
				}
				delete(s.entries, k)
				evicted++
				if evicted >= 2 {
					break
				}
			}
		}
	}
	s.mu.Unlock()
	return true
}

func (e *ModelKeyEntry) touch(_ context.Context, tenantID, keyID string) {
	if e.Keys == nil {
		return
	}
	every := e.TouchEvery
	if every <= 0 {
		every = time.Minute
	}
	var now time.Time
	if e.Proxy != nil {
		now = e.Proxy.now()
	} else {
		now = time.Now()
	}
	shard := &e.touched[modelKeyTouchShardIndex(keyID)]
	if !shard.record(keyID, now, every) {
		return
	}
	e.enqueueTouch(modelKeyTouchJob{
		tenantID: tenantID,
		keyID:    keyID,
		at:       now.UTC(),
	})
}

func (e *ModelKeyEntry) enqueueTouch(job modelKeyTouchJob) {
	e.touchQMu.Lock()
	if e.touchQCount >= modelKeyTouchQueueLimit {
		e.touchQMu.Unlock()
		return
	}
	if e.touchQ == nil {
		e.touchQ = make([]modelKeyTouchJob, modelKeyTouchQueueLimit)
	}
	tail := (e.touchQHead + e.touchQCount) & (modelKeyTouchQueueLimit - 1)
	e.touchQ[tail] = job
	e.touchQCount++
	spawn := false
	if e.touchWorkers == 0 || (e.touchWorkers < modelKeyTouchMaxWorkers && e.touchBusy == e.touchWorkers) {
		e.touchWorkers++
		spawn = true
	}
	e.touchQMu.Unlock()
	if spawn {
		go e.runTouchWorker()
	}
}

func (e *ModelKeyEntry) runTouchWorker() {
	busy := false
	exited := false
	defer func() {
		if exited {
			return
		}
		e.touchQMu.Lock()
		if busy {
			e.touchBusy--
		}
		e.touchWorkers--
		e.touchQMu.Unlock()
	}()
	for {
		e.touchQMu.Lock()
		if busy {
			e.touchBusy--
			busy = false
		}
		if e.touchQCount == 0 {
			e.touchWorkers--
			exited = true
			e.touchQMu.Unlock()
			return
		}
		job := e.touchQ[e.touchQHead]
		e.touchQ[e.touchQHead] = modelKeyTouchJob{}
		e.touchQHead = (e.touchQHead + 1) & (modelKeyTouchQueueLimit - 1)
		e.touchQCount--
		e.touchBusy++
		busy = true
		spawn := false
		if e.touchQCount > 0 && e.touchWorkers < modelKeyTouchMaxWorkers && e.touchBusy == e.touchWorkers {
			e.touchWorkers++
			spawn = true
		}
		e.touchQMu.Unlock()
		if spawn {
			go e.runTouchWorker()
		}

		e.execTouch(job)
	}
}

func (e *ModelKeyEntry) execTouch(job modelKeyTouchJob) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Keys.TouchVirtualKey(ctx, job.tenantID, job.keyID, job.at); err != nil && e.Proxy != nil && e.Proxy.Logger != nil {
		e.Proxy.Logger.DebugContext(ctx, "touch model virtual key", "tenant_id", job.tenantID, "virtual_key_id", job.keyID, "error", err)
	}
}
