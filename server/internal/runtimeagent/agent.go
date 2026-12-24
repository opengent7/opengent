package runtimeagent

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
	"github.com/opengent7/opengent/server/internal/snapshot"
)

type Config struct {
	ForwardAddr          string
	ControlAddr          string
	RuntimeAddr          string
	CA                   *x509.Certificate
	Init                 InitClient
	Version              string
	Logger               *slog.Logger
	AgentUID             int
	ProcRoot             string
	EgressProxy          string
	ObjectProxy          string
	AgentProxy           string
	ModelAddr            string
	CredentialEndpoint   string
	CredentialServerName string
	AgentPackagesRoot    string
	ManifestPath         string
	RealBinDir           string
}

type Agent struct {
	cfg      Config
	activity *activityReader
	drain    *drainer
	access   *accessManager
	tls      *tls.Config
	fwd      net.Listener
	ctl      net.Listener
	mdl      net.Listener
	http     *http.Server

	applyMu              sync.Mutex
	runEnv               map[string]string
	baseEnv              map[string]string
	pkgEnv               map[string]string
	modelSubstituted     bool
	capEnvKeys           map[string]struct{}
	provider             *capsync.CodexProvider
	capBaseline          *capabilityBaseline
	applied              *ConfigRequest
	appliedOrigACP       []adapter.ACPAgent
	appliedFiles         []oginit.File
	appliedPlan          capsync.Plan
	hasAppliedPlan       bool
	appliedManagedPolicy string
	appliedProjection    *domain.ManagedProjection
	failedProjection     *domain.PolicyReceipt
	failedCLIInstall     *ConfigRequest
	trimmedSettings      string

	jobs snapshotJobs

	identity atomic.Pointer[Identity]

	acp           atomic.Pointer[[]ACPAgentStatus]
	cliOverrides  atomic.Pointer[[]ACPAgentStatus]
	agentPackages atomic.Pointer[[]AgentPackageStatus]

	manifest      *domain.RuntimeManifest
	manifestError string

	idePort      atomic.Int32
	previewMu    sync.Mutex
	previewConns map[int]int

	objOnce sync.Once
	objHTTP *http.Client
}

func (a *Agent) SetIdentity(id *Identity) {
	a.identity.Store(id)
	if id != nil {
		id.bindAgent(a)
	}
}

func (a *Agent) ClearIdentity() { a.identity.Store(nil) }

func (a *Agent) activeIdentity(now time.Time) *Identity {
	id := a.identity.Load()
	if id == nil {
		return nil
	}
	crt, err := id.Certificate()
	if err != nil || crt == nil || crt.Leaf == nil || !now.Before(crt.Leaf.NotAfter) {
		return nil
	}
	return id
}

func New(cfg Config) (*Agent, error) {
	if cfg.CA == nil {
		return nil, errors.New("platform CA is required")
	}
	cert, err := selfSigned()
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(cfg.CA)
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	reader := &activityReader{
		init: cfg.Init, runtimeAddr: cfg.RuntimeAddr, procRoot: cfg.ProcRoot, agentUID: max(cfg.AgentUID, -1),
		cpuSampleWindow: defaultCPUSampleWindow,
		client:          oginit.NewT3LoopbackClient(5 * time.Second),
	}
	drain := &drainer{
		init: cfg.Init, runtimeAddr: cfg.RuntimeAddr, timeout: DrainTimeout,
		client: oginit.NewT3LoopbackClient(DrainTimeout + 10*time.Second),
	}
	access := newAccessManager(cfg.Init, cfg.RuntimeAddr)
	manifest, manifestErrCode, manifestErr := loadRuntimeManifest(cfg.ManifestPath)
	if manifestErr != nil && cfg.Logger != nil {
		cfg.Logger.Warn("ignore invalid runtime manifest", "error_class", manifestErrCode, "error", manifestErr)
	}
	return &Agent{cfg: cfg, activity: reader, drain: drain, access: access, manifest: manifest, manifestError: manifestErrCode, tls: &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool,
	}}, nil
}

func (a *Agent) Listen() error {
	var err error
	fwd := a.tls.Clone()
	fwd.NextProtos = []string{PreviewALPN}
	if a.fwd, err = tls.Listen("tcp", a.cfg.ForwardAddr, fwd); err != nil {
		return fmt.Errorf("listen forward %s: %w", a.cfg.ForwardAddr, err)
	}
	if a.ctl, err = tls.Listen("tcp", a.cfg.ControlAddr, a.tls); err != nil {
		_ = a.fwd.Close()
		return fmt.Errorf("listen control %s: %w", a.cfg.ControlAddr, err)
	}
	if a.cfg.CredentialEndpoint != "" && a.cfg.ModelAddr != "" {
		if a.mdl, err = net.Listen("tcp", a.cfg.ModelAddr); err != nil {
			_ = a.fwd.Close()
			_ = a.ctl.Close()
			return fmt.Errorf("listen model endpoint %s: %w", a.cfg.ModelAddr, err)
		}
	}
	return nil
}

func (a *Agent) Addrs() (forward, control string) {
	return a.fwd.Addr().String(), a.ctl.Addr().String()
}

func (a *Agent) Serve(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /v1/config", a.platformOnly(a.putConfig))
	mux.HandleFunc("PUT /v1/capabilities", a.platformOnly(a.putCapabilities))
	mux.HandleFunc("POST "+capabilityRevocationPath, a.platformOnly(a.revokeCapabilities))
	mux.HandleFunc("PUT /v1/models", a.platformOnly(a.putModels))
	mux.HandleFunc("GET /v1/selfcheck", a.platformOnly(a.selfCheck))
	mux.HandleFunc("POST /v1/run-verify", a.platformOnly(a.runVerify))
	mux.HandleFunc("GET /v1/logs", a.platformOnly(a.logs))
	mux.HandleFunc("POST /v1/pairing", a.platformOnly(a.issuePairing))
	mux.HandleFunc("POST /v1/pairing:abort", a.platformOnly(a.abortPairing))
	mux.HandleFunc("POST /v1/sessions:revoke", a.platformOnly(a.revokeSessions))
	mux.HandleFunc("GET /v1/status", a.status)
	mux.HandleFunc("GET /v1/activity", a.platformOnly(a.getActivity))
	mux.HandleFunc("POST /v1/drain", a.platformOnly(a.drainRuntime))
	mux.HandleFunc("POST /v1/drain-if-idle", a.platformOnly(a.drainIfIdleRuntime))
	mux.HandleFunc("DELETE /v1/drain", a.platformOnly(a.undrainRuntime))
	mux.HandleFunc("POST /v1/ide", a.platformOnly(a.startIDE))
	mux.HandleFunc("POST /v1/snapshot", a.platformOnly(a.startSnapshot))
	mux.HandleFunc("GET /v1/snapshot", a.platformOnly(a.jobStatus("snapshot")))
	mux.HandleFunc("POST /v1/restore", a.platformOnly(a.startRestore))
	mux.HandleFunc("GET /v1/restore", a.platformOnly(a.jobStatus("restore")))
	a.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	errc := make(chan error, 3)
	go func() { errc <- a.http.Serve(a.ctl) }()
	go func() { errc <- a.forward(ctx) }()
	var model *http.Server
	if a.mdl != nil {
		model = &http.Server{Handler: &modelProxy{a: a}, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		go func() { errc <- model.Serve(a.mdl) }()
	}
	a.cfg.Logger.Info("runtime agent listening", "forward", a.fwd.Addr().String(), "control", a.ctl.Addr().String())
	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			return err
		}
	}
	_ = a.fwd.Close()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if model != nil {
		_ = model.Shutdown(sctx)
	}
	return a.http.Shutdown(sctx)
}

var runtimePipeBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

func (a *Agent) forward(ctx context.Context) error {
	var tempDelay time.Duration
	for {
		c, err := a.fwd.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay = min(tempDelay*2, time.Second)
			}
			if a.cfg.Logger != nil {
				a.cfg.Logger.Warn("forward listener accept error, retrying", "error", err, "delay", tempDelay)
			}
			timer := time.NewTimer(tempDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		tempDelay = 0
		go a.pipe(ctx, c)
	}
}

