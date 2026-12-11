package magpieplugin

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/domain"
)

//go:embed host.mjs
var hostScript []byte

const (
	maxRPCFrameBytes      = 4 << 20
	maxFetchResponseBytes = 64 << 20
	fetchChunkBuffer      = 64
	oauthSessionRefTTL    = 15 * time.Minute
	defaultProcIdleTTL    = 15 * time.Minute
	defaultMaxProcs       = 64
	maxProcReapInterval   = time.Minute
	minProcReapInterval   = 100 * time.Millisecond
)

type Options struct {
	RuntimePath   string
	StorageDir    string
	SandboxMode   string // auto (default), bwrap (strict on Linux), or off
	Production    bool   // true in production mode: auto enforces working bwrap unless sandbox_mode=off
	Logger        *slog.Logger
	AllowLocal    bool          // 仅测试放行 file: 本地插件路径，生产永不启用
	AllowLoopback bool          // 仅测试放行宿主内回环地址，生产永不启用
	IdleTTL       time.Duration // 空闲插件子进程回收周期，默认 15 分钟
	MaxProcs      int           // 单 Gateway 副本最大活跃插件子进程数，默认 64
}

// Target 标识一个租户隔离的 Magpie 插件运行目标（可选精确版本与完整性摘要校验）。
type Target struct {
	TenantID       string
	Spec           string
	PinnedVersion  string
	ExpectedDigest string
	Options        map[string]bool
}

type InspectResult struct {
	Package             InstalledPackage               `json:"package"`
	ProviderID          string                         `json:"provider_id"`
	DisplayName         string                         `json:"display_name"`
	Website             string                         `json:"website"`
	DefaultNPM          string                         `json:"default_npm"`
	DefaultAPIURL       string                         `json:"default_api_url"`
	AuthMethods         []domain.PluginAuthMethod      `json:"auth_methods"`
	PluginOptionsSchema []domain.PluginOptionSchema    `json:"plugin_options_schema"`
	DiscoveredModels    []domain.PluginDiscoveredModel `json:"discovered_models"`
	Capabilities        domain.PluginCapabilities      `json:"capabilities"`
}

type OAuthStartResult struct {
	OK                bool   `json:"ok"`
	SessionID         string `json:"session_id,omitempty"`
	GatewayInstanceID string `json:"gateway_instance_id,omitempty"`
	URL               string `json:"url,omitempty"`
	Instructions      string `json:"instructions,omitempty"`
	Method            string `json:"method,omitempty"`
	DeviceCode        string `json:"device_code,omitempty"`
	Error             string `json:"error,omitempty"`
}

type AuthCallbackResult struct {
	OK        bool            `json:"ok"`
	Auth      json.RawMessage `json:"auth,omitempty"`
	AccountID string          `json:"account_id,omitempty"`
	Error     string          `json:"error,omitempty"`
}

type CheckResult struct {
	OK          bool                           `json:"ok"`
	Models      []domain.PluginDiscoveredModel `json:"models,omitempty"`
	AuthUpdated json.RawMessage                `json:"auth_updated,omitempty"`
	Error       string                         `json:"error,omitempty"`
}

type FetchRequest struct {
	TenantID       string
	Spec           string
	PinnedVersion  string
	ExpectedDigest string
	ProviderID     string
	AccountKey     string
	Model          string
	NPM            string
	URL            string
	Method         string
	Headers        map[string]string
	Body           []byte
	AuthJSON       json.RawMessage
	Options        map[string]bool
	SessionID      string
	OnAuthSaved    func(updatedAuth json.RawMessage)
}

type oauthSessionRef struct {
	tenantID        string
	spec            string
	procKey         string
	pluginSessionID string
	createdAt       time.Time
}

// Manager 管理按 (tenant_id, spec) 严格隔离的 Bun/Node 宿主子进程池，并托管受 Go egress 保护的本机回环代理。
type Manager struct {
	opt             Options
	logger          *slog.Logger
	ephemeralStore  bool
	scriptDir       string
	scriptFn        string
	storageDirReady string
	proxy           *egressProxy

	mu        sync.Mutex
	procs     map[string]*pluginProc     // key: tenantID + "\x00" + spec
	oauthRefs map[string]oauthSessionRef // session_id -> tenant-bound ref
	closed    bool
	reapStop  chan struct{}
	reapDone  chan struct{}
	startSF   singleflight.Group
}

