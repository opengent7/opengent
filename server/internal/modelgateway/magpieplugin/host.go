package magpieplugin

import (
	"bufio"
	"bytes"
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
	"math"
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
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

//go:embed host.mjs
var hostScript []byte

const (
	maxRPCFrameBytes       = 4 << 20
	maxRetainedLineScratch = 256 << 10
	maxFetchFramePrealloc  = 128 << 20
	maxFetchResponseBytes  = 64 << 20
	fetchChunkBuffer       = 64
	oauthSessionRefTTL     = 15 * time.Minute
	defaultProcIdleTTL     = 15 * time.Minute
	defaultMaxProcs        = 64
	maxProcReapInterval    = time.Minute
	minProcReapInterval    = 100 * time.Millisecond
)

var chunkEventJSONBytes = []byte(`"chunk"`)

type Options struct {
	RuntimePath   string
	StorageDir    string
	SandboxMode   string
	Production    bool
	Logger        *slog.Logger
	AllowLocal    bool
	AllowLoopback bool
	IdleTTL       time.Duration
	MaxProcs      int
}

type Target struct {
	TenantID        string
	Spec            string
	PinnedVersion   string
	ExpectedDigest  string
	ExpectedDigests []string
	Options         map[string]bool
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

type Manager struct {
	opt             Options
	logger          *slog.Logger
	ephemeralStore  bool
	scriptDir       string
	scriptFn        string
	storageDirReady string
	proxy           *egressProxy

	mu        sync.Mutex
	procs     map[string]*pluginProc
	oauthRefs map[string]oauthSessionRef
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

func procMatchesTarget(p *pluginProc, tgt Target) bool {
	if p == nil || !p.alive() {
		return false
	}
	if hasAnyExpectedDigest(tgt.ExpectedDigest, tgt.ExpectedDigests) {
		if _, ok := p.pkg.MatchAnyDigest(tgt.ExpectedDigest, tgt.ExpectedDigests); !ok {
			return false
		}
	}
	wantVersion := strings.TrimSpace(tgt.PinnedVersion)
	if wantVersion != "" && p.pkg.ResolvedVersion != wantVersion {
		return false
	}
	return true
}

func (m *Manager) ensureProc(ctx context.Context, tgt Target, requireDigest bool) (*pluginProc, InstalledPackage, InspectResult, error) {
	if strings.TrimSpace(tgt.TenantID) == "" {
		return nil, InstalledPackage{}, InspectResult{}, errors.New("tenant_id is required for magpie provider plugin")
	}
	if requireDigest && !hasAnyExpectedDigest(tgt.ExpectedDigest, tgt.ExpectedDigests) {
		return nil, InstalledPackage{}, InspectResult{}, fmt.Errorf("%w: expected_digest is required", ErrDigestMismatch)
	}
	key := procKey(tgt.TenantID, tgt.Spec)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, InstalledPackage{}, InspectResult{}, errors.New("magpie plugin manager closed")
	}
	existing := m.procs[key]
	m.mu.Unlock()

	if procMatchesTarget(existing, tgt) {
		existing.touch()
		return existing, existing.pkg, existing.getLastInspect(), nil
	}

	type started struct {
		proc *pluginProc
		pkg  InstalledPackage
		desc InspectResult
	}
	sfKey := key + "\x00" + strings.TrimSpace(tgt.PinnedVersion) + "\x00" + strings.TrimSpace(tgt.ExpectedDigest) + "\x00" + strings.Join(tgt.ExpectedDigests, ",")
	v, err, _ := m.startSF.Do(sfKey, func() (any, error) {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, errors.New("magpie plugin manager closed")
		}
		if cur := m.procs[key]; procMatchesTarget(cur, tgt) {
			m.mu.Unlock()
			return started{proc: cur, pkg: cur.pkg, desc: cur.getLastInspect()}, nil
		}
		m.mu.Unlock()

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
			SandboxMode:     m.opt.SandboxMode,
			Production:      m.opt.Production,
			Logger:          m.logger,
			ExpectedDigests: tgt.ExpectedDigests,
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

	_, _, res, err := m.ensureProc(ctx, tgt, false)
	return res, err
}

func (m *Manager) Inspect(ctx context.Context, tgt Target, authJSON json.RawMessage) (InspectResult, error) {
	proc, pkg, _, err := m.ensureProc(ctx, tgt, true)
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

func (m *Manager) StartOAuth(ctx context.Context, tgt Target, methodIndex int, inputs map[string]string) (OAuthStartResult, error) {
	proc, _, _, err := m.ensureProc(ctx, tgt, true)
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

func (m *Manager) APIKeyAuth(ctx context.Context, tgt Target, methodIndex int, inputs map[string]string, key string) (AuthCallbackResult, error) {
	proc, _, _, err := m.ensureProc(ctx, tgt, true)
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

func (m *Manager) Check(ctx context.Context, tgt Target, accountKey string, authJSON json.RawMessage) (CheckResult, error) {
	proc, _, _, err := m.ensureProc(ctx, tgt, true)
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

func (m *Manager) Fetch(ctx context.Context, req FetchRequest) (*http.Response, error) {
	proc, _, _, err := m.ensureProc(ctx, Target{
		TenantID:       req.TenantID,
		Spec:           req.Spec,
		PinnedVersion:  req.PinnedVersion,
		ExpectedDigest: req.ExpectedDigest,
		Options:        req.Options,
	}, true)
	if err != nil {
		return nil, err
	}
	return proc.fetch(ctx, req)
}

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
	headCh        chan rpcFrame
	headSent      bool
	chunks        chan []byte
	abortOnce     sync.Once
	sendAbortOnce sync.Once
	abortCh       chan struct{}
	pw            *io.PipeWriter
	bytesRead     int64
	onAuthSaved   func(json.RawMessage)
	authPrev      chan struct{}
	closed        bool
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

const (
	maxQueuedAborts          = 256
	defaultAbortWriteTimeout = 5 * time.Second
)

type pluginProc struct {
	cmd               *exec.Cmd
	stdin             io.WriteCloser
	writeMu           sync.Mutex
	abortWriteTimeout time.Duration
	pkg               InstalledPackage
	lastInspect       InspectResult
	logger            *slog.Logger

	mu           sync.Mutex
	calls        map[string]*pendingCall
	fetches      map[string]*pendingFetch
	abortQueue   []string
	abortRunning bool
	dead         bool
	stopOnce     sync.Once
	done         chan struct{}
	lastUsed     int64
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
	cmd.ExtraFiles = []*os.File{rpcW}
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
	_ = rpcW.Close()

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

func (p *pluginProc) terminate() {
	p.stopOnce.Do(func() {
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		if p.cmd != nil && p.cmd.Process != nil {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			_ = p.cmd.Process.Kill()
		}
	})
}

func (p *pluginProc) stop() {
	p.mu.Lock()
	p.dead = true
	p.mu.Unlock()
	p.terminate()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
	}
}

func addBoundedCap(base, delta, limit int) int {
	if limit <= 0 {
		return 0
	}
	if base < 0 {
		base = 0
	}
	if base >= limit {
		return limit
	}
	if delta <= 0 {
		return base
	}
	if delta > limit-base {
		return limit
	}
	return base + delta
}

func appendBoundedScratch(buf, frag []byte, maxLen int) []byte {
	if len(frag) <= cap(buf)-len(buf) {
		return append(buf, frag...)
	}
	newCap := addBoundedCap(cap(buf), cap(buf), maxLen)
	minCap := addBoundedCap(len(buf), len(frag), maxLen)
	if newCap < minCap {
		newCap = minCap
	}
	grown := make([]byte, len(buf), newCap)
	copy(grown, buf)
	clear(buf[:cap(buf)])
	return append(grown, frag...)
}

func readBoundedLine(br *bufio.Reader, scratch []byte, maxLen int) ([]byte, []byte, error) {
	frag, err := br.ReadSlice('\n')
	if len(frag) > maxLen {
		return nil, scratch, errors.New("plugin RPC frame exceeds size limit")
	}
	if !errors.Is(err, bufio.ErrBufferFull) {
		return frag, scratch, err
	}
	buf := scratch[:0]
	if cap(buf) < len(frag) {
		clear(scratch[:cap(scratch)])
		initCap := addBoundedCap(len(frag), len(frag), maxLen)
		buf = make([]byte, 0, initCap)
	}
	buf = append(buf, frag...)
	for {
		frag, err = br.ReadSlice('\n')
		if len(frag) > maxLen-len(buf) {
			return nil, buf, errors.New("plugin RPC frame exceeds size limit")
		}
		buf = appendBoundedScratch(buf, frag, maxLen)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, buf, err
		}
	}
}

func isPureASCII(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

func tryParseFastChunkFrame(line []byte) (idBytes []byte, dataBytes []byte, ok bool) {
	var fields [4]wire.TopLevelField
	count, overflow, valid := wire.ScanTopLevelFields(line, fields[:])
	if !valid || overflow || count < 2 || count > 3 {
		return nil, nil, false
	}
	var (
		hasID    bool
		hasEvent bool
		hasData  bool
	)
	for i := range count {
		f := fields[i]
		if f.HasEscape || f.HasNonASCII {
			return nil, nil, false
		}
		key := line[f.KeyStart+1 : f.KeyEnd-1]
		val := line[f.ValStart:f.ValEnd]
		switch string(key) {
		case "id":
			if hasID || len(val) < 3 || val[0] != '"' || val[len(val)-1] != '"' {
				return nil, nil, false
			}
			inner := val[1 : len(val)-1]
			if bytes.IndexByte(inner, '\\') >= 0 || !isPureASCII(inner) {
				return nil, nil, false
			}
			idBytes = inner
			hasID = true
		case "event":
			if hasEvent || !bytes.Equal(val, chunkEventJSONBytes) {
				return nil, nil, false
			}
			hasEvent = true
		case "data":
			if hasData || len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
				return nil, nil, false
			}
			inner := val[1 : len(val)-1]
			if bytes.IndexByte(inner, '\\') >= 0 {
				return nil, nil, false
			}
			dataBytes = inner
			hasData = true
		default:
			return nil, nil, false
		}
	}
	if !hasID || !hasEvent {
		return nil, nil, false
	}
	return idBytes, dataBytes, true
}

func decodeBase64Bytes(src []byte) ([]byte, error) {
	if len(src) == 0 {
		return []byte{}, nil
	}
	dst := make([]byte, base64.StdEncoding.DecodedLen(len(src)))
	n, err := base64.StdEncoding.Decode(dst, src)
	if err != nil {
		clear(dst)
		return nil, err
	}
	return dst[:n], nil
}

func (p *pluginProc) failDeadAndTerminate() {
	p.mu.Lock()
	p.dead = true
	p.abortQueue = nil
	for id, c := range p.calls {
		close(c.ch)
		delete(p.calls, id)
	}
	for id, f := range p.fetches {
		if !f.headSent {
			f.headSent = true
			close(f.headCh)
		}
		f.finish(errors.New("plugin host process exited"))
		if !f.closed {
			f.closed = true
			close(f.chunks)
		}
		delete(p.fetches, id)
	}
	p.mu.Unlock()
	// external: host.mjs swallows EPIPE on fd 3 and waits for stdin EOF before exiting
	p.terminate()
}

func (p *pluginProc) enqueueAbort(id string, f *pendingFetch) {
	f.sendAbortOnce.Do(func() {
		p.mu.Lock()
		if p.dead {
			p.mu.Unlock()
			return
		}
		if len(p.abortQueue) >= maxQueuedAborts {
			p.mu.Unlock()
			p.failDeadAndTerminate()
			return
		}
		p.abortQueue = append(p.abortQueue, id)
		if !p.abortRunning {
			p.abortRunning = true
			go p.abortLoop()
		}
		p.mu.Unlock()
	})
}

func (p *pluginProc) abortLoop() {
	timeout := p.abortWriteTimeout
	if timeout <= 0 {
		timeout = defaultAbortWriteTimeout
	}
	for {
		p.mu.Lock()
		if p.dead || len(p.abortQueue) == 0 {
			p.abortQueue = nil
			p.abortRunning = false
			p.mu.Unlock()
			return
		}
		id := p.abortQueue[0]
		p.abortQueue[0] = ""
		p.abortQueue = p.abortQueue[1:]
		if len(p.abortQueue) == 0 {
			p.abortQueue = nil
		}
		p.mu.Unlock()

		timer := time.AfterFunc(timeout, p.failDeadAndTerminate)
		err := p.writeJSON(map[string]any{"method": "abort", "params": map[string]any{"id": id}})
		timer.Stop()
		if err != nil {
			p.failDeadAndTerminate()
			p.mu.Lock()
			p.abortRunning = false
			p.mu.Unlock()
			return
		}
	}
}

func (p *pluginProc) cancelFetch(id string, f *pendingFetch, err error) {
	p.mu.Lock()
	delete(p.fetches, id)
	f.finish(err)
	if !f.closed {
		f.closed = true
		close(f.chunks)
	}
	p.mu.Unlock()
	p.enqueueAbort(id, f)
}

func (p *pluginProc) readLoop(r io.ReadCloser) {
	var scratch []byte
	defer func() {
		clear(scratch[:cap(scratch)])
		_ = r.Close()
		p.failDeadAndTerminate()
		if p.cmd != nil {
			_ = p.cmd.Wait()
		}
		close(p.done)
	}()

	br := bufio.NewReaderSize(r, 128<<10)
	for {
		var line []byte
		var err error
		line, scratch, err = readBoundedLine(br, scratch, maxRPCFrameBytes)
		if len(line) > 0 {
			if idBytes, dataBytes, ok := tryParseFastChunkFrame(line); ok {
				decoded, decodeErr := decodeBase64Bytes(dataBytes)
				if !p.dispatchFastChunk(idBytes, decoded, decodeErr) {
					var frame rpcFrame
					if json.Unmarshal(line, &frame) == nil && frame.ID != "" {
						p.dispatch(frame)
					}
				}
			} else {
				var frame rpcFrame
				if json.Unmarshal(line, &frame) == nil && frame.ID != "" {
					p.dispatch(frame)
				}
			}
		}
		if len(scratch) > 0 && br.Buffered() == 0 {
			clear(scratch[:cap(scratch)])
			if cap(scratch) > maxRetainedLineScratch {
				scratch = nil
			} else {
				scratch = scratch[:0]
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *pluginProc) failFetchLocked(id string, f *pendingFetch, err error, abort bool) {
	delete(p.fetches, id)
	sendHeadErr := !f.headSent
	if sendHeadErr {
		f.headSent = true
	}
	f.finish(err)
	if !f.closed {
		f.closed = true
		close(f.chunks)
	}
	p.mu.Unlock()

	if sendHeadErr {
		f.headCh <- rpcFrame{ID: id, Error: &struct {
			Message string `json:"message"`
		}{Message: err.Error()}}
	}
	if abort {
		p.enqueueAbort(id, f)
	}
}

func (p *pluginProc) dispatchChunkLocked(id string, f *pendingFetch, decoded []byte, decodeErr error) {
	if decodeErr != nil {
		clear(decoded)
		p.failFetchLocked(id, f, decodeErr, false)
		return
	}
	f.bytesRead += int64(len(decoded))
	if f.bytesRead > maxFetchResponseBytes {
		clear(decoded)
		p.failFetchLocked(id, f, errors.New("plugin response body exceeded size limit"), true)
		return
	}
	select {
	case f.chunks <- decoded:
		p.mu.Unlock()
	default:
		clear(decoded)
		p.failFetchLocked(id, f, errors.New("plugin response stream consumer too slow"), true)
	}
}

func (p *pluginProc) dispatchFastChunk(idBytes, decoded []byte, decodeErr error) bool {
	p.mu.Lock()
	if _, isCall := p.calls[string(idBytes)]; isCall {
		p.mu.Unlock()
		clear(decoded)
		return false
	}
	f, ok := p.fetches[string(idBytes)]
	if !ok || f.closed {
		p.mu.Unlock()
		clear(decoded)
		return true
	}
	if decodeErr != nil {
		id := string(idBytes)
		clear(decoded)
		p.failFetchLocked(id, f, decodeErr, false)
		return true
	}
	f.bytesRead += int64(len(decoded))
	if f.bytesRead > maxFetchResponseBytes {
		id := string(idBytes)
		clear(decoded)
		p.failFetchLocked(id, f, errors.New("plugin response body exceeded size limit"), true)
		return true
	}
	select {
	case f.chunks <- decoded:
		p.mu.Unlock()
	default:
		id := string(idBytes)
		clear(decoded)
		p.failFetchLocked(id, f, errors.New("plugin response stream consumer too slow"), true)
	}
	return true
}

func (p *pluginProc) dispatch(frame rpcFrame) {
	if frame.Event == "chunk" {
		decoded, decodeErr := base64.StdEncoding.DecodeString(frame.Data)
		p.mu.Lock()
		if c, ok := p.calls[frame.ID]; ok {
			delete(p.calls, frame.ID)
			p.mu.Unlock()
			clear(decoded)
			c.ch <- frame
			return
		}
		f, ok := p.fetches[frame.ID]
		if !ok || f.closed {
			p.mu.Unlock()
			clear(decoded)
			return
		}
		p.dispatchChunkLocked(frame.ID, f, decoded, decodeErr)
		return
	}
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
	delete(p.fetches, frame.ID)
	headAlreadySent := f.headSent
	if !headAlreadySent {
		f.headSent = true
	}
	alreadyClosed := f.closed
	f.triggerAuthSavedLocked(frame.AuthUpdated)
	if frame.Error != nil {
		f.finish(errors.New(frame.Error.Message))
	} else if !headAlreadySent && !alreadyClosed {
		f.finish(errors.New("plugin returned no HTTP response head"))
	}
	if !f.closed {
		f.closed = true
		close(f.chunks)
	}
	p.mu.Unlock()

	if frame.Error != nil {
		if !headAlreadySent {
			f.headCh <- frame
		}
		return
	}
	if !headAlreadySent {
		f.headCh <- rpcFrame{ID: frame.ID, Error: &struct {
			Message string `json:"message"`
		}{Message: "plugin returned no HTTP response head"}}
	}
}

func (p *pluginProc) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	orig := raw
	raw = append(raw, '\n')
	defer func() {
		clear(orig[:cap(orig)])
		clear(raw[:cap(raw)])
	}()
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(raw)
	return err
}

const (
	fetchBodyFieldPrefix = `,"body_base64":"`
	fetchBodyFieldSuffix = `"`
	fetchAuthFieldPrefix = `,"auth":`
	fetchFrameSuffix     = "}}\n"
)

func fetchFrameTailLen(encBodyLen, authLen int) (int, bool) {
	tailNeed := len(fetchFrameSuffix)
	if encBodyLen > 0 {
		bodyFraming := len(fetchBodyFieldPrefix) + len(fetchBodyFieldSuffix)
		if encBodyLen > math.MaxInt-bodyFraming-tailNeed {
			return 0, false
		}
		tailNeed += bodyFraming + encBodyLen
	}
	if authLen > 0 {
		authFraming := len(fetchAuthFieldPrefix)
		if authLen > math.MaxInt-authFraming-tailNeed {
			return 0, false
		}
		tailNeed += authFraming + authLen
	}
	return tailNeed, true
}

func appendBytesScrubOld(dst []byte, s string) []byte {
	old := dst
	dst = append(dst, s...)
	if cap(dst) != cap(old) {
		clear(old[:cap(old)])
	}
	return dst
}

func appendByteScrubOld(dst []byte, b byte) []byte {
	old := dst
	dst = append(dst, b)
	if cap(dst) != cap(old) {
		clear(old[:cap(old)])
	}
	return dst
}

func appendJSONStringScrubOld(dst []byte, s string) []byte {
	old := dst
	dst = wire.AppendJSONString(dst, s)
	if cap(dst) != cap(old) {
		clear(old[:cap(old)])
	}
	return dst
}

func encodeFetchFrame(id string, req FetchRequest) ([]byte, error) {
	if len(req.Body) > (math.MaxInt-2)/4*3 {
		return nil, errors.New("encode fetch body: size overflow")
	}
	var authCompact []byte
	var authTmp []byte
	if len(req.AuthJSON) > 0 {
		trimmedAuth := bytes.TrimSpace(req.AuthJSON)
		if !json.Valid(trimmedAuth) {
			return nil, errors.New("encode fetch auth: invalid JSON")
		}
		if bytes.IndexByte(trimmedAuth, '\n') < 0 && bytes.IndexByte(trimmedAuth, '\r') < 0 {
			authCompact = trimmedAuth
		} else {
			var compactBuf bytes.Buffer
			compactBuf.Grow(len(trimmedAuth))
			if err := json.Compact(&compactBuf, trimmedAuth); err != nil {
				clear(compactBuf.Bytes())
				return nil, fmt.Errorf("encode fetch auth: %w", err)
			}
			authTmp = compactBuf.Bytes()
			authCompact = authTmp
		}
	}
	defer func() {
		clear(authTmp[:cap(authTmp)])
	}()

	encBodyLen := 0
	b64Prealloc := 0
	if len(req.Body) > 0 {
		encBodyLen = base64.StdEncoding.EncodedLen(len(req.Body))
		if encBodyLen > maxFetchFramePrealloc {
			b64Prealloc = maxFetchFramePrealloc
		} else {
			b64Prealloc = encBodyLen
		}
	}

	capEst := 256
	capEst = addBoundedCap(capEst, len(id), maxFetchFramePrealloc)
	capEst = addBoundedCap(capEst, len(req.ProviderID), maxFetchFramePrealloc)
	capEst = addBoundedCap(capEst, len(req.AccountKey), maxFetchFramePrealloc)
	capEst = addBoundedCap(capEst, len(req.Model), maxFetchFramePrealloc)
	capEst = addBoundedCap(capEst, len(req.NPM), maxFetchFramePrealloc)
	capEst = addBoundedCap(capEst, len(req.URL), maxFetchFramePrealloc)
	capEst = addBoundedCap(capEst, len(req.Method), maxFetchFramePrealloc)
	capEst = addBoundedCap(capEst, len(req.SessionID), maxFetchFramePrealloc)
	for k, v := range req.Headers {
		capEst = addBoundedCap(capEst, len(k), maxFetchFramePrealloc)
		capEst = addBoundedCap(capEst, len(v), maxFetchFramePrealloc)
		capEst = addBoundedCap(capEst, 8, maxFetchFramePrealloc)
	}
	for k := range req.Options {
		capEst = addBoundedCap(capEst, len(k), maxFetchFramePrealloc)
		capEst = addBoundedCap(capEst, 10, maxFetchFramePrealloc)
	}
	if b64Prealloc > 0 {
		capEst = addBoundedCap(capEst, b64Prealloc, maxFetchFramePrealloc)
		capEst = addBoundedCap(capEst, len(fetchBodyFieldPrefix)+len(fetchBodyFieldSuffix), maxFetchFramePrealloc)
	}
	if len(authCompact) > 0 {
		capEst = addBoundedCap(capEst, len(authCompact), maxFetchFramePrealloc)
		capEst = addBoundedCap(capEst, len(fetchAuthFieldPrefix), maxFetchFramePrealloc)
	}
	capEst = addBoundedCap(capEst, len(fetchFrameSuffix), maxFetchFramePrealloc)

	buf := make([]byte, 0, capEst)
	buf = appendBytesScrubOld(buf, `{"id":`)
	buf = appendJSONStringScrubOld(buf, id)
	buf = appendBytesScrubOld(buf, `,"method":"fetch","params":{"provider_id":`)
	buf = appendJSONStringScrubOld(buf, req.ProviderID)
	buf = appendBytesScrubOld(buf, `,"account_key":`)
	buf = appendJSONStringScrubOld(buf, req.AccountKey)
	buf = appendBytesScrubOld(buf, `,"model":`)
	buf = appendJSONStringScrubOld(buf, req.Model)
	buf = appendBytesScrubOld(buf, `,"npm":`)
	buf = appendJSONStringScrubOld(buf, req.NPM)
	buf = appendBytesScrubOld(buf, `,"url":`)
	buf = appendJSONStringScrubOld(buf, req.URL)
	buf = appendBytesScrubOld(buf, `,"method":`)
	buf = appendJSONStringScrubOld(buf, req.Method)
	buf = appendBytesScrubOld(buf, `,"headers":`)
	if req.Headers == nil {
		buf = appendBytesScrubOld(buf, "null")
	} else {
		buf = appendByteScrubOld(buf, '{')
		first := true
		for k, v := range req.Headers {
			if !first {
				buf = appendByteScrubOld(buf, ',')
			}
			first = false
			buf = appendJSONStringScrubOld(buf, k)
			buf = appendByteScrubOld(buf, ':')
			buf = appendJSONStringScrubOld(buf, v)
		}
		buf = appendByteScrubOld(buf, '}')
	}
	buf = appendBytesScrubOld(buf, `,"options":`)
	if req.Options == nil {
		buf = appendBytesScrubOld(buf, "null")
	} else {
		buf = appendByteScrubOld(buf, '{')
		first := true
		for k, v := range req.Options {
			if !first {
				buf = appendByteScrubOld(buf, ',')
			}
			first = false
			buf = appendJSONStringScrubOld(buf, k)
			if v {
				buf = appendBytesScrubOld(buf, ":true")
			} else {
				buf = appendBytesScrubOld(buf, ":false")
			}
		}
		buf = appendByteScrubOld(buf, '}')
	}
	buf = appendBytesScrubOld(buf, `,"session_id":`)
	buf = appendJSONStringScrubOld(buf, req.SessionID)

	tailNeed, ok := fetchFrameTailLen(encBodyLen, len(authCompact))
	if !ok || tailNeed > math.MaxInt-len(buf) {
		clear(buf[:cap(buf)])
		return nil, errors.New("encode fetch frame: size overflow")
	}
	if cap(buf)-len(buf) < tailNeed {
		newCap := addBoundedCap(len(buf), tailNeed, math.MaxInt)
		grown := make([]byte, len(buf), newCap)
		copy(grown, buf)
		clear(buf[:cap(buf)])
		buf = grown
	}

	if encBodyLen > 0 {
		buf = appendBytesScrubOld(buf, fetchBodyFieldPrefix)
		start := len(buf)
		buf = buf[:start+encBodyLen]
		base64.StdEncoding.Encode(buf[start:], req.Body)
		buf = appendBytesScrubOld(buf, fetchBodyFieldSuffix)
	}
	if len(authCompact) > 0 {
		buf = appendBytesScrubOld(buf, fetchAuthFieldPrefix)
		old := buf
		buf = append(buf, authCompact...)
		if cap(buf) != cap(old) {
			clear(old[:cap(old)])
		}
	}
	buf = appendBytesScrubOld(buf, fetchFrameSuffix)
	return buf, nil
}

func (p *pluginProc) writeFetchFrame(id string, req FetchRequest) error {
	buf, err := encodeFetchFrame(id, req)
	if err != nil {
		clear(buf[:cap(buf)])
		return err
	}
	defer func() {
		clear(buf[:cap(buf)])
	}()
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, err = p.stdin.Write(buf)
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

	if err := p.writeFetchFrame(id, req); err != nil {
		p.mu.Lock()
		delete(p.fetches, id)
		pf.finish(err)
		if !pf.closed {
			pf.closed = true
			close(pf.chunks)
		}
		p.mu.Unlock()
		return nil, err
	}

	stopCancel := context.AfterFunc(ctx, func() {
		p.cancelFetch(id, pf, ctx.Err())
	})

	select {
	case <-ctx.Done():
		stopCancel()
		p.cancelFetch(id, pf, ctx.Err())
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
			p.cancelFetch(id, pf, errors.New("response body closed"))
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