func (a *Agent) pipe(ctx context.Context, c net.Conn) {
	defer func() { _ = c.Close() }()
	target := a.cfg.RuntimeAddr
	if tc, ok := c.(*tls.Conn); ok {
		hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			return
		}
		if cs := tc.ConnectionState(); cs.NegotiatedProtocol == PreviewALPN {
			if target, err = a.previewTarget(cs); err != nil {
				a.cfg.Logger.Warn("preview refused", "error", err)
				return
			}
			port := addrPort(target)
			if a.drain.isDraining() {
				a.syncIDEPort(ctx)
			}
			if idePort := int(a.idePort.Load()); idePort != 0 && port == idePort && a.drain.isDraining() {
				a.cfg.Logger.Info("refusing new IDE preview connection while runtime is draining", "port", port)
				return
			}
			defer a.trackPreview(port)()
		}
	}
	var d net.Dialer
	up, err := d.DialContext(ctx, "tcp", target)
	if err != nil {
		if target != a.cfg.RuntimeAddr {
			a.cfg.Logger.Debug("preview target is not listening", "error", err)
			return
		}
		a.cfg.Logger.Warn("runtime is not reachable", "error", err)
		return
	}
	defer func() { _ = up.Close() }()
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		bufp := runtimePipeBufPool.Get().(*[]byte)
		defer runtimePipeBufPool.Put(bufp)
		_, _ = io.CopyBuffer(dst, src, *bufp)
		done <- struct{}{}
	}
	go cp(up, c)
	go cp(c, up)
	var finished int
	select {
	case <-done:
		finished = 1
	case <-ctx.Done():
	}
	_ = c.Close()
	_ = up.Close()
	for finished < 2 {
		<-done
		finished++
	}
}

func (a *Agent) platformOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isPlatformClient(r.TLS) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "platform client certificate required"})
			return
		}
		h(w, r)
	}
}

func isPlatformClient(cs *tls.ConnectionState) bool {
	if cs == nil || len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return false
	}
	for _, u := range cs.VerifiedChains[0][0].URIs {
		if u.Scheme == "opengent" && u.Host == "platform" && strings.TrimPrefix(u.Path, "/") != "" {
			return true
		}
	}
	return false
}

type ConfigRequest struct {
	PolicyGeneration        int64                   `json:"policy_generation,omitempty"`
	RunOpID                 string                  `json:"run_op_id,omitempty"`
	ConfigSeq               int64                   `json:"config_seq,omitempty"`
	InPlaceIdentityRepair   bool                    `json:"in_place_identity_repair,omitempty"`
	Env                     map[string]string       `json:"env"`
	Files                   []oginit.File           `json:"files"`
	ModelGatewayOnly        bool                    `json:"model_gateway_only,omitempty"`
	ModelGatewayUnavailable bool                    `json:"-"`
	ModelProviders          []adapter.ModelProvider `json:"model_providers,omitempty"`
	DriverPolicyEnforced    bool                    `json:"driver_policy_enforced,omitempty"`
	DriverPolicies          []adapter.DriverPolicy  `json:"driver_policies,omitempty"`
	ManagedPolicy           bool                    `json:"managed_policy,omitempty"`
	TenantT3Policy          json.RawMessage         `json:"tenant_t3_policy,omitempty"`
	EntryModelEnv           bool                    `json:"entry_model_env,omitempty"`
	ModelBaseURL            string                  `json:"-"`
	PersonalLoginDrivers    []string                `json:"personal_login_drivers,omitempty"`
	Secrets                 []Secret                `json:"secrets,omitempty"`
	T3SecretStoreKey        string                  `json:"t3_secret_store_key,omitempty"`
	Capabilities            *Capabilities           `json:"capabilities,omitempty"`
	ACPAgents               []adapter.ACPAgent      `json:"acp_agents,omitempty"`
	CLIOverrides            []adapter.CLIOverride   `json:"cli_overrides,omitempty"`
	PreserveCLIOverrides    bool                    `json:"preserve_cli_overrides,omitempty"`
	AgentPackages           []AgentPackage          `json:"agent_packages,omitempty"`
	AgentPackageSkips       []AgentPackageSkip      `json:"-"`
	AllowWarm               bool                    `json:"allow_warm,omitempty"`
	InstalledCLIs           map[string]bool         `json:"-"`
	ImageCLIVersions        map[string]string       `json:"-"`
}

const MaxConfigBytes = 160 << 20

type SyncResult struct {
	PolicyReceipt           *domain.PolicyReceipt    `json:"policy_receipt,omitempty"`
	RestartRequired         bool                     `json:"restart_required"`
	SecurityRestartRequired bool                     `json:"security_restart_required,omitempty"`
	ModelsTrimmed           bool                     `json:"models_trimmed,omitempty"`
	Warm                    bool                     `json:"warm,omitempty"`
	EffectiveRunOpID        string                   `json:"effective_run_op_id,omitempty"`
	AppliedPolicyRunOpID    string                   `json:"applied_policy_run_op_id,omitempty"`
	ManagedPolicyDigest     string                   `json:"managed_policy_digest,omitempty"`
	DrainHeld               bool                     `json:"drain_held,omitempty"`
	OgInitBootEpoch         string                   `json:"og_init_boot_epoch,omitempty"`
	ObservedConfigSeq       int64                    `json:"observed_config_seq,omitempty"`
	CurrentProcessBootID    int64                    `json:"current_process_boot_id,omitempty"`
	Warnings                []string                 `json:"warnings,omitempty"`
	Removed                 []string                 `json:"removed,omitempty"`
	ScrubbedSubscriptions   []string                 `json:"scrubbed_subscriptions,omitempty"`
	ACPAgents               []ACPAgentStatus         `json:"acp_agents,omitempty"`
	CLIOverrides            []ACPAgentStatus         `json:"cli_overrides,omitempty"`
	AgentPackages           []AgentPackageStatus     `json:"agent_packages,omitempty"`
	Manifest                *domain.RuntimeManifest  `json:"manifest,omitempty"`
	ManifestError           string                   `json:"manifest_error,omitempty"`
	Timings                 *oginit.ConfigureTimings `json:"timings,omitempty"`
}

func writeSyncError(w http.ResponseWriter, err error, res SyncResult) {
	writeJSON(w, http.StatusUnprocessableEntity, struct {
		SyncResult
		Error string `json:"error"`
	}{SyncResult: res, Error: err.Error()})
}

type Secret struct {
	FileName string `json:"file_name"`
	EnvName  string `json:"env_name,omitempty"`
	Value    string `json:"value"`
}

func (a *Agent) buildStartRuntimeRequest(req ConfigRequest, pkgEnv map[string]string, substituted, mcpProxied bool, baselineNonce string) (oginit.Request, Expanded, capabilityBaseline, int, error) {
	ex, err := Expand(req)
	if err != nil {
		return oginit.Request{}, Expanded{}, capabilityBaseline{}, http.StatusBadRequest, err
	}
	a.finalizeProcessEnv(ex.Env, pkgEnv, substituted || mcpProxied || req.EntryModelEnv)
	delete(ex.Env, oginit.EnvT3ReservedPorts)
	secrets := make([]oginit.SecretFile, 0, len(req.Secrets))
	for _, s := range req.Secrets {
		secrets = append(secrets, oginit.SecretFile{Name: s.FileName, Content: s.Value})
	}
	plan, err := json.Marshal(ex.Plan)
	if err != nil {
		return oginit.Request{}, Expanded{}, capabilityBaseline{}, http.StatusInternalServerError, errors.New("encode plan")
	}
	baseline := buildCapabilityBaselineWithNonce(baselineNonce, ex.Env, ex.BaseEnv, pkgEnv, substituted || req.EntryModelEnv, ex.CapEnvKeys, ex.Plan.CodexProvider, true)
	rawBaseline, err := json.Marshal(baseline)
	if err != nil {
		return oginit.Request{}, Expanded{}, capabilityBaseline{}, http.StatusInternalServerError, errors.New("encode capability baseline")
	}
	startReq := oginit.Request{
		ReservedPorts:         a.reservedPreviewPorts(),
		ManagedProjection:     ex.ManagedProjection,
		Op:                    oginit.OpStartRuntime,
		RunOpID:               req.RunOpID,
		ConfigSeq:             req.ConfigSeq,
		InPlaceIdentityRepair: req.InPlaceIdentityRepair,
		Env:                   ex.Env,
		Files:                 ex.Files,
		Secrets:               secrets,
		T3SecretStoreKey:      req.T3SecretStoreKey,
		Capabilities:          plan,
		CapabilityBaseline:    rawBaseline,
		ManagedPolicy:         ex.ManagedPolicy,
		PersonalLoginDrivers:  ex.PersonalLoginDrivers,
	}
	return startReq, ex, baseline, http.StatusOK, nil
}