func (m *Manager) idleTTL() time.Duration {
	if m.opt.IdleTTL > 0 {
		return m.opt.IdleTTL
	}
	return defaultProcIdleTTL
}

func (m *Manager) maxProcs() int {
	if m.opt.MaxProcs > 0 {
		return m.opt.MaxProcs
	}
	return defaultMaxProcs
}

func (m *Manager) startReaperLocked() {
	if m.reapStop != nil || m.closed {
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	m.reapStop = stop
	m.reapDone = done
	interval := min(max(m.idleTTL()/3, minProcReapInterval), maxProcReapInterval)
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				m.reapIdleProcs()
			}
		}
	}()
}

func (m *Manager) reapIdleProcs() {
	now := time.Now()
	ttl := m.idleTTL()
	var victims []*pluginProc
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.pruneExpiredOAuthRefsLocked(now)
	for k, p := range m.procs {
		if !p.alive() || now.Sub(p.lastUsedTime()) >= ttl {
			delete(m.procs, k)
			victims = append(victims, p)
		}
	}
	m.mu.Unlock()
	for _, p := range victims {
		p.stop()
	}
}

// EvictTenantPlugin terminates any live subprocess for (tenantID, spec), clears matching OAuth
// session refs, and removes any tenant-isolated floating plugin slot on disk.
func (m *Manager) EvictTenantPlugin(tenantID, spec string) error {
	tid := strings.TrimSpace(tenantID)
	sp := strings.TrimSpace(spec)
	if tid == "" || sp == "" {
		return nil
	}
	key := procKey(tid, sp)
	var (
		victim     *pluginProc
		storageDir string
	)
	m.mu.Lock()
	if p := m.procs[key]; p != nil {
		delete(m.procs, key)
		victim = p
	}
	for sid, ref := range m.oauthRefs {
		if ref.procKey == key {
			delete(m.oauthRefs, sid)
		}
	}
	storageDir = m.storageDirReady
	if storageDir == "" {
		storageDir = strings.TrimSpace(m.opt.StorageDir)
	}
	m.mu.Unlock()
	if victim != nil {
		victim.stop()
	}
	return RemoveTenantSlot(storageDir, tid, sp)
}

func NewManager(opt Options) *Manager {
	logger := opt.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Manager{
		opt:       opt,
		logger:    logger,
		procs:     make(map[string]*pluginProc),
		oauthRefs: make(map[string]oauthSessionRef),
	}
}

func procKey(tenantID, spec string) string {
	return strings.TrimSpace(tenantID) + "\x00" + strings.TrimSpace(spec)
}

func tenantHomeDir(storageDir, tenantID string) string {
	h := sha256.Sum256([]byte("tenant-home:" + tenantID))
	return filepath.Join(storageDir, "homes", hex.EncodeToString(h[:12]))
}

func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	procs := make([]*pluginProc, 0, len(m.procs))
	for _, p := range m.procs {
		procs = append(procs, p)
	}
	clear(m.procs)
	clear(m.oauthRefs)
	scriptDir := m.scriptDir
	ephemeralDir := ""
	if m.ephemeralStore {
		ephemeralDir = m.storageDirReady
	}
	proxy := m.proxy
	m.proxy = nil
	reapStop := m.reapStop
	reapDone := m.reapDone
	m.reapStop = nil
	m.reapDone = nil
	m.mu.Unlock()

	if reapStop != nil {
		close(reapStop)
		<-reapDone
	}
	for _, p := range procs {
		p.stop()
	}
	if proxy != nil {
		proxy.close()
	}
	if scriptDir != "" {
		_ = os.RemoveAll(scriptDir)
	}
	if ephemeralDir != "" {
		_ = os.RemoveAll(ephemeralDir)
	}
	return nil
}

func (m *Manager) ensureStorageDir() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", errors.New("magpie plugin manager closed")
	}
	if m.storageDirReady != "" {
		return m.storageDirReady, nil
	}
	if dir := strings.TrimSpace(m.opt.StorageDir); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("create plugin storage dir: %w", err)
		}
		m.storageDirReady = dir
		return dir, nil
	}
	// Never use a predictable shared /tmp path; allocate a private 0700 directory per Manager instance.
	dir, err := os.MkdirTemp("", "opengent-provider-plugins-*")
	if err != nil {
		return "", fmt.Errorf("create ephemeral plugin storage dir: %w", err)
	}
	m.ephemeralStore = true
	m.storageDirReady = dir
	return dir, nil
}