func (a *Agent) verifyInstallsReadOnly(ctx context.Context, agents []adapter.ACPAgent, overrides []adapter.CLIOverride, preserveCLIs bool) ([]ACPAgentStatus, []ACPAgentStatus, bool) {
	acpInstalls := make([]oginit.ACPInstall, 0, len(agents))
	for _, ag := range agents {
		in, err := acpInstallOf(ag)
		if err != nil {
			return nil, nil, false
		}
		acpInstalls = append(acpInstalls, in)
	}
	cliInstalls := make([]oginit.ACPInstall, 0, len(overrides))
	for _, ov := range overrides {
		in, err := cliOverrideInstallOf(ov)
		if err != nil {
			return nil, nil, false
		}
		cliInstalls = append(cliInstalls, in)
	}
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{
		Op:      oginit.OpVerifyInstalls,
		ACP:     acpInstalls,
		CLI:     cliInstalls,
		SyncCLI: !preserveCLIs,
	})
	if err != nil || resp == nil || !resp.OK || !resp.InstallsMatched {
		return nil, nil, false
	}
	acpByKey := make(map[string]oginit.ACPInstallResult, len(resp.ACP))
	for _, r := range resp.ACP {
		acpByKey[r.Key] = r
	}
	acpStatuses := make([]ACPAgentStatus, 0, len(agents))
	for _, ag := range agents {
		if r, ok := acpByKey[ag.Key]; ok {
			if !r.OK || r.Version != ag.Version {
				return nil, nil, false
			}
			acpStatuses = append(acpStatuses, ACPAgentStatus{Key: ag.Key, Version: ag.Version, State: ACPReady, Cached: true})
		} else {
			acpStatuses = append(acpStatuses, ACPAgentStatus{Key: ag.Key, Version: ag.Version, State: ACPReady, Cached: true})
		}
	}
	cliByKey := cliInstallResults(resp.CLI)
	cliStatuses := make([]ACPAgentStatus, 0, len(overrides))
	for _, ov := range overrides {
		if r := cliByKey[ov.Key]; len(resp.CLI) > 0 && (!r.OK || r.Version != ov.Version) {
			return nil, nil, false
		}
		cliStatuses = append(cliStatuses, ACPAgentStatus{Key: ov.Key, Version: ov.Version, State: ACPReady, Cached: true})
	}
	return acpStatuses, cliStatuses, true
}

func (a *Agent) populateSyncHandshake(res *SyncResult, resp *oginit.Response, canonicalDigest string, expected *domain.ManagedProjection) {
	if canonicalDigest != "" {
		res.ManagedPolicyDigest = canonicalDigest
	}
	if resp == nil {
		return
	}
	res.Warm = resp.Warm
	res.EffectiveRunOpID = resp.EffectiveRunOpID
	res.AppliedPolicyRunOpID = resp.AppliedPolicyRunOpID
	res.DrainHeld = resp.Drain != nil && resp.Drain.StillHeld
	res.OgInitBootEpoch = resp.OgInitBootEpoch
	res.ObservedConfigSeq = resp.ObservedConfigSeq
	res.CurrentProcessBootID = resp.CurrentProcessBootID
	if failed := a.recordProjectionFailure(resp, expected); failed != nil {
		res.PolicyReceipt = failed
	}
}

func (a *Agent) recordProjectionFailure(resp *oginit.Response, expected *domain.ManagedProjection) *domain.PolicyReceipt {
	if resp == nil || resp.Stale || resp.PolicyReceipt == nil || resp.PolicyReceipt.Loaded || validateReceiptGeneration(resp.PolicyReceipt, expected) != nil {
		return nil
	}
	failed := *resp.PolicyReceipt
	failed.Failures = slices.Clone(failed.Failures)
	failed.MCPLimitations = slices.Clone(failed.MCPLimitations)
	a.failedProjection = &failed
	return resp.PolicyReceipt
}

func (a *Agent) storeAppliedState(req *ConfigRequest, origACPAgents []adapter.ACPAgent, ex Expanded, baseline capabilityBaseline, pkgEnv map[string]string, substituted bool, acpStatuses, cliStatuses []ACPAgentStatus, pkgStatuses []AgentPackageStatus) {
	a.acp.Store(&acpStatuses)
	a.storeCLIStatuses(req.PreserveCLIOverrides, cliStatuses, pkgStatuses)
	a.failedCLIInstall = nil
	req.PersonalLoginDrivers = ex.PersonalLoginDrivers
	a.runEnv, a.baseEnv, a.pkgEnv, a.modelSubstituted, a.capEnvKeys, a.provider = ex.Env, ex.BaseEnv, pkgEnv, substituted || req.EntryModelEnv, ex.CapEnvKeys, ex.Plan.CodexProvider
	a.capBaseline = &baseline
	a.appliedOrigACP = origACPAgents
	a.appliedPlan, a.hasAppliedPlan = ex.Plan, true
	a.applied, a.appliedFiles, a.appliedManagedPolicy, a.trimmedSettings = req, ex.Files, ex.ManagedPolicyDigest(), ""
	a.appliedProjection = ex.ManagedProjection
	a.failedProjection = nil
}

func (a *Agent) putConfigInPlaceIdentityRepair(w http.ResponseWriter, r *http.Request, req ConfigRequest, requireCLIInstalls bool, totalStart time.Time, timings *oginit.ConfigureTimings) {
	baselineNonce, err := newBaselineNonce()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "build capability baseline"})
		return
	}
	if a.drain != nil {
		unlockDrain, derr := a.drain.acquireOp(r.Context())
		if derr != nil {
			writeJSON(w, http.StatusRequestTimeout, map[string]string{"error": "cancelled waiting for drain lock"})
			return
		}
		defer unlockDrain()
	}
	root := a.cfg.AgentPackagesRoot
	if root == "" {
		root = DefaultAgentPackagesRoot
	}
	pkgEnv, pkgStatuses := checkAgentPackages(root, binaryPlatform(), req.AgentPackages)
	for _, st := range pkgStatuses {
		if st.State != AgentPackageReady {
			a.cfg.Logger.Warn("agent package not available", "agent", st.Key, "version", st.Version, "error", st.Error)
		}
	}

	origProviders := req.ModelProviders
	origCaps := req.Capabilities
	origACPAgents := slices.Clone(req.ACPAgents)

	canTryWarm := true
	var (
		phaseAProviders []adapter.ModelProvider
		phaseACaps      *Capabilities
		substituted     bool
		mcpProxied      bool
		acpStatuses     []ACPAgentStatus
		cliStatuses     []ACPAgentStatus
	)
	phaseAProviders, substituted, err = a.substituteProvidersWithMode(origProviders, true)
	if err != nil {
		if errors.Is(err, errPlaceholderUnavailable) {
			canTryWarm = false
		} else {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
	}
	if canTryWarm {
		phaseACaps, mcpProxied, err = a.substituteMCPCapabilitiesWithMode(origCaps, true)
		if err != nil {
			if errors.Is(err, errPlaceholderUnavailable) {
				canTryWarm = false
			} else {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
		}
	}
	if canTryWarm {
		var matched bool
		acpStatuses, cliStatuses, matched = a.verifyInstallsReadOnly(r.Context(), origACPAgents, req.CLIOverrides, req.PreserveCLIOverrides)
		if !matched {
			canTryWarm = false
		}
	}

	var (
		phaseAReq ConfigRequest
		phaseAEx  Expanded
		phaseABas capabilityBaseline
		startReq  oginit.Request
	)
	if canTryWarm {
		phaseAReq = req
		phaseAReq.ModelProviders = phaseAProviders
		phaseAReq.Capabilities = phaseACaps
		phaseAReq.ACPAgents = slices.Clone(origACPAgents)
		if !a.prepareCLIInstalls(w, r, &phaseAReq, requireCLIInstalls, cliStatuses, pkgStatuses) {
			return
		}
		var statusCode int
		startReq, phaseAEx, phaseABas, statusCode, err = a.buildStartRuntimeRequest(phaseAReq, pkgEnv, substituted, mcpProxied, baselineNonce)
		if err != nil {
			writeJSON(w, statusCode, map[string]string{"error": err.Error()})
			return
		}
		startReq.InPlaceIdentityRepair = true
		startReq.AllowWarm = true
		startReq.WarmOrReserveOnly = true
		acpStatuses = markACPConfigured(acpStatuses, phaseAEx.ACPAgents)
	} else {
		startReq = oginit.Request{
			Op:                    oginit.OpStartRuntime,
			RunOpID:               req.RunOpID,
			ConfigSeq:             req.ConfigSeq,
			InPlaceIdentityRepair: true,
			ReserveOnly:           true,
			PolicyGeneration:      req.PolicyGeneration,
		}
	}

	resp, err := a.cfg.Init.Do(r.Context(), startReq)
	if err != nil {
		res := SyncResult{Warnings: phaseAEx.Warnings, ACPAgents: acpStatuses, CLIOverrides: cliStatuses, AgentPackages: pkgStatuses}
		timings.TotalMS = oginit.MSPtr(time.Since(totalStart))
		res.Timings = timings
		a.cfg.Logger.Warn("in-place identity repair phase A failed", "error", err)
		writeSyncError(w, err, res)
		return
	}
	if resp == nil || !resp.OK {
		msg := "in-place identity repair failed"
		if resp != nil && resp.Error != "" {
			msg = resp.Error
		}
		res := SyncResult{Warnings: phaseAEx.Warnings, ACPAgents: acpStatuses, CLIOverrides: cliStatuses, AgentPackages: pkgStatuses}
		a.populateSyncHandshake(&res, resp, phaseAEx.ManagedPolicyDigest(), phaseAEx.ManagedProjection)
		timings.TotalMS = oginit.MSPtr(time.Since(totalStart))
		res.Timings = timings
		writeSyncError(w, errors.New(msg), res)
		return
	}
	if resp.Stale {
		a.cfg.Logger.Info("skipped stale in-place identity repair config", "config_seq", req.ConfigSeq)
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime configuration"})
		return
	}

	if canTryWarm && resp.Warm {
		if err := verifyProjectionResponse(resp, phaseAEx.ManagedProjection); err != nil {
			writeSyncError(w, err, SyncResult{RestartRequired: true})
			return
		}
		drainHeld := resp.Drain != nil && resp.Drain.StillHeld
		if a.drain != nil {
			if drainHeld {
				a.drain.setDraining(true)
			} else {
				a.drain.setDraining(false)
			}
		}
		res := SyncResult{
			Warnings:              append(slices.Clone(phaseAEx.Warnings), resp.Warnings...),
			Removed:               slices.Clone(resp.Removed),
			ScrubbedSubscriptions: slices.Clone(resp.ScrubbedSubscriptions),
			ACPAgents:             acpStatuses,
			CLIOverrides:          cliStatuses,
			AgentPackages:         pkgStatuses,
		}
		a.populateSyncHandshake(&res, resp, phaseAEx.ManagedPolicyDigest(), phaseAEx.ManagedProjection)
		res.PolicyReceipt = resp.PolicyReceipt
		if resp.Timings != nil {
			timings.ScrubMS = resp.Timings.ScrubMS
			timings.FilesSecretsMS = resp.Timings.FilesSecretsMS
			timings.CapSyncMS = resp.Timings.CapSyncMS
			timings.StartRuntimeMS = resp.Timings.StartRuntimeMS
		}
		timings.TotalMS = oginit.MSPtr(time.Since(totalStart))
		res.Timings = timings
		a.storeAppliedState(&phaseAReq, origACPAgents, phaseAEx, phaseABas, pkgEnv, substituted, acpStatuses, cliStatuses, pkgStatuses)
		a.logWarnings(res.Warnings)
		a.cfg.Logger.Info("in-place identity repair warm-adopted", "effective_run_op_id", res.EffectiveRunOpID, "drain_held", res.DrainHeld)
		writeJSON(w, http.StatusOK, res)
		return
	}

	resID := resp.ColdStartReservationID
	if resID == "" {
		res := SyncResult{AgentPackages: pkgStatuses}
		timings.TotalMS = oginit.MSPtr(time.Since(totalStart))
		res.Timings = timings
		writeSyncError(w, errors.New("in-place identity repair did not warm-adopt or grant cold-start reservation"), res)
		return
	}
	consumed := false
	defer func() {
		if !consumed {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			_, _ = a.cfg.Init.Do(rctx, oginit.Request{
				Op:                     oginit.OpReleaseColdStart,
				ColdStartReservationID: resID,
			})
		}
	}()

	phaseBProviders, subB, err := a.substituteProvidersWithMode(origProviders, false)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	phaseBCaps, mcpB, err := a.substituteMCPCapabilitiesWithMode(origCaps, false)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	req.ModelProviders = phaseBProviders
	req.Capabilities = phaseBCaps
	acpStart := time.Now()
	req.ACPAgents, acpStatuses = a.installACPAgentsWithReservation(r.Context(), origACPAgents, req.Env, resID)
	timings.ACPInstallMS = oginit.MSPtr(time.Since(acpStart))
	cliStart := time.Now()
	cliStatuses = a.syncCLIOverridesWithReservation(r.Context(), req.CLIOverrides, !req.PreserveCLIOverrides, req.Env, resID)
	timings.CLIOverrideMS = oginit.MSPtr(time.Since(cliStart))
	if !a.prepareCLIInstalls(w, r, &req, requireCLIInstalls, cliStatuses, pkgStatuses) {
		return
	}

	phaseBReq, exB, baseB, statusCode, err := a.buildStartRuntimeRequest(req, pkgEnv, subB, mcpB, baselineNonce)
	if err != nil {
		writeJSON(w, statusCode, map[string]string{"error": err.Error()})
		return
	}
	phaseBReq.InPlaceIdentityRepair = true
	phaseBReq.AllowWarm = false
	phaseBReq.ColdStartReservationID = resID
	acpStatuses = markACPConfigured(acpStatuses, exB.ACPAgents)

	resp, err = a.cfg.Init.Do(r.Context(), phaseBReq)
	res := SyncResult{Warnings: exB.Warnings, ACPAgents: acpStatuses, CLIOverrides: cliStatuses, AgentPackages: pkgStatuses}
	if resp != nil {
		res.Warnings = append(res.Warnings, resp.Warnings...)
		res.Removed = slices.Clone(resp.Removed)
		res.ScrubbedSubscriptions = slices.Clone(resp.ScrubbedSubscriptions)
		if resp.Timings != nil {
			timings.ScrubMS = resp.Timings.ScrubMS
			timings.FilesSecretsMS = resp.Timings.FilesSecretsMS
			timings.CapSyncMS = resp.Timings.CapSyncMS
			timings.StartRuntimeMS = resp.Timings.StartRuntimeMS
		}
	}
	a.populateSyncHandshake(&res, resp, exB.ManagedPolicyDigest(), exB.ManagedProjection)
	timings.TotalMS = oginit.MSPtr(time.Since(totalStart))
	res.Timings = timings
	if err != nil {
		a.cfg.Logger.Warn("in-place identity repair phase B failed", "error", err)
		writeSyncError(w, err, res)
		return
	}
	if resp == nil || !resp.OK {
		msg := "in-place identity repair failed"
		if resp != nil && resp.Error != "" {
			msg = resp.Error
		}
		writeSyncError(w, errors.New(msg), res)
		return
	}
	if resp.Stale {
		a.cfg.Logger.Info("skipped stale in-place identity repair cold start", "config_seq", req.ConfigSeq)
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime configuration"})
		return
	}
	if err := verifyProjectionResponse(resp, exB.ManagedProjection); err != nil {
		writeSyncError(w, err, res)
		return
	}
	res.PolicyReceipt = resp.PolicyReceipt
	consumed = true
	if a.drain != nil {
		a.drain.setDraining(false)
	}
	a.storeAppliedState(&req, origACPAgents, exB, baseB, pkgEnv, subB, acpStatuses, cliStatuses, pkgStatuses)
	a.logWarnings(res.Warnings)
	a.cfg.Logger.Info("in-place identity repair cold-started", "effective_run_op_id", res.EffectiveRunOpID)
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) putConfig(w http.ResponseWriter, r *http.Request) {
	totalStart := time.Now()
	timings := &oginit.ConfigureTimings{}
	var req ConfigRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxConfigBytes)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid config"})
		return
	}
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	if a.staleCLIConfig(req) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime configuration"})
		return
	}
	managedPolicy, statusRunOpID, err := a.resolveInitStatus(r.Context(), req.PolicyGeneration)
	if err != nil {
		a.cfg.Logger.Warn("check managed policy capability", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	if req.PolicyGeneration > 0 && !managedPolicy {
		writeSyncError(w, errProjectionReceiptUnavailable, SyncResult{RestartRequired: true})
		return
	}
	requireCLIInstalls := req.ManagedPolicy || managedPolicy || req.DriverPolicyEnforced || a.failedCLIInstall != nil
	req.ManagedPolicy = managedPolicy
	req.ModelBaseURL = a.modelBaseURL()
	if req.InPlaceIdentityRepair {
		a.putConfigInPlaceIdentityRepair(w, r, req, requireCLIInstalls, totalStart, timings)
		return
	}
	providers, substituted, err := a.substituteProviders(req.ModelProviders)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	req.ModelProviders = providers
	caps, mcpProxied, err := a.substituteMCPCapabilities(req.Capabilities)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	req.Capabilities = caps
	baselineNonce, err := newBaselineNonce()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "build capability baseline"})
		return
	}
	origACPAgents := slices.Clone(req.ACPAgents)
	sameAppliedInstall := a.applied != nil &&
		slices.EqualFunc(origACPAgents, a.appliedOrigACP, equalACPAgent) &&
		req.sameCLIInstalls(a.applied)
	sameRunAdopt := req.RunOpID != "" && req.RunOpID == statusRunOpID
	allowWarm := req.AllowWarm && a.failedCLIInstall == nil && (sameAppliedInstall || (a.applied == nil && sameRunAdopt))
	skipInstallCalls := req.AllowWarm && sameAppliedInstall && len(origACPAgents) == 0 && len(req.CLIOverrides) == 0 && len(a.applied.CLIOverrides) == 0
	var acpStatuses []ACPAgentStatus
	if skipInstallCalls {
		req.ACPAgents = nil
	} else {
		acpStart := time.Now()
		req.ACPAgents, acpStatuses = a.installACPAgents(r.Context(), origACPAgents, req.Env)
		timings.ACPInstallMS = oginit.MSPtr(time.Since(acpStart))
	}
	if _, err := Expand(req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	root := a.cfg.AgentPackagesRoot
	if root == "" {
		root = DefaultAgentPackagesRoot
	}
	pkgEnv, pkgStatuses := checkAgentPackages(root, binaryPlatform(), req.AgentPackages)
	for _, st := range pkgStatuses {
		if st.State != AgentPackageReady {
			a.cfg.Logger.Warn("agent package not available", "agent", st.Key, "version", st.Version, "error", st.Error)
		}
	}
	if a.drain != nil {
		unlockDrain, err := a.drain.acquireOp(r.Context())
		if err != nil {
			writeJSON(w, http.StatusRequestTimeout, map[string]string{"error": "cancelled waiting for drain lock"})
			return
		}
		defer unlockDrain()
	}
	var (
		cliStatuses []ACPAgentStatus
		cliElapsed  time.Duration
		cliSynced   bool
	)
	if !skipInstallCalls {
		cliStart := time.Now()
		cliStatuses = a.syncCLIOverrides(r.Context(), req.CLIOverrides, !req.PreserveCLIOverrides, req.Env)
		cliElapsed += time.Since(cliStart)
		cliSynced = true
	}
	if !a.prepareCLIInstalls(w, r, &req, requireCLIInstalls, cliStatuses, pkgStatuses) {
		return
	}
	startReq, ex, baseline, statusCode, err := a.buildStartRuntimeRequest(req, pkgEnv, substituted, mcpProxied, baselineNonce)
	if err != nil {
		writeJSON(w, statusCode, map[string]string{"error": err.Error()})
		return
	}
	startReq.AllowWarm = allowWarm
	acpStatuses = markACPConfigured(acpStatuses, ex.ACPAgents)
	resp, err := a.cfg.Init.Do(r.Context(), startReq)
	if err == nil && resp != nil && resp.OK && !resp.Stale && !resp.Warm && skipInstallCalls {
		cliStart := time.Now()
		cliStatuses = a.syncCLIOverrides(r.Context(), req.CLIOverrides, !req.PreserveCLIOverrides, req.Env)
		cliElapsed += time.Since(cliStart)
		cliSynced = true
	}
	var warmRemoved, warmScrubbed []string
	if err == nil && resp != nil && resp.OK && !resp.Stale {
		err = verifyProjectionResponse(resp, ex.ManagedProjection)
	}
	if err == nil && resp != nil && resp.OK && !resp.Stale && resp.Warm {
		if werr := a.verifyAndUndrainWarmRuntime(r.Context()); werr != nil {
			a.cfg.Logger.Warn("warm runtime undrain or readiness check failed; falling back to cold restart", "error", werr)
			warmRemoved = slices.Clone(resp.Removed)
			warmScrubbed = slices.Clone(resp.ScrubbedSubscriptions)
			if skipInstallCalls {
				cliStart := time.Now()
				cliStatuses = a.syncCLIOverrides(r.Context(), req.CLIOverrides, !req.PreserveCLIOverrides, req.Env)
				cliElapsed += time.Since(cliStart)
				cliSynced = true
			}
			startReq.AllowWarm = false
			resp, err = a.cfg.Init.Do(r.Context(), startReq)
		}
	}
	if cliSynced {
		timings.CLIOverrideMS = oginit.MSPtr(cliElapsed)
	}
	res := SyncResult{Warnings: ex.Warnings, ACPAgents: acpStatuses, CLIOverrides: cliStatuses, AgentPackages: pkgStatuses}
	if resp != nil {
		res.Warnings = append(res.Warnings, resp.Warnings...)
		res.Removed = mergeUniqueStrings(warmRemoved, resp.Removed)
		res.ScrubbedSubscriptions = mergeUniqueStrings(warmScrubbed, resp.ScrubbedSubscriptions)
		if resp.Timings != nil {
			timings.ScrubMS = resp.Timings.ScrubMS
			timings.FilesSecretsMS = resp.Timings.FilesSecretsMS
			timings.CapSyncMS = resp.Timings.CapSyncMS
			timings.StartRuntimeMS = resp.Timings.StartRuntimeMS
		}
	} else {
		res.Removed = warmRemoved
		res.ScrubbedSubscriptions = warmScrubbed
	}
	a.populateSyncHandshake(&res, resp, ex.ManagedPolicyDigest(), ex.ManagedProjection)
	timings.TotalMS = oginit.MSPtr(time.Since(totalStart))
	res.Timings = timings
	if err != nil {
		a.cfg.Logger.Warn("apply config", "error", err)
		writeSyncError(w, err, res)
		return
	}
	if resp == nil || !resp.OK {
		msg := "apply config failed"
		if resp != nil && resp.Error != "" {
			msg = resp.Error
		}
		writeSyncError(w, errors.New(msg), res)
		return
	}
	if resp.Stale {
		a.cfg.Logger.Info("skipped stale runtime config", "revision", ex.Plan.Revision)
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime configuration"})
		return
	}
	if err := verifyProjectionResponse(resp, ex.ManagedProjection); err != nil {
		writeSyncError(w, err, res)
		return
	}
	res.PolicyReceipt = resp.PolicyReceipt
	if a.drain != nil {
		if res.DrainHeld {
			a.drain.setDraining(true)
		} else {
			a.drain.setDraining(false)
		}
	}
	a.storeAppliedState(&req, origACPAgents, ex, baseline, pkgEnv, substituted, acpStatuses, cliStatuses, pkgStatuses)
	a.logWarnings(res.Warnings)
	a.cfg.Logger.Info("config applied", "env_keys", len(ex.Env), "files", len(ex.Files), "model_providers", len(req.ModelProviders),
		"secrets", len(req.Secrets), "skills", len(ex.Plan.Skills), "mcp", len(ex.Plan.MCP), "plugins", len(ex.Plan.Plugins),
		"acp_agents", len(ex.ACPAgents))
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) storeCLIStatuses(preserve bool, cliStatuses []ACPAgentStatus, pkgStatuses []AgentPackageStatus) []ACPAgentStatus {
	if preserve {
		cliStatuses = mergePreservedCLIOverrides(a.cliOverrides.Load(), cliStatuses)
	}
	a.cliOverrides.Store(&cliStatuses)
	a.agentPackages.Store(&pkgStatuses)
	return cliStatuses
}