func (m *Manager) ensureScriptAndProxy() (string, *egressProxy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", nil, errors.New("magpie plugin manager closed")
	}
	if m.proxy == nil {
		px, err := startEgressProxy(m.opt.AllowLoopback)
		if err != nil {
			return "", nil, err
		}
		m.proxy = px
	}
	if m.scriptFn != "" {
		if _, err := os.Stat(m.scriptFn); err == nil {
			return m.scriptFn, m.proxy, nil
		}
	}
	dir, err := os.MkdirTemp("", "opengent-magpie-host-*")
	if err != nil {
		return "", nil, err
	}
	fn := filepath.Join(dir, "host.mjs")
	if err := os.WriteFile(fn, hostScript, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	m.scriptDir = dir
	m.scriptFn = fn
	return fn, m.proxy, nil
}

func (m *Manager) ensureProc(ctx context.Context, tgt Target) (*pluginProc, InstalledPackage, InspectResult, error) {
	if strings.TrimSpace(tgt.TenantID) == "" {
		return nil, InstalledPackage{}, InspectResult{}, errors.New("tenant_id is required for magpie provider plugin")
	}
	key := procKey(tgt.TenantID, tgt.Spec)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, InstalledPackage{}, InspectResult{}, errors.New("magpie plugin manager closed")
	}
	existing := m.procs[key]
	m.mu.Unlock()

	if existing != nil && existing.alive() {
		if tgt.ExpectedDigest == "" || existing.pkg.PackageDigest == tgt.ExpectedDigest {
			existing.touch()
			return existing, existing.pkg, existing.getLastInspect(), nil
		}
	}

	type started struct {
		proc *pluginProc
		pkg  InstalledPackage
		desc InspectResult
	}
	sfKey := key + "\x00" + strings.TrimSpace(tgt.PinnedVersion) + "\x00" + strings.TrimSpace(tgt.ExpectedDigest)
	v, err, _ := m.startSF.Do(sfKey, func() (any, error) {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errors.New("magpie plugin manager closed")
		}
		if cur := m.procs[key]; cur != nil && cur.alive() && (tgt.ExpectedDigest == "" || cur.pkg.PackageDigest == tgt.ExpectedDigest) {
			m.mu.Unlock()
			return started{proc: cur, pkg: cur.pkg, desc: cur.getLastInspect()}, nil
		}
		m.mu.Unlock()

		// Decouple shared startup from the first caller's cancellation so concurrent waiters aren't aborted.
		startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
		defer cancel()

		rt, err := ResolveRuntime(m.opt.RuntimePath)
		if err != nil {
			return nil, err
		}
		storageDir, err := m.ensureStorageDir()
		if err != nil {
			return nil, err
		}
		pkg, err := InstallPinnedForTenantWithOptions(startCtx, storageDir, tgt.TenantID, tgt.Spec, tgt.PinnedVersion, tgt.ExpectedDigest, rt, m.opt.AllowLocal, InstallOptions{
			SandboxMode: m.opt.SandboxMode,
			Production:  m.opt.Production,
			Logger:      m.logger,
		})
		if err != nil {
			return nil, err
		}
		scriptPath, proxy, err := m.ensureScriptAndProxy()
		if err != nil {
			return nil, err
		}
		workHome := tenantHomeDir(storageDir, tgt.TenantID)
		proc, inspect, err := startPluginProc(startCtx, rt, scriptPath, workHome, pkg, tgt.Options, m.opt.AllowLoopback, m.opt.SandboxMode, m.opt.Production, proxy, m.logger)
		if err != nil {
			return nil, err
		}

		var evicted []*pluginProc
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			proc.stop()
			return nil, errors.New("magpie plugin manager closed")
		}
		if old := m.procs[key]; old != nil && old != proc {
			evicted = append(evicted, old)
		}
		proc.touch()
		m.procs[key] = proc
		if limit := m.maxProcs(); len(m.procs) > limit {
			for len(m.procs) > limit {
				var (
					oldestKey  string
					oldestProc *pluginProc
					oldestTime time.Time
				)
				for k, p := range m.procs {
					if k == key {
						continue
					}
					lu := p.lastUsedTime()
					if oldestProc == nil || lu.Before(oldestTime) {
						oldestKey = k
						oldestProc = p
						oldestTime = lu
					}
				}
				if oldestProc == nil {
					break
				}
				delete(m.procs, oldestKey)
				evicted = append(evicted, oldestProc)
			}
		}
		m.startReaperLocked()
		m.mu.Unlock()

		// Never call stop() while holding m.mu.
		for _, oldProc := range evicted {
			oldProc.stop()
		}
		return started{proc: proc, pkg: pkg, desc: inspect}, nil
	})
	if err != nil {
		return nil, InstalledPackage{}, InspectResult{}, err
	}
	res := v.(started)
	return res.proc, res.pkg, res.desc, nil
}

// InstallAndInspect 安装（或验证已安装）租户隔离的 Magpie 插件并返回完整元数据与模型清单。
func (m *Manager) InstallAndInspect(ctx context.Context, tgt Target) (InspectResult, error) {
	if strings.TrimSpace(tgt.TenantID) == "" {
		return InspectResult{}, errors.New("tenant_id is required for magpie provider plugin")
	}
	key := procKey(tgt.TenantID, tgt.Spec)
	var oldProc *pluginProc
	m.mu.Lock()
	if old := m.procs[key]; old != nil {
		delete(m.procs, key)
		oldProc = old
	}
	m.mu.Unlock()
	if oldProc != nil {
		oldProc.stop()
	}

	_, _, res, err := m.ensureProc(ctx, tgt)
	return res, err
}

// Inspect 以最新选项重新探测插件描述与发现的模型列表。
func (m *Manager) Inspect(ctx context.Context, tgt Target, authJSON json.RawMessage) (InspectResult, error) {
	proc, pkg, _, err := m.ensureProc(ctx, tgt)
	if err != nil {
		return InspectResult{}, err
	}
	var desc InspectResult
	params := map[string]any{"options": tgt.Options}
	if len(authJSON) > 0 {
		params["auth"] = json.RawMessage(authJSON)
	}
	if err := proc.call(ctx, "inspect", params, &desc); err != nil {
		return InspectResult{}, err
	}
	desc.Package = pkg
	desc.Website = sanitizeHTTPSURL(desc.Website)
	proc.setLastInspect(desc)
	return desc, nil
}

func (m *Manager) pruneExpiredOAuthRefsLocked(now time.Time) {
	for sid, ref := range m.oauthRefs {
		if now.Sub(ref.createdAt) > oauthSessionRefTTL {
			delete(m.oauthRefs, sid)
		}
	}
}

// StartOAuth 启动插件声明的 OAuth / Device-Code 登录流程，并将 session_id 严格绑定至 (tenant_id, spec)。
func (m *Manager) StartOAuth(ctx context.Context, tgt Target, methodIndex int, inputs map[string]string) (OAuthStartResult, error) {
	proc, _, _, err := m.ensureProc(ctx, tgt)
	if err != nil {
		return OAuthStartResult{}, err
	}
	var out OAuthStartResult
	if err := proc.call(ctx, "authorize", map[string]any{
		"method_index": methodIndex,
		"inputs":       inputs,
		"options":      tgt.Options,
	}, &out); err != nil {
		return OAuthStartResult{}, err
	}
	out.URL = sanitizeHTTPSURL(out.URL)
	if out.OK && out.SessionID != "" {
		// Mint the external session ID in Go so plugin JS cannot predict or collide session IDs across tenants.
		pubID := newRandomRPCID("ogps")
		pluginSID := out.SessionID
		now := time.Now()
		m.mu.Lock()
		m.pruneExpiredOAuthRefsLocked(now)
		m.oauthRefs[pubID] = oauthSessionRef{
			tenantID:        strings.TrimSpace(tgt.TenantID),
			spec:            strings.TrimSpace(tgt.Spec),
			procKey:         procKey(tgt.TenantID, tgt.Spec),
			pluginSessionID: pluginSID,
			createdAt:       now,
		}
		m.mu.Unlock()
		out.SessionID = pubID
	}
	return out, nil
}