func (a *Agent) prepareCLIInstalls(w http.ResponseWriter, r *http.Request, req *ConfigRequest, required bool, cliStatuses []ACPAgentStatus, pkgStatuses []AgentPackageStatus) bool {
	req.InstalledCLIs = a.resolveInstalledCLIs(r.Context(), cliStatuses, pkgStatuses, req.PreserveCLIOverrides)
	if required && hasFailedCLI(req.InstalledCLIs) {
		a.applied, a.runEnv = nil, nil
		a.failedCLIInstall = &ConfigRequest{
			ConfigSeq: req.ConfigSeq, PolicyGeneration: req.PolicyGeneration,
			CLIOverrides: req.CLIOverrides, PreserveCLIOverrides: req.PreserveCLIOverrides, AgentPackages: req.AgentPackages,
		}
		cliStatuses = a.storeCLIStatuses(req.PreserveCLIOverrides, cliStatuses, pkgStatuses)
		writeSyncError(w, errors.New("required CLI installation failed"), SyncResult{
			CLIOverrides: cliStatuses, AgentPackages: pkgStatuses, RestartRequired: true,
		})
		return false
	}
	return true
}

func hasFailedCLI(installed map[string]bool) bool {
	for _, ready := range installed {
		if !ready {
			return true
		}
	}
	return false
}