// FinishOAuth 仅允许发起该会话的同一租户与插件完成 OAuth 回调；跨租户尝试一律拒绝且不删除原会话。
func (m *Manager) FinishOAuth(ctx context.Context, tenantID, spec, sessionID, code string) (AuthCallbackResult, error) {
	tid := strings.TrimSpace(tenantID)
	sp := strings.TrimSpace(spec)
	sid := strings.TrimSpace(sessionID)
	if tid == "" || sid == "" {
		return AuthCallbackResult{OK: false, Error: "oauth session not found or expired; start sign-in again"}, nil
	}
	now := time.Now()
	m.mu.Lock()
	m.pruneExpiredOAuthRefsLocked(now)
	ref, ok := m.oauthRefs[sid]
	if !ok || ref.tenantID != tid || (sp != "" && ref.spec != sp) {
		// Do NOT delete ref on tenant/spec mismatch so another tenant cannot DoS a victim's in-flight sign-in.
		m.mu.Unlock()
		return AuthCallbackResult{OK: false, Error: "oauth session not found or expired; start sign-in again"}, nil
	}
	proc := m.procs[ref.procKey]
	delete(m.oauthRefs, sid)
	m.mu.Unlock()
	if proc == nil || !proc.alive() {
		return AuthCallbackResult{OK: false, Error: "plugin host restarted; please restart OAuth sign-in"}, nil
	}
	var out AuthCallbackResult
	if err := proc.call(ctx, "callback", map[string]any{
		"session_id": ref.pluginSessionID,
		"code":       code,
	}, &out); err != nil {
		return AuthCallbackResult{}, err
	}
	return out, nil
}

// APIKeyAuth 调用插件的 api 登录方法（支持 prompts / authorize 校验），返回待加密凭据对象。
func (m *Manager) APIKeyAuth(ctx context.Context, tgt Target, methodIndex int, inputs map[string]string, key string) (AuthCallbackResult, error) {
	proc, _, _, err := m.ensureProc(ctx, tgt)
	if err != nil {
		return AuthCallbackResult{}, err
	}
	var out AuthCallbackResult
	if err := proc.call(ctx, "apiKey", map[string]any{
		"method_index": methodIndex,
		"inputs":       inputs,
		"key":          key,
		"options":      tgt.Options,
	}, &out); err != nil {
		return AuthCallbackResult{}, err
	}
	return out, nil
}

// Check 校验插件及单账户凭据可用性（触发 loader 与必要的 token 刷新）。
func (m *Manager) Check(ctx context.Context, tgt Target, accountKey string, authJSON json.RawMessage) (CheckResult, error) {
	proc, _, _, err := m.ensureProc(ctx, tgt)
	if err != nil {
		return CheckResult{}, err
	}
	var out CheckResult
	params := map[string]any{
		"account_key": accountKey,
		"options":     tgt.Options,
	}
	if len(authJSON) > 0 {
		params["auth"] = json.RawMessage(authJSON)
	}
	if err := proc.call(ctx, "check", params, &out); err != nil {
		return CheckResult{}, err
	}
	return out, nil
}

// Fetch 通过插件的 auth.loader().fetch 执行上游推理请求并流式返回标准 *http.Response。
func (m *Manager) Fetch(ctx context.Context, req FetchRequest) (*http.Response, error) {
	proc, _, _, err := m.ensureProc(ctx, Target{
		TenantID:       req.TenantID,
		Spec:           req.Spec,
		PinnedVersion:  req.PinnedVersion,
		ExpectedDigest: req.ExpectedDigest,
		Options:        req.Options,
	})
	if err != nil {
		return nil, err
	}
	return proc.fetch(ctx, req)
}

// ---- subprocess RPC plumbing ----

type rpcHeaders map[string][]string

func (h *rpcHeaders) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := make(rpcHeaders, len(raw))
	for k, v := range raw {
		var list []string
		if json.Unmarshal(v, &list) == nil {
			out[k] = list
			continue
		}
		var single string
		if json.Unmarshal(v, &single) == nil {
			out[k] = []string{single}
		}
	}
	*h = out
	return nil
}