func InstalledCLIs(versions map[string]string, known bool, cliStatuses []ACPAgentStatus, pkgStatuses []AgentPackageStatus) map[string]bool {
	installed := make(map[string]bool, len(versions)+len(pkgStatuses)+len(cliStatuses))
	for _, st := range pkgStatuses {
		_, duplicate := installed[st.Key]
		installed[st.Key] = !duplicate && st.State == AgentPackageReady
	}
	overrides := make(map[string]bool, len(cliStatuses))
	for _, st := range cliStatuses {
		_, duplicate := overrides[st.Key]
		overrides[st.Key] = !duplicate && st.State == ACPReady
	}
	maps.Copy(installed, overrides)
	addFallback := func(key string) {
		if _, requested := installed[key]; key != "" && !requested {
			installed[key] = true
		}
	}
	if !known {
		if !hasFailedCLI(installed) {
			return nil
		}
		for _, def := range domain.ProviderCatalog() {
			addFallback(def.AgentKey)
		}
		return installed
	}
	for key := range versions {
		addFallback(key)
	}
	return installed
}

func (a *Agent) resolveInstalledCLIs(ctx context.Context, cliStatuses []ACPAgentStatus, pkgStatuses []AgentPackageStatus, reusePrevOverrides bool) map[string]bool {
	if reusePrevOverrides {
		cliStatuses = mergePreservedCLIOverrides(a.cliOverrides.Load(), cliStatuses)
	}
	if a.manifest == nil {
		return InstalledCLIs(nil, false, cliStatuses, pkgStatuses)
	}
	installed := InstalledCLIs(a.manifest.CLIs, true, cliStatuses, pkgStatuses)
	if reusePrevOverrides && a.cfg.Init != nil {
		resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpListCLIOverrides})
		if err != nil {
			a.cfg.Logger.Warn("list preserved cli overrides via og-init", "error", err)
		} else if resp != nil && resp.OK {
			for _, key := range resp.InstalledCLIOverrides {
				if _, requested := installed[key]; key != "" && !requested {
					installed[key] = true
				}
			}
		}
	}
	realBinDir := a.cfg.RealBinDir
	if realBinDir == "" {
		realBinDir = "/usr/local/bin"
	}
	for _, def := range domain.ProviderCatalog() {
		if _, known := installed[def.AgentKey]; known || !def.PreinstalledByDefault || def.AgentKey == "" || def.WrapperPath == "" {
			continue
		}
		candidate := filepath.Join(realBinDir, filepath.Base(def.WrapperPath))
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 { //nolint:gosec // 仅探测固定目录与受控 providerCatalog 二进制名
			installed[def.AgentKey] = true
		}
	}
	return installed
}

func (a *Agent) putCapabilities(w http.ResponseWriter, r *http.Request) {
	var caps Capabilities
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxConfigBytes)).Decode(&caps); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid capabilities"})
		return
	}
	subCaps, mcpProxied, err := a.substituteMCPCapabilities(&caps)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	baseline := a.resolveCapabilityBaseline(r.Context())
	if baseline == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the runtime has not been configured yet"})
		return
	}
	res := SyncResult{}
	var runID string
	var seq int64
	if p := a.appliedProjection; p != nil {
		if caps.Revision < p.CapabilityRevision {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime capabilities"})
			return
		}
		next := *a.applied
		next.Capabilities = subCaps
		expanded, err := Expand(next)
		if err != nil {
			writeSyncError(w, err, SyncResult{RestartRequired: true})
			return
		}
		if expanded.ManagedProjection.NormalizedDigest != p.NormalizedDigest || expanded.ManagedPolicyDigest() != a.appliedManagedPolicy {
			writeJSON(w, http.StatusOK, SyncResult{RestartRequired: true, SecurityRestartRequired: true})
			return
		}
		subCaps = authorizedCapabilities(subCaps, p)
		runID, seq = p.RunOpID, p.ConfigSeq
	}
	plan, need, newCapKeys := capabilityPlanAgainstBaseline(subCaps, baseline, mcpProxied, func(format string, args ...any) {
		res.Warnings = append(res.Warnings, fmt.Sprintf(format, args...))
	})
	if baseline.ApplyFinalize {
		a.finalizeProcessEnv(need, baseline.PkgEnv, baseline.ModelSubstituted || mcpProxied)
	}
	res.RestartRequired = baselineNeedsRestart(baseline, need, newCapKeys, mcpProxied)
	if a.appliedProjection != nil {
		if res.RestartRequired || len(res.Warnings) > 0 {
			res.RestartRequired = true
			res.SecurityRestartRequired = true
			writeJSON(w, http.StatusOK, res)
			return
		}
		plan.MCP = nil
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode plan"})
		return
	}
	resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpSyncCapabilities, Capabilities: raw, RunOpID: runID, ConfigSeq: seq})
	if a.appliedProjection != nil {
		a.populateSyncHandshake(&res, resp, a.appliedManagedPolicy, a.appliedProjection)
	}
	if resp != nil {
		res.Warnings = append(res.Warnings, resp.Warnings...)
		res.Removed = resp.Removed
	}
	if err != nil {
		a.cfg.Logger.Warn("sync capabilities", "error", err)
		writeSyncError(w, err, res)
		return
	}
	if resp != nil && resp.Stale {
		a.cfg.Logger.Info("skipped stale capability sync", "revision", plan.Revision)
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime capabilities"})
		return
	}
	if err := verifyProjectionResponse(resp, a.appliedProjection); err != nil {
		writeSyncError(w, err, res)
		return
	}
	res.PolicyReceipt = resp.PolicyReceipt
	a.appliedPlan, a.hasAppliedPlan = plan, true
	a.logWarnings(res.Warnings)
	a.cfg.Logger.Info("capabilities synced", "skills", len(plan.Skills), "mcp", len(plan.MCP), "plugins", len(plan.Plugins),
		"restart_required", res.RestartRequired)
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) resolveCapabilityBaseline(ctx context.Context) *capabilityBaseline {
	if a.failedCLIInstall != nil {
		return nil
	}
	if a.capBaseline != nil {
		return a.capBaseline
	}
	if a.runEnv != nil {
		b, err := buildCapabilityBaseline(a.runEnv, a.baseEnv, a.pkgEnv, a.modelSubstituted, a.capEnvKeys, a.provider, a.applied != nil)
		if err != nil {
			return nil
		}
		return &b
	}
	if a.cfg.Init == nil {
		return nil
	}
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpCapabilityBaseline})
	if err != nil || resp == nil || !resp.OK || len(resp.CapabilityBaseline) == 0 {
		return nil
	}
	var restored capabilityBaseline
	if err := json.Unmarshal(resp.CapabilityBaseline, &restored); err != nil || restored.Nonce == "" {
		return nil
	}
	a.capBaseline = &restored
	return a.capBaseline
}

func (a *Agent) logWarnings(ws []string) {
	for _, w := range ws {
		a.cfg.Logger.Warn("capability sync", "warning", w)
	}
}

func (a *Agent) resolveInitStatus(ctx context.Context, policyGeneration int64) (managedPolicy bool, runOpID string, err error) {
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStatus})
	if err != nil || resp == nil || !resp.OK || resp.Status == nil {
		if err != nil {
			return false, "", fmt.Errorf("check managed policy status: %w", err)
		}
		return false, "", errors.New("check managed policy status: unavailable")
	}
	if resp.IDE != nil && resp.IDE.Running && resp.IDE.Port > 0 && resp.IDE.Port <= 65535 {
		a.idePort.Store(int32(resp.IDE.Port)) //nolint:gosec // 端口在 1–65535
	}
	if policyGeneration > 0 && resp.Status.ManagedProjectionVersion != domain.ManagedProjectionVersion {
		return false, "", errProjectionReceiptUnavailable
	}
	if policyGeneration == 0 && (resp.Status.PolicyReceipt != nil || a.appliedProjection != nil) {
		return false, "", errors.New("managed projection cannot be disabled")
	}
	if resp.Status.ManagedPolicy {
		return true, resp.Status.RunOpID, nil
	}
	if a.manifest != nil && domain.RuntimeSupportsManagedPolicy(a.manifest.Features) {
		return false, "", errors.New("runtime manifest declares managed_policy but og-init reports it unavailable")
	}
	return false, resp.Status.RunOpID, nil
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, v := range list {
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return out
}

type pairingRequest struct {
	Scopes []string `json:"scopes,omitempty"`
	Label  string   `json:"label,omitempty"`
}

func readPairingRequest(w http.ResponseWriter, r *http.Request) (pairingRequest, bool) {
	var req pairingRequest
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err == nil && len(data) == 0 {
		return req, true
	}
	fields, parseErr := oginit.AccessFields(data)
	if err != nil || parseErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return req, false
	}
	for key, value := range fields {
		switch key {
		case "label":
			if json.Unmarshal(value, &req.Label) == nil && oginit.ValidGrantLabel(req.Label) {
				continue
			}
		case "scopes":
			if json.Unmarshal(value, &req.Scopes) == nil && len(req.Scopes) > 0 {
				continue
			}
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid access field"})
		return pairingRequest{}, false
	}
	return req, true
}

func (a *Agent) accessClient() *accessManager {
	if a.access != nil {
		return a.access
	}
	return newAccessManager(a.cfg.Init, a.cfg.RuntimeAddr)
}

func (a *Agent) issuePairing(w http.ResponseWriter, r *http.Request) {
	pr, ok := readPairingRequest(w, r)
	if !ok {
		return
	}
	p, err := a.accessClient().issuePairing(r.Context(), pr.Scopes, pr.Label)
	if err != nil || p == nil {
		a.cfg.Logger.Warn("issue pairing", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "pairing failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": p.ID, "credential": p.Credential, "scopes": p.Scopes, "expires_at": p.ExpiresAt})
}

func (a *Agent) revokeSessions(w http.ResponseWriter, r *http.Request) {
	pr, ok := readPairingRequest(w, r)
	if !ok {
		return
	}
	if len(pr.Scopes) != 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid revocation scope"})
		return
	}
	revoked, err := a.accessClient().revokeSessions(r.Context(), pr.Label)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "revoke failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"revoked": revoked})
}

func (a *Agent) abortPairing(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	fields, parseErr := oginit.AccessFields(data)
	var id string
	if err != nil || parseErr != nil || len(fields) != 1 || json.Unmarshal(fields["id"], &id) != nil || !oginit.ValidPairingID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if err := a.accessClient().abortPairing(r.Context(), id); err != nil {
		if errors.Is(err, ErrAbortPairingUnsupported) {
			writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "abort pairing unsupported"})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "abort pairing failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "aborted": true})
}