type rpcFrame struct {
	ID          string          `json:"id,omitempty"`
	Event       string          `json:"event,omitempty"`
	Status      int             `json:"status,omitempty"`
	Headers     rpcHeaders      `json:"headers,omitempty"`
	Data        string          `json:"data,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	AuthUpdated json.RawMessage `json:"auth_updated,omitempty"`
	Error       *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type pendingCall struct {
	ch chan rpcFrame
}

type pendingFetch struct {
	headCh      chan rpcFrame
	headSent    bool
	chunks      chan []byte
	abortOnce   sync.Once
	abortCh     chan struct{}
	pw          *io.PipeWriter
	bytesRead   int64
	onAuthSaved func(json.RawMessage)
	authPrev    chan struct{} // serializes multiple auth_updated callbacks per fetch in strict FIFO order
	closed      bool
}

func (f *pendingFetch) triggerAuthSavedLocked(raw json.RawMessage) {
	if len(raw) == 0 || f.onAuthSaved == nil {
		return
	}
	cp := append(json.RawMessage(nil), raw...)
	prev := f.authPrev
	next := make(chan struct{})
	f.authPrev = next
	onAuth := f.onAuthSaved
	go func() {
		defer close(next)
		if prev != nil {
			<-prev
		}
		onAuth(cp)
	}()
}

func (f *pendingFetch) finish(err error) {
	f.abortOnce.Do(func() {
		close(f.abortCh)
		if err != nil {
			_ = f.pw.CloseWithError(err)
		} else {
			_ = f.pw.Close()
		}
	})
}

func (f *pendingFetch) runWriter() {
	for {
		select {
		case <-f.abortCh:
			return
		case chunk, ok := <-f.chunks:
			if !ok {
				f.finish(nil)
				return
			}
			if _, err := f.pw.Write(chunk); err != nil {
				f.finish(err)
				return
			}
		}
	}
}

type pluginProc struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	writeMu     sync.Mutex
	pkg         InstalledPackage
	lastInspect InspectResult
	logger      *slog.Logger

	mu       sync.Mutex
	calls    map[string]*pendingCall
	fetches  map[string]*pendingFetch
	dead     bool
	done     chan struct{}
	lastUsed int64 // unix nanos, guarded by p.mu
}

func (p *pluginProc) touch() {
	p.mu.Lock()
	p.lastUsed = time.Now().UnixNano()
	p.mu.Unlock()
}

func (p *pluginProc) lastUsedTime() time.Time {
	p.mu.Lock()
	ns := p.lastUsed
	p.mu.Unlock()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

func newRandomRPCID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func startPluginProc(
	ctx context.Context,
	rt Runtime,
	scriptPath, workHome string,
	pkg InstalledPackage,
	options map[string]bool,
	allowLoopback bool,
	sandboxMode string,
	production bool,
	proxy *egressProxy,
	logger *slog.Logger,
) (*pluginProc, InspectResult, error) {
	if err := os.MkdirAll(workHome, 0o700); err != nil {
		return nil, InspectResult{}, fmt.Errorf("create tenant plugin home: %w", err)
	}

	rpcR, rpcW, err := os.Pipe()
	if err != nil {
		return nil, InspectResult{}, fmt.Errorf("create plugin IPC pipe: %w", err)
	}

	proxyURL, proxyUnix, proxyToken := "", "", ""
	if proxy != nil {
		proxyURL, proxyUnix, proxyToken = proxy.url, proxy.unixPath, proxy.token
	}
	env := append(sanitizedEnv(workHome, allowLoopback, proxyURL, proxyUnix, proxyToken), "OPENGENT_IPC_FD=3")
	cmd, err := buildPluginCommand(rt, scriptPath, pkg.TargetDir, pkg.ModulesDir, workHome, proxyUnix, env, sandboxMode, production, logger)
	if err != nil {
		_ = rpcR.Close()
		_ = rpcW.Close()
		return nil, InspectResult{}, err
	}
	cmd.ExtraFiles = []*os.File{rpcW} // Child sees rpcW as fd 3; stdout/stderr cannot forge RPC frames.
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard

	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = rpcR.Close()
		_ = rpcW.Close()
		return nil, InspectResult{}, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = rpcR.Close()
		_ = rpcW.Close()
		return nil, InspectResult{}, fmt.Errorf("start plugin host: %w", err)
	}
	_ = rpcW.Close() // Parent only reads rpcR.

	p := &pluginProc{
		cmd:     cmd,
		stdin:   stdin,
		pkg:     pkg,
		logger:  logger,
		calls:   make(map[string]*pendingCall),
		fetches: make(map[string]*pendingFetch),
		done:    make(chan struct{}),
	}
	go p.readLoop(rpcR)

	initCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var desc InspectResult
	if err := p.call(initCtx, "init", map[string]any{
		"target_dir": pkg.TargetDir,
		"options":    options,
	}, &desc); err != nil {
		p.stop()
		return nil, InspectResult{}, fmt.Errorf("init plugin %s: %w", pkg.Spec, err)
	}
	desc.Package = pkg
	desc.Website = sanitizeHTTPSURL(desc.Website)
	p.setLastInspect(desc)
	return p, desc, nil
}

func (p *pluginProc) getLastInspect() InspectResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastInspect
}

func (p *pluginProc) setLastInspect(d InspectResult) {
	p.mu.Lock()
	p.lastInspect = d
	p.mu.Unlock()
}

func (p *pluginProc) alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.dead
}

func (p *pluginProc) stop() {
	p.mu.Lock()
	alreadyDead := p.dead
	p.dead = true
	p.mu.Unlock()
	if !alreadyDead {
		_ = p.stdin.Close()
		if p.cmd.Process != nil {
			// Kill entire process group first (reaps unsandboxed grandchildren), then direct PID.
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			_ = p.cmd.Process.Kill()
		}
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
	}
}

func readBoundedLine(br *bufio.Reader, maxLen int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > maxLen {
			return nil, errors.New("plugin RPC frame exceeds size limit")
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, err
		}
	}
}

func (p *pluginProc) readLoop(r io.ReadCloser) {
	defer func() {
		_ = r.Close()
		_ = p.cmd.Wait()
		p.mu.Lock()
		p.dead = true
		for id, c := range p.calls {
			close(c.ch)
			delete(p.calls, id)
		}
		for id, f := range p.fetches {
			if !f.headSent {
				close(f.headCh)
			}
			if !f.closed {
				f.closed = true
				close(f.chunks)
			}
			f.finish(errors.New("plugin host process exited"))
			delete(p.fetches, id)
		}
		p.mu.Unlock()
		close(p.done)
	}()

	br := bufio.NewReaderSize(r, 128<<10)
	for {
		line, err := readBoundedLine(br, maxRPCFrameBytes)
		if len(line) > 0 {
			var frame rpcFrame
			if json.Unmarshal(line, &frame) == nil && frame.ID != "" {
				p.dispatch(frame)
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *pluginProc) dispatch(frame rpcFrame) {
	p.mu.Lock()
	if c, ok := p.calls[frame.ID]; ok {
		delete(p.calls, frame.ID)
		p.mu.Unlock()
		c.ch <- frame
		return
	}
	f, ok := p.fetches[frame.ID]
	if !ok {
		p.mu.Unlock()
		return
	}
	if frame.Event == "head" {
		if f.headSent {
			p.mu.Unlock()
			return
		}
		f.headSent = true
		f.triggerAuthSavedLocked(frame.AuthUpdated)
		p.mu.Unlock()
		f.headCh <- frame
		return
	}
	if frame.Event == "chunk" {
		if f.closed {
			p.mu.Unlock()
			return
		}
		decoded, err := base64.StdEncoding.DecodeString(frame.Data)
		if err != nil {
			delete(p.fetches, frame.ID)
			f.closed = true
			close(f.chunks)
			p.mu.Unlock()
			f.finish(err)
			return
		}
		f.bytesRead += int64(len(decoded))
		if f.bytesRead > maxFetchResponseBytes {
			delete(p.fetches, frame.ID)
			f.closed = true
			close(f.chunks)
			p.mu.Unlock()
			f.finish(errors.New("plugin response body exceeded size limit"))
			_ = p.writeJSON(map[string]any{"method": "abort", "params": map[string]any{"id": frame.ID}})
			return
		}
		// Non-blocking send prevents a single slow consumer from stalling readLoop (head-of-line blocking).
		select {
		case f.chunks <- decoded:
			p.mu.Unlock()
		default:
			delete(p.fetches, frame.ID)
			f.closed = true
			close(f.chunks)
			p.mu.Unlock()
			f.finish(errors.New("plugin response stream consumer too slow"))
			_ = p.writeJSON(map[string]any{"method": "abort", "params": map[string]any{"id": frame.ID}})
		}
		return
	}
	// Terminal frame (result or error)
	delete(p.fetches, frame.ID)
	headAlreadySent := f.headSent
	alreadyClosed := f.closed
	f.triggerAuthSavedLocked(frame.AuthUpdated)
	if !f.closed {
		f.closed = true
		close(f.chunks)
	}
	p.mu.Unlock()

	if frame.Error != nil {
		err := errors.New(frame.Error.Message)
		if !headAlreadySent {
			f.headCh <- frame
		}
		f.finish(err)
		return
	}
	if !headAlreadySent {
		f.headCh <- rpcFrame{ID: frame.ID, Error: &struct {
			Message string `json:"message"`
		}{Message: "plugin returned no HTTP response head"}}
		if !alreadyClosed {
			f.finish(errors.New("plugin returned no HTTP response head"))
		}
	}
}

func (p *pluginProc) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(raw)
	return err
}

func (p *pluginProc) call(ctx context.Context, method string, params any, out any) error {
	id := newRandomRPCID("c")
	ch := make(chan rpcFrame, 1)
	p.mu.Lock()
	if p.dead {
		p.mu.Unlock()
		return errors.New("plugin host is not running")
	}
	p.calls[id] = &pendingCall{ch: ch}
	p.mu.Unlock()

	if err := p.writeJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		p.mu.Lock()
		delete(p.calls, id)
		p.mu.Unlock()
		return err
	}
	select {
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.calls, id)
		p.mu.Unlock()
		return ctx.Err()
	case frame, ok := <-ch:
		if !ok {
			return errors.New("plugin host closed unexpectedly")
		}
		if frame.Error != nil {
			return errors.New(frame.Error.Message)
		}
		if out != nil && len(frame.Result) > 0 {
			if err := json.Unmarshal(frame.Result, out); err != nil {
				return fmt.Errorf("decode plugin %s result: %w", method, err)
			}
		}
		return nil
	}
}

func (p *pluginProc) fetch(ctx context.Context, req FetchRequest) (*http.Response, error) {
	id := newRandomRPCID("f")
	pr, pw := io.Pipe()
	pf := &pendingFetch{
		headCh:      make(chan rpcFrame, 1),
		chunks:      make(chan []byte, fetchChunkBuffer),
		abortCh:     make(chan struct{}),
		pw:          pw,
		onAuthSaved: req.OnAuthSaved,
	}
	p.mu.Lock()
	if p.dead {
		p.mu.Unlock()
		_ = pw.Close()
		return nil, errors.New("plugin host is not running")
	}
	p.fetches[id] = pf
	p.mu.Unlock()

	go pf.runWriter()

	payload := map[string]any{
		"provider_id": req.ProviderID,
		"account_key": req.AccountKey,
		"model":       req.Model,
		"npm":         req.NPM,
		"url":         req.URL,
		"method":      req.Method,
		"headers":     req.Headers,
		"options":     req.Options,
		"session_id":  req.SessionID,
	}
	if len(req.Body) > 0 {
		payload["body_base64"] = base64.StdEncoding.EncodeToString(req.Body)
	}
	if len(req.AuthJSON) > 0 {
		payload["auth"] = json.RawMessage(req.AuthJSON)
	}
	if err := p.writeJSON(map[string]any{"id": id, "method": "fetch", "params": payload}); err != nil {
		p.mu.Lock()
		delete(p.fetches, id)
		if !pf.closed {
			pf.closed = true
			close(pf.chunks)
		}
		p.mu.Unlock()
		pf.finish(err)
		return nil, err
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = p.writeJSON(map[string]any{"method": "abort", "params": map[string]any{"id": id}})
		pf.finish(ctx.Err())
	})

	select {
	case <-ctx.Done():
		stopCancel()
		p.mu.Lock()
		delete(p.fetches, id)
		if !pf.closed {
			pf.closed = true
			close(pf.chunks)
		}
		p.mu.Unlock()
		pf.finish(ctx.Err())
		_ = pr.Close()
		return nil, ctx.Err()
	case head, ok := <-pf.headCh:
		if !ok {
			stopCancel()
			pf.finish(errors.New("plugin host closed before response headers"))
			_ = pr.Close()
			return nil, errors.New("plugin host closed before response headers")
		}
		if head.Error != nil {
			stopCancel()
			pf.finish(errors.New(head.Error.Message))
			_ = pr.Close()
			return nil, errors.New(head.Error.Message)
		}
		hdr := make(http.Header, len(head.Headers))
		for k, vals := range head.Headers {
			for _, v := range vals {
				hdr.Add(k, v)
			}
		}
		body := &cancelBody{ReadCloser: pr, onClose: func() {
			stopCancel()
			pf.finish(errors.New("response body closed"))
			_ = p.writeJSON(map[string]any{"method": "abort", "params": map[string]any{"id": id}})
		}}
		return &http.Response{
			StatusCode: head.Status,
			Status:     fmt.Sprintf("%d %s", head.Status, http.StatusText(head.Status)),
			Header:     hdr,
			Body:       body,
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
		}, nil
	}
}

type cancelBody struct {
	io.ReadCloser
	once    sync.Once
	onClose func()
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() {
		if b.onClose != nil {
			b.onClose()
		}
	})
	return err
}