func (a *Agent) syncIDEPort(ctx context.Context) {
	if a.idePort.Load() != 0 || a.cfg.Init == nil {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if resp, err := a.cfg.Init.Do(qctx, oginit.Request{Op: oginit.OpStatus}); err == nil && resp != nil && resp.OK && resp.IDE != nil && resp.IDE.Running && resp.IDE.Port > 0 && resp.IDE.Port <= 65535 {
		a.idePort.Store(int32(resp.IDE.Port)) //nolint:gosec // 端口在 1–65535
	}
}

func (a *Agent) getActivity(w http.ResponseWriter, r *http.Request) {
	a.syncIDEPort(r.Context())
	act := a.activity.read(r.Context())
	if port := int(a.idePort.Load()); port != 0 {
		act.IDEConnections = a.previewConnections(port)
	}
	a.activity.recordLocalWork(&act)
	writeJSON(w, http.StatusOK, act)
}

func (a *Agent) trackPreview(port int) func() {
	a.previewMu.Lock()
	if a.previewConns == nil {
		a.previewConns = map[int]int{}
	}
	a.previewConns[port]++
	a.previewMu.Unlock()
	return func() {
		a.previewMu.Lock()
		closedLastIDE := false
		if a.previewConns[port]--; a.previewConns[port] <= 0 {
			delete(a.previewConns, port)
			if idePort := int(a.idePort.Load()); idePort != 0 && port == idePort {
				closedLastIDE = true
			}
		}
		a.previewMu.Unlock()
		if closedLastIDE && a.activity != nil {
			a.activity.noteLocalWorkEnded(time.Now().UTC())
		}
	}
}

func (a *Agent) previewConnections(port int) int {
	a.previewMu.Lock()
	defer a.previewMu.Unlock()
	return a.previewConns[port]
}

type StatusResponse struct {
	ManagedProjectionVersion int                       `json:"managed_projection_version,omitempty"`
	PolicyReceipt            *domain.PolicyReceipt     `json:"policy_receipt,omitempty"`
	Ready                    bool                      `json:"ready"`
	ConfigApplied            bool                      `json:"config_applied,omitempty"`
	RuntimeRunning           bool                      `json:"runtime_running"`
	Restarts                 int                       `json:"restarts"`
	RunRestarts              int                       `json:"run_restarts,omitempty"`
	LastExitCode             *int                      `json:"last_exit_code,omitempty"`
	Version                  string                    `json:"version"`
	Identity                 bool                      `json:"identity"`
	RuntimeIdentityReady     bool                      `json:"runtime_identity_ready,omitempty"`
	SecretInjectionReady     bool                      `json:"secret_injection_ready,omitempty"`
	T3EphemeralReady         bool                      `json:"t3_ephemeral_ready,omitempty"`
	CredentialProxy          string                    `json:"credential_proxy,omitempty"`
	ModelGateway             bool                      `json:"model_gateway,omitempty"`
	MCPGateway               bool                      `json:"mcp_gateway,omitempty"`
	Undrain                  bool                      `json:"undrain,omitempty"`
	DrainRunID               string                    `json:"drain_run_id,omitempty"`
	AppliedPolicyRunOpID     string                    `json:"applied_policy_run_op_id,omitempty"`
	ManagedPolicyDigest      string                    `json:"managed_policy_digest,omitempty"`
	IDEOptions               bool                      `json:"ide_options,omitempty"`
	ManagedPolicy            bool                      `json:"managed_policy,omitempty"`
	ProviderHotReload        bool                      `json:"provider_hot_reload,omitempty"`
	SnapshotFormats          []int                     `json:"snapshot_formats,omitempty"`
	RestoreProtocol          string                    `json:"restore_protocol,omitempty"`
	CrossInstanceSanitize    bool                      `json:"cross_instance_sanitize,omitempty"`
	OgInitBootEpoch          string                    `json:"og_init_boot_epoch,omitempty"`
	ObservedConfigSeq        int64                     `json:"observed_config_seq,omitempty"`
	CurrentProcessBootID     int64                     `json:"current_process_boot_id,omitempty"`
	ObservedProcessBootID    int64                     `json:"observed_process_boot_id,omitempty"`
	ObservedRunOpID          string                    `json:"observed_run_op_id,omitempty"`
	VerifiedMigrationState   string                    `json:"verified_migration_state,omitempty"`
	RecordedMigrations       []oginit.T3MigrationEntry `json:"recorded_migrations,omitempty"`
	WorkspaceDiskBytes       int64                     `json:"workspace_disk_bytes,omitempty"`
	AgentHomeDiskBytes       int64                     `json:"agent_home_disk_bytes,omitempty"`
	ACPAgents                []ACPAgentStatus          `json:"acp_agents,omitempty"`
	CLIOverrides             []ACPAgentStatus          `json:"cli_overrides,omitempty"`
	AgentPackages            []AgentPackageStatus      `json:"agent_packages,omitempty"`
	Manifest                 *domain.RuntimeManifest   `json:"manifest,omitempty"`
	ManifestError            string                    `json:"manifest_error,omitempty"`
}

func (a *Agent) status(w http.ResponseWriter, r *http.Request) {
	a.applyMu.Lock()
	configApplied := a.applied != nil
	appliedManagedPolicy := a.appliedManagedPolicy
	projection := a.appliedProjection
	failedProjection := a.failedProjection
	cliInstallBlocked := a.failedCLIInstall != nil
	clis, pkgs := a.cliOverrides.Load(), a.agentPackages.Load()
	a.applyMu.Unlock()

	out := StatusResponse{
		Version:             a.cfg.Version,
		ConfigApplied:       configApplied,
		ManagedPolicyDigest: appliedManagedPolicy,
		Identity:            a.activeIdentity(time.Now()) != nil,
		CredentialProxy:     a.credentialProxyState(),
		ModelGateway:        a.cfg.CredentialEndpoint != "" && a.mdl != nil,
		MCPGateway:          a.cfg.CredentialEndpoint != "" && a.mdl != nil,
		ProviderHotReload:   a.cfg.CredentialEndpoint != "" && a.mdl != nil,
		Undrain:             true,
		IDEOptions:          true,
		SnapshotFormats:     []int{snapshot.FormatV1, snapshot.FormatV2},
	}
	if acp := a.acp.Load(); acp != nil {
		out.ACPAgents = *acp
	}
	if clis != nil {
		out.CLIOverrides = *clis
	}
	if pkgs != nil {
		out.AgentPackages = *pkgs
	}
	if a.manifest != nil {
		m := a.manifest.Clone()
		out.Manifest = &m
	} else if a.manifestError != "" {
		out.ManifestError = a.manifestError
	}
	if resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpStatus}); err == nil && resp != nil && resp.OK && resp.Status != nil {
		st := resp.Status
		out.RuntimeRunning, out.Restarts, out.DrainRunID = st.RuntimeRunning, st.Restarts, st.RunOpID
		out.RunRestarts = st.RunRestarts
		out.RuntimeIdentityReady = st.RuntimeIdentityReady
		out.SecretInjectionReady = st.SecretInjectionReady
		out.T3EphemeralReady = st.T3EphemeralReady
		out.AppliedPolicyRunOpID = st.AppliedPolicyRunOpID
		out.OgInitBootEpoch = st.OgInitBootEpoch
		out.ObservedConfigSeq = st.ObservedConfigSeq
		out.CurrentProcessBootID = st.CurrentProcessBootID
		out.ObservedProcessBootID = st.ObservedProcessBootID
		out.ObservedRunOpID = st.ObservedRunOpID
		out.VerifiedMigrationState = st.VerifiedMigrationState
		out.RecordedMigrations = slices.Clone(st.RecordedMigrations)
		out.WorkspaceDiskBytes = st.WorkspaceDiskBytes
		out.AgentHomeDiskBytes = st.AgentHomeDiskBytes
		if st.LastExitCode != nil {
			code := *st.LastExitCode
			out.LastExitCode = &code
		}
		if resp.IDE != nil && resp.IDE.Running && resp.IDE.Port > 0 && resp.IDE.Port <= 65535 {
			a.idePort.Store(int32(resp.IDE.Port)) //nolint:gosec // 端口在 1–65535
		}
		out.ManagedPolicy = st.ManagedPolicy
		out.ManagedProjectionVersion = st.ManagedProjectionVersion
		if receipt := st.PolicyReceipt; receipt != nil && receipt.BootEpoch == st.OgInitBootEpoch {
			if !receipt.Loaded && (validateReceiptGeneration(receipt, projection) == nil || reflect.DeepEqual(receipt, failedProjection)) {
				out.PolicyReceipt = receipt
			} else if st.RuntimeRunning && receipt.RunOpID == st.RunOpID && receipt.RunOpID == st.AppliedPolicyRunOpID &&
				receipt.ConfigSeq == st.ObservedConfigSeq && validateProjectionReceipt(receipt, projection) == nil {
				out.PolicyReceipt = receipt
			}
		}
		if _, ok := a.cfg.Init.(VolumeStreamer); ok && st.RestoreProtocol == RestoreProtocolStagedV1 {
			out.RestoreProtocol = RestoreProtocolStagedV1
			if st.CrossInstanceSanitize {
				out.CrossInstanceSanitize = true
			}
		}
	}
	if projection != nil && (out.PolicyReceipt == nil || !out.PolicyReceipt.Loaded) {
		out.ConfigApplied = false
	}
	if cliInstallBlocked {
		out.PolicyReceipt = nil
		out.ManagedPolicyDigest = ""
	} else if out.RuntimeRunning {
		out.Ready = a.runtimeAnswers()
	}
	writeJSON(w, http.StatusOK, out)
}

var readinessProbeTimeout = 2 * time.Second

func (a *Agent) runtimeAnswers() bool {
	c, err := net.DialTimeout("tcp", a.cfg.RuntimeAddr, time.Second)
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(readinessProbeTimeout))
	if _, err := io.WriteString(c, "GET /.well-known/t3/desktop-readiness HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return false
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return false
	}
	status := strings.Fields(line)
	if len(status) < 2 || (status[0] != "HTTP/1.1" && status[0] != "HTTP/1.0") || len(status[1]) != 3 {
		return false
	}
	code, err := strconv.Atoi(status[1])
	return err == nil && code >= 200 && code < 500
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func selfSigned() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "opengent-runtime-agent"},
		NotBefore: time.Now().Add(-5 * time.Minute), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func (a *Agent) logs(w http.ResponseWriter, r *http.Request) {
	tail := 0
	if v := r.URL.Query().Get("tail"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > oginit.LogTailMax {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tail"})
			return
		}
		tail = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpLogs, Tail: tail})
	if err != nil || resp == nil || !resp.OK || resp.Logs == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "logs are not available"})
		return
	}
	writeJSON(w, http.StatusOK, resp.Logs)
}

const SelfCheckTimeout = 80 * time.Second

func (a *Agent) selfCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), SelfCheckTimeout)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpSelfCheck})
	if err != nil || resp == nil || !resp.OK {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "selfcheck failed"})
		return
	}
	writeJSON(w, http.StatusOK, resp.Checks)
}

func equalACPAgent(a, b adapter.ACPAgent) bool {
	return reflect.DeepEqual(a, b)
}

func equalCLIOverride(a, b adapter.CLIOverride) bool {
	return reflect.DeepEqual(a, b)
}

func (a *Agent) verifyAndUndrainWarmRuntime(ctx context.Context) error {
	if a.drain != nil {
		if err := a.drain.undrainLocked(ctx); err != nil {
			return err
		}
	}
	if !a.runtimeAnswers() {
		return errors.New("warm runtime did not answer readiness probe")
	}
	return nil
}
