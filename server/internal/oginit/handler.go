package oginit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

type Runtime interface {
	Start(env map[string]string, prelaunch []File) error
	Stop()
	Status() Status
}

type Agent interface {
	SelfCheck(ctx context.Context) ([]Check, error)
	WriteFiles(ctx context.Context, files []File) error
	WriteSecrets(ctx context.Context, files []SecretFile) error
	SyncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error)
	IssuePairing(ctx context.Context, scopes []string, label string) (*Pairing, error)
	RevokeSessions(ctx context.Context, label string) (int, error)
	IssueSession(ctx context.Context, scopes []string, ttl, label string) (string, error)
	SignalProviderReload(ctx context.Context, revision int64) error
	PackVolumes(ctx context.Context, w io.Writer, format int) error
	UnpackVolumes(ctx context.Context, r io.Reader, format int) error
	NextScheduledRun(ctx context.Context) (*time.Time, error)
	InstallACP(ctx context.Context, in []ACPInstall, env map[string]string) []ACPInstallResult
	InstallCLI(ctx context.Context, in []ACPInstall, sync bool, env map[string]string) []ACPInstallResult
	ListCLIOverrides(ctx context.Context) ([]string, error)
	ScrubSubscriptions(ctx context.Context, dryRun bool, allowDrivers []string) ([]string, error)
}

type EphemeralKeyWriter interface {
	WriteT3EphemeralKey(ctx context.Context, key string) error
}

type CrossInstanceSecretSanitizer interface {
	SanitizeCrossInstanceSecrets(ctx context.Context) error
}

type ColdStartReservationRuntime interface {
	AcquireQuiescentColdStart(idleTimeout time.Duration) (string, bool)
	EnterColdStartReservation(ctx context.Context, id string, idleTimeout time.Duration) (context.Context, func(), error)
	ReleaseColdStart(id string) bool
	BeginUnreservedMutation() (func(), error)
	StartFromQuiescentReservation(id string, env map[string]string, prelaunch []File) error
}

type ProcessBootRuntime interface {
	CurrentBootID() int64
	QuiescentStoppedBootID() (int64, bool)
}

type InstallVerifier interface {
	VerifyInstalls(ctx context.Context, acp, cli []ACPInstall, syncCLI bool) (bool, error)
}

type PairingAborter interface {
	AbortPairing(ctx context.Context, pairingID string) error
}

type DiskUsageReader interface {
	DiskUsage(ctx context.Context) (workspaceBytes, agentHomeBytes int64, err error)
}

type T3MigrationReader interface {
	ReadT3Migrations(ctx context.Context) ([]T3MigrationEntry, error)
}

type t3MigrationDBPathProvider interface {
	T3MigrationDBPath() string
}

type t3MigrationCredentialsProvider interface {
	T3MigrationCredentials() (uid, gid uint32)
}

type agentHomeProvider interface {
	agentHomeDir() string
}

type prewrittenPrelaunchRuntime interface {
	StartWithPrewrittenPrelaunch(env map[string]string, prelaunch []File) error
	StartFromQuiescentReservationWithPrewrittenPrelaunch(id string, env map[string]string, prelaunch []File) error
}

type fileStatKey struct {
	exists      bool
	dev         uint64
	ino         uint64
	size        int64
	modTimeSec  int64
	modTimeNsec int64
	chgTimeSec  int64
	chgTimeNsec int64
	mode        uint32
	uid         uint32
	gid         uint32
}

type t3MigrationCacheKey struct {
	bootID    int64
	dbPath    string
	uid       uint32
	gid       uint32
	ancestors [sha256.Size]byte
	db        fileStatKey
	wal       fileStatKey
	shm       fileStatKey
}

type t3MigrationCache struct {
	valid     bool
	postReady bool
	cachedAt  time.Time
	key       t3MigrationCacheKey
	entries   []T3MigrationEntry
}

type PeerUID func(conn net.Conn) (uint32, error)

const (
	defaultDiskUsageTTL         = 30 * time.Second
	defaultDiskUsageErrCooldown = 2 * time.Second
	maxDiskUsageErrBackoff      = 5 * time.Minute
	diskUsageDutyCycleFactor    = 20
	diskUsageRefreshTimeout     = 10 * time.Second
	postReadyMigrationCacheTTL  = 60 * time.Second
)

type Server struct {
	Runtime                     Runtime
	Agent                       Agent
	IDE                         IDE
	Logs                        *LogRing
	PeerUID                     PeerUID
	AllowedUID                  uint32
	Logger                      *slog.Logger
	ManagedPolicyPath           string
	ManagedPolicyLinkPath       string
	ManagedProjectionPath       string
	RuntimeStateDir             string
	RuntimeUID                  uint32
	RuntimeGID                  uint32
	SecretsDir                  string
	SecretsUID                  uint32
	SecretsGID                  uint32
	EphemeralDir                string
	EphemeralUID                uint32
	EphemeralGID                uint32
	VerifyDir                   func(dir string, uid, gid uint32) error
	VerifyEphemeral             func(dir string, uid, gid uint32) error
	ColdStartReservationTimeout time.Duration
	RuntimeReady                func(ctx context.Context) bool
	DiskUsageTTL                time.Duration

	bootEpochOnce           sync.Once
	bootEpochVal            string
	lastConfigSeq           atomic.Int64
	applyMu                 sync.Mutex
	latestRevision          int64
	appliedPlan             string
	drain                   DrainTracker
	baselineMu              sync.Mutex
	capabilityBaseline      json.RawMessage
	policyMu                sync.Mutex
	policyApplied           bool
	projection              *domain.ManagedProjection
	projectionJSON          []byte
	projectionReceipt       *domain.PolicyReceipt
	projectionPending       *domain.PolicyReceipt
	revokedProjection       *projectionRevocation
	projectionInputDigest   [sha256.Size]byte
	projectionProcessBootID int64
	projectionRestarts      int
	projectionPolicyDigest  string
	personalLoginDrivers    []string
	appliedPolicyRunOpID    string
	lastMigrationRunOpID    string
	verifyDirWithSnap       func(dir string, uid, gid uint32, snap *tmpfsProcSnapshot) error
	warmMu                  sync.Mutex
	lastWarmDigest          string
	lastWarmRestarts        int
	lastWarmRunOpID         string
	lastWarmRemoved         []string
	lastWarmScrubbed        []string
	revokeMu                sync.Mutex
	diskMu                  sync.Mutex
	diskShuttingDown        bool
	diskCancel              context.CancelFunc
	diskServeDone           <-chan struct{}
	diskWG                  sync.WaitGroup
	diskCached              bool
	diskCachedAt            time.Time
	diskRetryAfter          time.Time
	diskLastElapsed         time.Duration
	diskConsecutiveErr      int
	diskWorkspaceBytes      int64
	diskAgentHomeBytes      int64
	diskRefreshing          bool
	diskNow                 func() time.Time
	migMu                   sync.Mutex
	migCache                t3MigrationCache
	migPathHasACL           func(string) bool
	migNow                  func() time.Time
	migPostReadyTTL         time.Duration
}

func (s *Server) bootEpoch() string {
	s.bootEpochOnce.Do(func() {
		s.bootEpochVal = newPrefixedULID("ogb")
	})
	return s.bootEpochVal
}

func cloneManagedProjection(p *domain.ManagedProjection) *domain.ManagedProjection {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Providers = slices.Clone(p.Providers)
	cp.MCP.Rules = slices.Clone(p.MCP.Rules)
	cp.MCPLimitations = slices.Clone(p.MCPLimitations)
	return &cp
}

func projectionInputDigest(p *domain.ManagedProjection) [sha256.Size]byte {
	raw, _ := json.Marshal(p)
	return sha256.Sum256(raw)
}

func (s *Server) validateProjectionRequest(req Request) error {
	var plan *capabilityPlanInfo
	if req.Op == OpStartRuntime && req.ManagedProjection != nil {
		info := inspectCapabilityPlan(req.Capabilities)
		plan = &info
	}
	return s.validateProjectionRequestWithPlan(req, plan)
}

func (s *Server) validateProjectionRequestWithPlan(req Request, plan *capabilityPlanInfo) error {
	p := req.ManagedProjection
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if err := s.checkProjectionRevocation(req); err != nil {
		return err
	}
	if p == nil {
		if s.projection != nil || s.projectionPending != nil {
			return errors.New("managed projection cannot be disabled")
		}
		return nil
	}
	if req.RunOpID == "" || p.RunOpID != req.RunOpID || p.ConfigSeq != req.ConfigSeq || p.ConfigSeq <= 0 || p.PolicyGeneration <= 0 || len(req.ManagedPolicy) == 0 || !s.managedPolicyAvailable() {
		return errors.New("managed projection does not match request")
	}
	digest, err := domain.ManagedProjectionDigest(p)
	if err != nil || digest != p.NormalizedDigest {
		return errors.New("invalid managed projection digest")
	}
	if req.Op == OpStartRuntime {
		var info capabilityPlanInfo
		if plan != nil {
			info = *plan
		} else {
			info = inspectCapabilityPlan(req.Capabilities)
		}
		if !info.projectionMetaOK || info.revision != p.CapabilityRevision || info.hasMCP {
			return errors.New("managed capability plan does not match projection")
		}
	} else if s.drain.RunOpID() != p.RunOpID || !s.Runtime.Status().RuntimeRunning ||
		s.projectionPolicyDigest != domain.ManagedPolicyDigest(req.ManagedPolicy) || ManagedProjectionRequiresRestart(p, s.projection) {
		return errors.New("managed projection requires a runtime restart")
	}
	for _, prev := range []*domain.PolicyReceipt{s.projectionReceipt, s.projectionPending} {
		if prev == nil {
			continue
		}
		if p.ConfigSeq < prev.ConfigSeq || p.PolicyGeneration < prev.PolicyGeneration || p.CapabilityRevision < prev.CapabilityRevision {
			return errors.New("managed projection is stale")
		}
		if p.ConfigSeq == prev.ConfigSeq && (p.NormalizedDigest != prev.NormalizedDigest || s.projectionInputDigest != projectionInputDigest(p)) {
			return errors.New("managed projection conflicts at the same config sequence")
		}
	}
	return nil
}

func (s *Server) stageManagedProjection(p *domain.ManagedProjection) (func(), error) {
	if p == nil {
		return func() {}, nil
	}
	path := managedProjectionPath(s.ManagedProjectionPath)
	previous, previousErr := loadManagedProjectionFile(path)
	revoked := s.revokedProjection
	if err := writeManagedProjectionFile(path, p); err != nil {
		if revoked != nil {
			_ = writeProjectionRecord(path, revoked)
		}
		return nil, err
	}
	return func() {
		if revoked != nil {
			_ = writeProjectionRecord(path, revoked)
		} else if previousErr == nil {
			_ = writeManagedProjectionFile(path, previous)
		} else {
			_ = os.Remove(path)
		}
	}, nil
}

func (s *Server) markProjectionPending(p *domain.ManagedProjection, reason string) {
	if p == nil {
		return
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	s.projectionPending = pendingProjection(p, s.bootEpoch(), reason)
	s.projectionInputDigest = projectionInputDigest(p)
}

func (s *Server) commitManagedProjection(req Request, observed *projectionObservation) error {
	if req.ManagedProjection == nil {
		return nil
	}
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	st := s.Runtime.Status()
	if observed == nil || !st.RuntimeRunning || observed.processBootID != st.CurrentProcessBootID || observed.restarts != st.Restarts {
		return errProjectionUnconfirmed
	}
	proj := cloneManagedProjection(req.ManagedProjection)
	projJSON, merr := json.Marshal(proj)
	s.projection = proj
	if merr == nil {
		s.projectionJSON = projJSON
		s.projectionInputDigest = sha256.Sum256(projJSON)
	} else {
		s.projectionJSON = nil
		s.projectionInputDigest = projectionInputDigest(req.ManagedProjection)
	}
	s.projectionReceipt = observed.receipt
	s.projectionProcessBootID = observed.processBootID
	s.projectionRestarts = observed.restarts
	s.projectionPolicyDigest = domain.ManagedPolicyDigest(req.ManagedPolicy)
	s.projectionPending = nil
	s.revokedProjection = nil
	s.latestRevision = req.ManagedProjection.CapabilityRevision
	s.lastConfigSeq.Store(req.ConfigSeq)
	return nil
}

func (s *Server) managedProjectionReceipt() *domain.PolicyReceipt {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if s.projectionPending != nil {
		cp := *s.projectionPending
		cp.Failures = slices.Clone(s.projectionPending.Failures)
		cp.MCPLimitations = slices.Clone(s.projectionPending.MCPLimitations)
		return &cp
	}
	if s.projectionReceipt != nil {
		if !s.activeProjectionOnDisk() {
			return pendingProjection(s.projection, s.bootEpoch(), "projection_unavailable")
		}
		st := s.Runtime.Status()
		if !st.RuntimeRunning || st.CurrentProcessBootID != s.projectionProcessBootID || st.Restarts != s.projectionRestarts {
			return pendingProjection(s.projection, s.bootEpoch(), "process_changed")
		}
		cp := *s.projectionReceipt
		cp.Failures = slices.Clone(s.projectionReceipt.Failures)
		cp.MCPLimitations = slices.Clone(s.projectionReceipt.MCPLimitations)
		return &cp
	}
	return nil
}

func (s *Server) setAppliedPolicyRunOpID(runOpID string) {
	s.policyMu.Lock()
	s.appliedPolicyRunOpID = runOpID
	s.policyMu.Unlock()
}

func (s *Server) getAppliedPolicyRunOpID() string {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	return s.appliedPolicyRunOpID
}

func (s *Server) setLastMigrationRunOpID(runOpID string) {
	s.policyMu.Lock()
	s.lastMigrationRunOpID = runOpID
	s.policyMu.Unlock()
}

func (s *Server) getLastMigrationRunOpID() string {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	return s.lastMigrationRunOpID
}

func (s *Server) currentBootID() int64 {
	if br, ok := s.Runtime.(ProcessBootRuntime); ok {
		return br.CurrentBootID()
	}
	return s.Runtime.Status().CurrentProcessBootID
}

func (s *Server) quiescentStoppedBootID() (int64, bool) {
	if br, ok := s.Runtime.(ProcessBootRuntime); ok {
		return br.QuiescentStoppedBootID()
	}
	return 0, false
}

func (s *Server) reservationTimeout() time.Duration {
	if s.ColdStartReservationTimeout > 0 {
		return s.ColdStartReservationTimeout
	}
	return DefaultColdStartReservationTimeout
}

func (s *Server) acquireQuiescentColdStart() (string, bool) {
	cr, ok := s.Runtime.(ColdStartReservationRuntime)
	if !ok {
		return "", false
	}
	return cr.AcquireQuiescentColdStart(s.reservationTimeout())
}

func (s *Server) enterColdStartReservation(ctx context.Context, id string) (context.Context, func(), error) {
	cr, ok := s.Runtime.(ColdStartReservationRuntime)
	if !ok {
		return nil, nil, errors.New("cold-start reservation is not supported by this runtime")
	}
	return cr.EnterColdStartReservation(ctx, id, s.reservationTimeout())
}

func (s *Server) releaseColdStart(id string) bool {
	cr, ok := s.Runtime.(ColdStartReservationRuntime)
	if !ok {
		return false
	}
	return cr.ReleaseColdStart(id)
}

func (s *Server) beginUnreservedMutation() (func(), error) {
	cr, ok := s.Runtime.(ColdStartReservationRuntime)
	if !ok {
		return func() {}, nil
	}
	return cr.BeginUnreservedMutation()
}

func (s *Server) verifyDir(dir string, uid, gid uint32, override func(string, uint32, uint32) error) error {
	if dir == "" {
		return errors.New("directory path is not configured")
	}
	fn := override
	if fn == nil {
		fn = s.VerifyDir
	}
	if fn == nil {
		fn = VerifyEphemeralTmpfs
	}
	return fn(dir, uid, gid)
}

func (s *Server) dirReadyWithSnapshot(dir string, uid, gid uint32, override func(string, uint32, uint32) error, snap *tmpfsProcSnapshot) bool {
	if dir == "" {
		return false
	}
	if override == nil && s.VerifyDir == nil {
		if s.verifyDirWithSnap != nil {
			return s.verifyDirWithSnap(dir, uid, gid, snap) == nil
		}
		return verifyTmpfsDirWithSnapshot(dir, uid, gid, snap) == nil
	}
	return s.verifyDir(dir, uid, gid, override) == nil
}

func (s *Server) staleStartResponse(observedSeq int64) Response {
	return Response{
		OK:                   true,
		Stale:                true,
		AppliedPolicyRunOpID: s.getAppliedPolicyRunOpID(),
		OgInitBootEpoch:      s.bootEpoch(),
		ObservedConfigSeq:    observedSeq,
		CurrentProcessBootID: s.currentBootID(),
	}
}

func (s *Server) setWarmState(digest string, restarts int, runOpID string, removed, scrubbed []string) {
	s.warmMu.Lock()
	s.lastWarmDigest = digest
	s.lastWarmRestarts = restarts
	s.lastWarmRunOpID = runOpID
	s.lastWarmRemoved = slices.Clone(removed)
	s.lastWarmScrubbed = slices.Clone(scrubbed)
	s.warmMu.Unlock()
}

func (s *Server) clearWarmDigest() {
	s.warmMu.Lock()
	s.lastWarmDigest = ""
	s.lastWarmRestarts = 0
	s.warmMu.Unlock()
}

func (s *Server) clearWarmState() {
	s.setWarmState("", 0, "", nil, nil)
}

func (s *Server) setRunReceipts(runOpID string, removed, scrubbed []string) {
	s.warmMu.Lock()
	s.lastWarmRunOpID = runOpID
	s.lastWarmRemoved = slices.Clone(removed)
	s.lastWarmScrubbed = slices.Clone(scrubbed)
	s.warmMu.Unlock()
}

func (s *Server) getWarmState() (digest string, restarts int, runOpID string, removed, scrubbed []string) {
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	return s.lastWarmDigest, s.lastWarmRestarts, s.lastWarmRunOpID, slices.Clone(s.lastWarmRemoved), slices.Clone(s.lastWarmScrubbed)
}

func mergeSortedUnique(a, b []string) []string {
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
	slices.Sort(out)
	return out
}

func (s *Server) setPersonalLoginDrivers(drivers []string) {
	s.policyMu.Lock()
	s.policyApplied = true
	s.personalLoginDrivers = slices.Clone(drivers)
	s.policyMu.Unlock()
}

func (s *Server) PersonalLoginDrivers() ([]string, bool) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if !s.policyApplied {
		return nil, false
	}
	return slices.Clone(s.personalLoginDrivers), true
}

func (s *Server) setCapabilityBaseline(raw json.RawMessage) {
	s.baselineMu.Lock()
	if len(raw) == 0 {
		s.capabilityBaseline = nil
	} else {
		s.capabilityBaseline = append(json.RawMessage(nil), raw...)
	}
	s.baselineMu.Unlock()
}

func (s *Server) getCapabilityBaseline() json.RawMessage {
	s.baselineMu.Lock()
	defer s.baselineMu.Unlock()
	if len(s.capabilityBaseline) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), s.capabilityBaseline...)
}

func (s *Server) Serve(lis net.Listener) error {
	return s.ServeContext(context.Background(), lis)
}

func (s *Server) ServeContext(ctx context.Context, lis net.Listener) error {
	s.diskMu.Lock()
	s.diskShuttingDown = false
	s.diskServeDone = ctx.Done()
	s.diskMu.Unlock()
	stopCancel := context.AfterFunc(ctx, func() {
		s.diskMu.Lock()
		if s.diskCancel != nil {
			s.diskCancel()
		}
		s.diskMu.Unlock()
	})
	defer func() {
		stopCancel()
		s.diskMu.Lock()
		s.diskShuttingDown = true
		if s.diskCancel != nil {
			s.diskCancel()
			s.diskCancel = nil
		}
		s.diskServeDone = nil
		s.diskMu.Unlock()
		s.diskWG.Wait()
	}()
	var tempDelay time.Duration
	for {
		conn, err := lis.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay = min(tempDelay*2, time.Second)
			}
			if s.Logger != nil {
				s.Logger.Warn("init.sock accept error, retrying", "error", err, "delay", tempDelay)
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
		go s.handle(ctx, conn)
	}
}

func (s *Server) handle(parentCtx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Minute))
	// external: og-init lacks CAP_CHOWN on /run tmpfs; authorization relies on kernel SO_PEERCRED peer uid.
	uid, err := s.PeerUID(conn)
	if err != nil || uid != s.AllowedUID {
		s.Logger.Warn("rejected init.sock connection", "peer_uid", uid, "error", err)
		_ = json.NewEncoder(conn).Encode(Response{Error: "forbidden"})
		return
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		line, err = readLongLine(br, line)
	}
	if err != nil && len(line) == 0 {
		return
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{Error: "invalid request"})
		return
	}
	switch req.Op {
	case OpPackVolumes, OpUnpackVolumes:
		_ = conn.SetDeadline(time.Time{})
		s.handleStream(parentCtx, conn, br, req.Op, req.Format)
		return
	}
	timeout := 8 * time.Minute
	if req.Op == OpIssuePairing || req.Op == OpRevokeSessions || req.Op == OpIssueAdminSession || req.Op == OpIssueDrainSession || req.Op == OpAbortPairing {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()
	_ = json.NewEncoder(conn).Encode(s.Handle(ctx, req))
}

func readLongLine(br *bufio.Reader, first []byte) ([]byte, error) {
	line := append([]byte(nil), first...)
	for {
		chunk, err := br.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > MaxRequestBytes {
			return nil, errors.New("request too large")
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func (s *Server) handleStream(ctx context.Context, conn net.Conn, br *bufio.Reader, op string, format int) {
	respond := func(err error) {
		if err != nil {
			s.Logger.Warn("init.sock stream failed", "op", op, "error", err)
			_ = json.NewEncoder(conn).Encode(Response{Error: err.Error()})
			return
		}
		_ = json.NewEncoder(conn).Encode(Response{OK: true})
	}
	finishUnreserved, err := s.beginUnreservedMutation()
	if err != nil {
		if op == OpPackVolumes {
			_ = (FrameWriter{W: conn}).Close()
		}
		respond(err)
		return
	}
	defer finishUnreserved()
	if s.Runtime.Status().RuntimeRunning {
		if op == OpPackVolumes {
			_ = (FrameWriter{W: conn}).Close()
		}
		respond(errors.New("stop the runtime before packing or unpacking volumes"))
		return
	}
	if op == OpPackVolumes {
		fw := NewFrameWriter(conn)
		err := s.Agent.PackVolumes(ctx, fw, format)
		if cerr := fw.Close(); err == nil {
			err = cerr
		}
		respond(err)
		return
	}
	fr := NewFrameReader(br)
	err = s.Agent.UnpackVolumes(ctx, fr, format)
	if err == nil {
		if _, rerr := io.Copy(io.Discard, fr); rerr != nil {
			err = rerr
		}
	}
	respond(err)
}

func (s *Server) Handle(ctx context.Context, req Request) Response {
	fail := func(err error) Response {
		s.Logger.Warn("init.sock request failed", "op", req.Op, "error", err)
		return Response{Error: err.Error()}
	}
	switch req.Op {
	case OpStopRuntime:
		s.releaseColdStart("")
		s.clearWarmState()
		s.Runtime.Stop()
		s.drain.ResetForRun("")
		s.setAppliedPolicyRunOpID("")
		s.setCapabilityBaseline(nil)
		return Response{OK: true}
	case OpReleaseColdStart:
		if strings.TrimSpace(req.ColdStartReservationID) == "" {
			return fail(errors.New("cold_start_reservation_id is required"))
		}
		s.releaseColdStart(req.ColdStartReservationID)
		return Response{OK: true}
	case OpVerifyInstalls:
		if err := ValidateACPInstalls(req.ACP); err != nil {
			return fail(err)
		}
		if err := ValidateACPInstalls(req.CLI); err != nil {
			return fail(err)
		}
		verifier, ok := s.Agent.(InstallVerifier)
		if !ok {
			return Response{OK: true, InstallsMatched: false}
		}
		matched, err := verifier.VerifyInstalls(ctx, req.ACP, req.CLI, req.SyncCLI)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, InstallsMatched: matched}
	case OpAbortPairing:
		id := req.AbortPairingID
		if !ValidPairingID(id) {
			return fail(errors.New("abort_pairing_id is required"))
		}
		aborter, ok := s.Agent.(PairingAborter)
		if !ok {
			return fail(errors.New("abort_pairing is not supported by this runtime"))
		}
		if err := aborter.AbortPairing(ctx, id); err != nil {
			return fail(err)
		}
		s.Logger.Info("pairing aborted", "pairing_id", id)
		return Response{OK: true}
	case OpSanitizeCrossInstanceSecrets:
		finishUnreserved, err := s.beginUnreservedMutation()
		if err != nil {
			return fail(err)
		}
		defer finishUnreserved()
		sanitizer, ok := s.Agent.(CrossInstanceSecretSanitizer)
		if !ok {
			return fail(errors.New("cross-instance secret sanitization is not supported by this runtime"))
		}
		if err := sanitizer.SanitizeCrossInstanceSecrets(ctx); err != nil {
			return fail(err)
		}
		return Response{OK: true}
	case OpDrainState:
		if req.Drain == nil {
			return fail(errors.New("drain command is required"))
		}
		return s.drain.Handle(*req.Drain, s.Runtime.Status().RuntimeRunning)
	case OpCapabilityBaseline:
		if !s.Runtime.Status().RuntimeRunning {
			return Response{OK: true}
		}
		return Response{OK: true, CapabilityBaseline: s.getCapabilityBaseline()}
	case OpStartRuntime:
		opStart := time.Now()
		if req.InPlaceIdentityRepair && req.ReserveOnly {
			if req.WarmOrReserveOnly || req.ColdStartReservationID != "" {
				return fail(errors.New("reserve_only cannot be combined with warm_or_reserve_only or cold_start_reservation_id"))
			}
			s.applyMu.Lock()
			defer s.applyMu.Unlock()
			if curSeq := s.lastConfigSeq.Load(); curSeq > 0 && req.ConfigSeq < curSeq {
				return s.staleStartResponse(curSeq)
			}
			resID, ok := s.acquireQuiescentColdStart()
			if !ok {
				return fail(errors.New("runtime is not quiescently stopped; cannot reserve cold start"))
			}
			if req.ConfigSeq > 0 && req.PolicyGeneration == 0 {
				s.lastConfigSeq.Store(req.ConfigSeq)
			}
			return Response{
				OK:                     true,
				ColdStartReservationID: resID,
				AppliedPolicyRunOpID:   s.getAppliedPolicyRunOpID(),
				OgInitBootEpoch:        s.bootEpoch(),
				ObservedConfigSeq:      s.lastConfigSeq.Load(),
				CurrentProcessBootID:   s.currentBootID(),
				Timings:                &ConfigureTimings{TotalMS: MSPtr(time.Since(opStart))},
			}
		}
		if req.ReserveOnly {
			return fail(errors.New("reserve_only requires in_place_identity_repair"))
		}
		if req.WarmOrReserveOnly && !req.InPlaceIdentityRepair {
			return fail(errors.New("warm_or_reserve_only requires in_place_identity_repair"))
		}
		if req.WarmOrReserveOnly && req.ColdStartReservationID != "" {
			return fail(errors.New("warm_or_reserve_only cannot be combined with cold_start_reservation_id"))
		}
		if req.ColdStartReservationID != "" && req.AllowWarm {
			return fail(errors.New("allow_warm cannot be combined with cold_start_reservation_id"))
		}
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		if err := ValidateFiles(req.Files); err != nil {
			return fail(err)
		}
		if err := ValidateSecrets(req.Secrets); err != nil {
			return fail(err)
		}
		personalLoginDrivers := domain.CanonicalPersonalLoginDriversLenient(req.PersonalLoginDrivers)
		if len(req.ManagedPolicy) > 0 {
			if err := domain.ValidateManagedPolicyJSON(req.ManagedPolicy); err != nil {
				return fail(err)
			}
			if !s.managedPolicyAvailable() {
				return fail(errors.New("managed policy is not available on this runtime"))
			}
		} else if s.managedPolicyAvailable() {
			return fail(errors.New("managed policy is required on this runtime"))
		}
		runOpID, err := ResolveRunOpID(req.RunOpID)
		if err != nil {
			return fail(err)
		}
		projection := req.ManagedProjection
		if req.ColdStartReservationID != "" {
			resCtx, exitRes, rerr := s.enterColdStartReservation(ctx, req.ColdStartReservationID)
			if rerr != nil {
				return fail(rerr)
			}
			defer exitRes()
			ctx = resCtx
		} else if !req.WarmOrReserveOnly {
			finishUnreserved, uerr := s.beginUnreservedMutation()
			if uerr != nil {
				return fail(uerr)
			}
			defer finishUnreserved()
		}
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if curSeq := s.lastConfigSeq.Load(); curSeq > 0 && req.ConfigSeq < curSeq {
			return s.staleStartResponse(curSeq)
		}
		planInfo := inspectCapabilityPlan(req.Capabilities)
		if s.isStaleCapabilityRevisionInfo(planInfo) {
			return s.staleStartResponse(s.lastConfigSeq.Load())
		}
		if err := s.validateProjectionRequestWithPlan(req, &planInfo); err != nil {
			return fail(err)
		}
		startEnv := maps.Clone(req.Env)
		if startEnv == nil {
			startEnv = map[string]string{}
		}
		delete(startEnv, EnvT3ReservedPorts)
		if ports := previewPortsEnv(req.ReservedPorts); ports != "" {
			startEnv[EnvT3ReservedPorts] = ports
		}
		req.Env = startEnv
		digest := warmStartDigestWithPlan(req, personalLoginDrivers, planInfo.digest)
		prevDigest, prevRestarts, prevRunOpID, prevRemoved, prevScrubbed := s.getWarmState()
		if req.AllowWarm {
			rtStatus := s.Runtime.Status()
			prevActiveRunID := s.drain.RunOpID()
			canWarm := s.revokedProjection == nil && prevDigest != "" && prevDigest == digest && rtStatus.RuntimeRunning && rtStatus.Restarts == prevRestarts
			if req.InPlaceIdentityRepair && prevActiveRunID == "" {
				canWarm = false
			}
			if canWarm && projection != nil {
				observed, err := s.observeProjection(ctx, projection)
				if err == nil {
					err = s.commitManagedProjection(req, observed)
				}
				if err != nil {
					s.markProjectionPending(projection, "warm_load_failed")
					s.clearWarmDigest()
					response := fail(err)
					response.PolicyReceipt = s.managedProjectionReceipt()
					return response
				}
			}
			if canWarm {
				s.commitCapabilityRevisionInfo(planInfo)
				if req.ConfigSeq > 0 && req.PolicyGeneration == 0 {
					s.lastConfigSeq.Store(req.ConfigSeq)
				}
				s.setPersonalLoginDrivers(personalLoginDrivers)
				s.setCapabilityBaseline(req.CapabilityBaseline)
				var removed, scrubbed []string
				if req.InPlaceIdentityRepair {
					if req.RunOpID != "" && req.RunOpID == prevRunOpID {
						removed = slices.Clone(prevRemoved)
						scrubbed = slices.Clone(prevScrubbed)
					}
					s.setLastMigrationRunOpID(prevActiveRunID)
					s.Logger.Info("runtime warm-adopted for in-place identity repair", "effective_run_op_id", prevActiveRunID, "drain_held", s.drain.IsHeld())
					return Response{
						OK:                    true,
						Warm:                  true,
						PolicyReceipt:         s.managedProjectionReceipt(),
						EffectiveRunOpID:      prevActiveRunID,
						AppliedPolicyRunOpID:  s.getAppliedPolicyRunOpID(),
						OgInitBootEpoch:       s.bootEpoch(),
						ObservedConfigSeq:     s.lastConfigSeq.Load(),
						CurrentProcessBootID:  s.currentBootID(),
						Drain:                 &DrainState{RuntimeRunning: true, StillHeld: s.drain.IsHeld(), RunOpID: prevActiveRunID},
						Removed:               removed,
						ScrubbedSubscriptions: scrubbed,
						Timings:               &ConfigureTimings{TotalMS: MSPtr(time.Since(opStart))},
					}
				}
				s.drain.ResetForRun(runOpID)
				s.setLastMigrationRunOpID(runOpID)
				if len(req.ManagedPolicy) > 0 {
					s.setAppliedPolicyRunOpID(runOpID)
				} else {
					s.setAppliedPolicyRunOpID("")
				}
				if req.RunOpID != "" && req.RunOpID == prevRunOpID {
					removed = slices.Clone(prevRemoved)
					scrubbed = slices.Clone(prevScrubbed)
				} else {
					s.setWarmState(prevDigest, prevRestarts, req.RunOpID, nil, nil)
				}
				s.Logger.Info("runtime warm-resumed", "env_keys", len(req.Env), "files", len(req.Files), "secrets", len(req.Secrets))
				return Response{
					OK:                    true,
					Warm:                  true,
					PolicyReceipt:         s.managedProjectionReceipt(),
					EffectiveRunOpID:      runOpID,
					AppliedPolicyRunOpID:  s.getAppliedPolicyRunOpID(),
					OgInitBootEpoch:       s.bootEpoch(),
					ObservedConfigSeq:     s.lastConfigSeq.Load(),
					CurrentProcessBootID:  s.currentBootID(),
					Removed:               removed,
					ScrubbedSubscriptions: scrubbed,
					Timings:               &ConfigureTimings{TotalMS: MSPtr(time.Since(opStart))},
				}
			}
		}
		if req.WarmOrReserveOnly {
			resID, ok := s.acquireQuiescentColdStart()
			if !ok {
				return fail(errors.New("runtime is not quiescently stopped; cannot reserve cold start"))
			}
			if projection == nil && req.ConfigSeq > 0 {
				s.lastConfigSeq.Store(req.ConfigSeq)
			}
			return Response{
				OK:                     true,
				Warm:                   false,
				ColdStartReservationID: resID,
				AppliedPolicyRunOpID:   s.getAppliedPolicyRunOpID(),
				OgInitBootEpoch:        s.bootEpoch(),
				ObservedConfigSeq:      s.lastConfigSeq.Load(),
				CurrentProcessBootID:   s.currentBootID(),
				Timings:                &ConfigureTimings{TotalMS: MSPtr(time.Since(opStart))},
			}
		}
		if projection == nil {
			s.commitCapabilityRevisionInfo(planInfo)
		}
		s.markProjectionPending(projection, "start_failed")
		if projection != nil && (s.Runtime.Status().RuntimeRunning || (s.revokedProjection != nil && req.ColdStartReservationID == "")) {
			s.Runtime.Stop()
			s.drain.ResetForRun("")
			s.setAppliedPolicyRunOpID("")
			s.setCapabilityBaseline(nil)
		}
		if projection == nil && req.ConfigSeq > 0 {
			s.lastConfigSeq.Store(req.ConfigSeq)
		}
		var carryRemoved, carryScrubbed []string
		if req.RunOpID != "" && req.RunOpID == prevRunOpID {
			carryRemoved = prevRemoved
			carryScrubbed = prevScrubbed
			s.clearWarmDigest()
		} else {
			s.clearWarmState()
		}
		timings := &ConfigureTimings{}
		var report CapabilityReport
		removed := carryRemoved
		var scrubbed []string
		startFail := func(err error) Response {
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(err)
			response.PolicyReceipt = s.managedProjectionReceipt()
			response.Warnings = report.Warnings
			response.Removed = removed
			response.ScrubbedSubscriptions = scrubbed
			response.Timings = timings
			return response
		}
		scrubStart := time.Now()
		scrubbedNow, err := s.migrateSubscriptionState(ctx, personalLoginDrivers)
		timings.ScrubMS = MSPtr(time.Since(scrubStart))
		scrubbed = mergeSortedUnique(carryScrubbed, scrubbedNow)
		if req.RunOpID != "" {
			s.setRunReceipts(req.RunOpID, carryRemoved, scrubbed)
		}
		if err != nil {
			return startFail(err)
		}
		s.setPersonalLoginDrivers(personalLoginDrivers)
		filesSecretsStart := time.Now()
		wasRunningBeforeWrite := s.Runtime.Status().RuntimeRunning
		if err := s.Agent.WriteFiles(ctx, req.Files); err != nil {
			timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
			return startFail(err)
		}
		if len(req.Secrets) > 0 && s.SecretsDir != "" {
			if verr := s.verifyDir(s.SecretsDir, s.SecretsUID, s.SecretsGID, nil); verr != nil {
				timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
				return startFail(verr)
			}
		}
		if len(req.Secrets) > 0 || !s.canSkipEmptySecretsWrite() {
			if err := s.Agent.WriteSecrets(ctx, req.Secrets); err != nil {
				timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
				return startFail(err)
			}
		}
		timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
		capSyncStart := time.Now()
		var syncErr error
		if projection == nil {
			report, syncErr = s.syncCapabilities(ctx, req.Capabilities)
		}
		timings.CapSyncMS = MSPtr(time.Since(capSyncStart))
		removed = mergeSortedUnique(carryRemoved, report.Removed)
		if req.RunOpID != "" {
			s.setRunReceipts(req.RunOpID, removed, scrubbed)
		}
		var applyErr *CapabilityApplyError
		if syncErr != nil && !errors.As(syncErr, &applyErr) {
			return startFail(syncErr)
		}
		policyRollback := func() {}
		if len(req.ManagedPolicy) > 0 {
			policyRollback, err = stageManagedPolicy(s.ManagedPolicyPath, req.ManagedPolicy)
			if err != nil {
				return startFail(err)
			}
		}
		projectionRollback, err := s.stageManagedProjection(projection)
		if err != nil {
			policyRollback()
			return startFail(err)
		}
		s.drain.ResetForRun("")
		s.setCapabilityBaseline(nil)
		delete(startEnv, EnvT3EphemeralSecretsDir)
		delete(startEnv, EnvT3EphemeralSecretsReady)
		delete(startEnv, EnvT3SecretStoreKeyFile)
		if projection != nil {
			startEnv[domain.ManagedProjectionEnv] = "1"
		} else {
			delete(startEnv, domain.ManagedProjectionEnv)
		}
		if ekr, ok := s.Runtime.(EphemeralKeyRuntime); ok {
			ekr.SetEphemeralKey(s.EphemeralDir, "")
		}
		if s.EphemeralDir != "" {
			if verr := s.verifyDir(s.EphemeralDir, s.EphemeralUID, s.EphemeralGID, s.VerifyEphemeral); verr == nil {
				startEnv[EnvT3EphemeralSecretsDir] = s.EphemeralDir
				startEnv[EnvT3EphemeralSecretsReady] = "1"
				if req.T3SecretStoreKey != "" {
					if ekr, ok := s.Runtime.(EphemeralKeyRuntime); ok {
						ekr.SetEphemeralKey(s.EphemeralDir, req.T3SecretStoreKey)
						startEnv[EnvT3SecretStoreKeyFile] = path.Join(s.EphemeralDir, T3SecretStoreKeyFile)
					} else if kw, ok := s.Agent.(EphemeralKeyWriter); ok {
						if kerr := kw.WriteT3EphemeralKey(ctx, req.T3SecretStoreKey); kerr != nil {
							s.Logger.Warn("failed to write t3 secret store key; disabling encrypted secret store", "error", kerr)
							report.Warnings = append(report.Warnings, "t3 secret store key could not be prepared; encrypted secret storage disabled")
						} else {
							startEnv[EnvT3SecretStoreKeyFile] = path.Join(s.EphemeralDir, T3SecretStoreKeyFile)
						}
					}
				}
			} else {
				startEnv[EnvT3EphemeralSecretsReady] = "0"
				s.Logger.Warn("t3 ephemeral tmpfs unavailable; disabling ephemeral secrets and encrypted secret store", "dir", s.EphemeralDir, "error", verr)
				report.Warnings = append(report.Warnings, "t3 ephemeral tmpfs is unavailable; request_secret and encrypted secret storage disabled")
			}
		}
		startRuntimeStart := time.Now()
		prelaunch := prelaunchFiles(req.Files)
		prelaunchPrewritten := !wasRunningBeforeWrite && prelaunchWrittenByFiles(req.Files, prelaunch)
		var startErr error
		if req.ColdStartReservationID != "" {
			if pr, ok := s.Runtime.(prewrittenPrelaunchRuntime); ok && prelaunchPrewritten {
				startErr = pr.StartFromQuiescentReservationWithPrewrittenPrelaunch(req.ColdStartReservationID, startEnv, prelaunch)
			} else if cr, ok := s.Runtime.(ColdStartReservationRuntime); ok {
				startErr = cr.StartFromQuiescentReservation(req.ColdStartReservationID, startEnv, prelaunch)
			} else {
				startErr = errors.New("cold-start reservation is not supported by this runtime")
			}
		} else if pr, ok := s.Runtime.(prewrittenPrelaunchRuntime); ok && prelaunchPrewritten {
			startErr = pr.StartWithPrewrittenPrelaunch(startEnv, prelaunch)
		} else {
			startErr = s.Runtime.Start(startEnv, prelaunch)
		}
		if startErr == nil && projection != nil {
			var observed *projectionObservation
			observed, startErr = s.observeProjection(ctx, projection)
			if startErr == nil {
				capSyncStart = time.Now()
				applied, err := s.syncCapabilities(ctx, req.Capabilities)
				timings.CapSyncMS = MSPtr(time.Since(capSyncStart))
				report.Warnings = append(report.Warnings, applied.Warnings...)
				removed = mergeSortedUnique(removed, applied.Removed)
				s.setRunReceipts(req.RunOpID, removed, scrubbed)
				if err != nil {
					startErr = err
					s.markProjectionPending(projection, "capability_apply_failed")
				} else if startErr = s.commitManagedProjection(req, observed); startErr != nil {
					s.markProjectionPending(projection, "process_changed")
				}
			} else {
				s.markProjectionPending(projection, "projection_load_failed")
			}
			if startErr != nil {
				s.Runtime.Stop()
			}
		}
		if startErr != nil {
			projectionRollback()
			policyRollback()
			timings.StartRuntimeMS = MSPtr(time.Since(startRuntimeStart))
			s.appliedPlan = ""
			return startFail(startErr)
		}
		timings.StartRuntimeMS = MSPtr(time.Since(startRuntimeStart))
		s.drain.ResetForRun(runOpID)
		s.setLastMigrationRunOpID(runOpID)
		if len(req.ManagedPolicy) > 0 {
			s.setAppliedPolicyRunOpID(runOpID)
		} else {
			s.setAppliedPolicyRunOpID("")
		}
		s.setCapabilityBaseline(req.CapabilityBaseline)
		s.appliedPlan = ""
		if projection != nil && len(req.Capabilities) > 0 {
			if warn := s.reloadAfterSyncWithPlan(ctx, planInfo, nil); warn != "" {
				report.Warnings = append(report.Warnings, warn)
			}
		}
		if applyErr == nil {
			s.appliedPlan = planInfo.digest
			s.setWarmState(digest, s.Runtime.Status().Restarts, req.RunOpID, removed, scrubbed)
		}
		if applyErr != nil {
			report.Warnings = append(report.Warnings, applyErr.Error())
			s.Logger.Warn("runtime started with capability failures", "failures", len(applyErr.Failures))
		}
		timings.TotalMS = MSPtr(time.Since(opStart))
		s.Logger.Info("runtime (re)started", "env_keys", len(req.Env), "files", len(req.Files), "secrets", len(req.Secrets))
		return Response{
			PolicyReceipt:         s.managedProjectionReceipt(),
			OK:                    true,
			EffectiveRunOpID:      runOpID,
			AppliedPolicyRunOpID:  s.getAppliedPolicyRunOpID(),
			OgInitBootEpoch:       s.bootEpoch(),
			ObservedConfigSeq:     s.lastConfigSeq.Load(),
			CurrentProcessBootID:  s.currentBootID(),
			Warnings:              report.Warnings,
			Removed:               removed,
			ScrubbedSubscriptions: scrubbed,
			Timings:               timings,
		}
	case OpRevokeCapabilities:
		return s.revokeCapabilities(req.CapabilityRevocation)
	case OpSyncCapabilities:
		if len(req.Capabilities) == 0 {
			return fail(errors.New("capabilities are required"))
		}
		finishUnreserved, err := s.beginUnreservedMutation()
		if err != nil {
			return fail(err)
		}
		defer finishUnreserved()
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if err := s.checkProjectionRevocation(req); err != nil {
			return fail(err)
		}
		if p := s.projection; p != nil || s.projectionPending != nil {
			if p == nil || s.projectionPending != nil || req.RunOpID != p.RunOpID || req.ConfigSeq != p.ConfigSeq || s.drain.RunOpID() != p.RunOpID {
				return fail(errors.New("managed capabilities require the active projection"))
			}
		}
		planInfo := inspectCapabilityPlan(req.Capabilities)
		if p := s.projection; p != nil {
			if !planInfo.projectionMetaOK || planInfo.revision != p.CapabilityRevision || planInfo.hasMCP || !projectionMatches(s.managedProjectionReceipt(), p) {
				return fail(errors.New("managed capabilities require the active projection"))
			}
		}
		managedProjectionActive := s.projection != nil
		var stale bool
		if managedProjectionActive {
			stale = s.isStaleCapabilityRevisionInfo(planInfo)
		} else {
			stale = s.acceptCapabilityRevisionInfo(planInfo)
		}
		if stale {
			return Response{OK: true, Stale: true}
		}
		s.clearWarmDigest()
		report, err := s.syncCapabilities(ctx, req.Capabilities)
		if len(report.Removed) > 0 {
			s.appliedPlan = ""
		}
		if w := s.reloadAfterSyncWithPlan(ctx, planInfo, err); w != "" {
			report.Warnings = append(report.Warnings, w)
		}
		if err != nil {
			response := fail(err)
			response.Warnings, response.Removed = report.Warnings, report.Removed
			return response
		}
		res := Response{OK: true, Warnings: report.Warnings, Removed: report.Removed}
		if s.projection != nil {
			observed, err := s.observeProjection(ctx, s.projection)
			if err != nil {
				return fail(err)
			}
			res.PolicyReceipt = observed.receipt
			if st := s.Runtime.Status(); !st.RuntimeRunning || observed.processBootID != st.CurrentProcessBootID || observed.restarts != st.Restarts {
				return fail(errProjectionUnconfirmed)
			}
			res.CurrentProcessBootID = observed.processBootID
			res.EffectiveRunOpID = s.drain.RunOpID()
			res.AppliedPolicyRunOpID = s.getAppliedPolicyRunOpID()
			res.OgInitBootEpoch = s.bootEpoch()
			res.ObservedConfigSeq = s.lastConfigSeq.Load()
			s.commitCapabilityRevisionInfo(planInfo)
		}
		return res
	case OpSyncModels:
		if err := validateModelSyncFiles(req); err != nil {
			return fail(err)
		}
		finishUnreserved, err := s.beginUnreservedMutation()
		if err != nil {
			return fail(err)
		}
		defer finishUnreserved()
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		if err := s.validateProjectionRequest(req); err != nil {
			return fail(err)
		}
		if req.ManagedProjection == nil && len(req.ManagedPolicy) > 0 {
			return fail(errors.New("sync_models cannot replace managed policy"))
		}
		s.clearWarmDigest()
		projection := req.ManagedProjection
		s.markProjectionPending(projection, "reload_failed")
		rollback, err := s.stageManagedProjection(projection)
		if err == nil && len(req.Files) > 0 {
			err = s.Agent.WriteFiles(ctx, req.Files)
		}
		var observed *projectionObservation
		if err == nil {
			observed, err = s.observeProjection(ctx, projection)
		}
		if err == nil {
			err = s.commitManagedProjection(req, observed)
		}
		if err != nil {
			if rollback != nil {
				rollback()
			}
			response := fail(err)
			response.PolicyReceipt = s.managedProjectionReceipt()
			return response
		}
		if len(req.CapabilityBaseline) > 0 {
			s.setCapabilityBaseline(req.CapabilityBaseline)
		}
		s.Logger.Info("model settings updated")
		return Response{OK: true, PolicyReceipt: s.managedProjectionReceipt(), EffectiveRunOpID: s.drain.RunOpID(), AppliedPolicyRunOpID: s.getAppliedPolicyRunOpID(), OgInitBootEpoch: s.bootEpoch(), ObservedConfigSeq: s.lastConfigSeq.Load(), CurrentProcessBootID: s.currentBootID()}
	case OpSyncPersonalLogin:
		allowed := domain.CanonicalPersonalLoginDriversLenient(req.PersonalLoginDrivers)
		finishUnreserved, err := s.beginUnreservedMutation()
		if err != nil {
			return fail(err)
		}
		defer finishUnreserved()
		s.applyMu.Lock()
		defer s.applyMu.Unlock()
		s.clearWarmDigest()
		s.setPersonalLoginDrivers(allowed)
		scrubbed, err := s.migrateSubscriptionState(ctx, allowed)
		if err != nil {
			response := fail(err)
			response.ScrubbedSubscriptions = scrubbed
			return response
		}
		s.Logger.Info("personal login allowlist synced", "drivers", len(allowed), "scrubbed", len(scrubbed))
		return Response{OK: true, ScrubbedSubscriptions: scrubbed}
	case OpSelfCheck:
		checks, err := s.Agent.SelfCheck(ctx)
		if err != nil {
			return Response{Error: "selfcheck failed"}
		}
		c := Check{Name: "runtime_running", Status: "pass", Detail: "T3 runtime is running"}
		if !s.Runtime.Status().RuntimeRunning {
			c.Status, c.Detail = "fail", "T3 runtime is not running"
		}
		return Response{OK: true, Checks: append(checks, c)}
	case OpRunVerify:
		if req.Verify == nil {
			return fail(errors.New("verify request is required"))
		}
		if err := ValidateVerifyRequest(*req.Verify); err != nil {
			return fail(err)
		}
		var (
			res *VerifyResult
			err error
		)
		if len(req.Env) > 0 {
			if vre, ok := s.Agent.(VerifyRunnerWithEnv); ok {
				res, err = vre.RunVerifyWithEnv(ctx, *req.Verify, req.Env)
			} else if vr, ok := s.Agent.(VerifyRunner); ok {
				res, err = vr.RunVerify(ctx, *req.Verify)
			} else {
				return fail(errors.New("run_verify is not supported by this runtime agent"))
			}
		} else {
			vr, ok := s.Agent.(VerifyRunner)
			if !ok {
				return fail(errors.New("run_verify is not supported by this runtime agent"))
			}
			res, err = vr.RunVerify(ctx, *req.Verify)
		}
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, Verify: res}
	case OpIssuePairing:
		scopes, label := MemberScopes, "opengent"
		if len(req.Scopes) > 0 || req.Label != "" {
			if err := ValidBreakGlassPairing(req.Scopes, req.Label); err != nil {
				return fail(err)
			}
			scopes, label = req.Scopes, req.Label
		}
		p, err := s.Agent.IssuePairing(ctx, scopes, label)
		if err != nil {
			return fail(err)
		}
		if !p.Valid() {
			return fail(errors.New("invalid pairing receipt"))
		}
		s.Logger.Info("pairing credential issued", "pairing_id", p.ID, "label", label)
		return Response{OK: true, Pairing: p}
	case OpRevokeSessions:
		if req.Label != "" && !ValidGrantLabel(req.Label) {
			return fail(errors.New("invalid session label"))
		}
		s.revokeMu.Lock()
		n, err := s.Agent.RevokeSessions(ctx, req.Label)
		s.revokeMu.Unlock()
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("sessions revoked", "count", n, "label", req.Label)
		return Response{OK: true, Revoked: n}
	case OpIssueReaderSession:
		token, err := s.Agent.IssueSession(ctx, ReaderScopes, "24h", "opengent-activity")
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("reader session issued")
		return Response{OK: true, Token: token}
	case OpNextScheduledRun:
		next, err := s.Agent.NextScheduledRun(ctx)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, NextScheduledRun: next}
	case OpIssueDrainSession:
		token, err := s.Agent.IssueSession(ctx, DrainScopes, "10m", "opengent-drain")
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("drain session issued")
		return Response{OK: true, Token: token}
	case OpIssueAdminSession:
		token, err := s.Agent.IssueSession(ctx, AdminScopes, "10m", "opengent-admin")
		if err != nil {
			return fail(err)
		}
		s.Logger.Info("admin session issued")
		return Response{OK: true, Token: token}
	case OpInstallACP:
		res, err := s.runInstallOp(ctx, req, req.ACP, "acp agent", "agent", func(ctx context.Context) []ACPInstallResult {
			return s.Agent.InstallACP(ctx, req.ACP, req.Env)
		})
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, ACP: res}
	case OpInstallCLI:
		res, err := s.runInstallOp(ctx, req, req.CLI, "cli override", "cli", func(ctx context.Context) []ACPInstallResult {
			if len(req.CLI) == 0 && req.SyncCLI && s.canSkipEmptyCLISync() {
				return nil
			}
			return s.Agent.InstallCLI(ctx, req.CLI, req.SyncCLI, req.Env)
		})
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, CLI: res}
	case OpListCLIOverrides:
		keys, err := s.Agent.ListCLIOverrides(ctx)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, InstalledCLIOverrides: keys}
	case OpStartIDE:
		if s.IDE == nil {
			return fail(errors.New("the IDE is not available in this runtime"))
		}
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		var opts IDEOptions
		if req.IDE != nil {
			opts = *req.IDE
		}
		if err := opts.Validate(); err != nil {
			return fail(err)
		}
		st, err := s.IDE.Start(ctx, req.Env, opts)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, IDE: &st}
	case OpLogs:
		if s.Logs == nil {
			return fail(errors.New("logs are not available"))
		}
		lines, truncated := s.Logs.Tail(req.Tail)
		return Response{OK: true, Logs: &LogTail{Lines: lines, Truncated: truncated}}
	case OpStatus:
		st := s.Runtime.Status()
		st.RestoreProtocol = RestoreProtocolStagedV1
		_, st.CrossInstanceSanitize = s.Agent.(CrossInstanceSecretSanitizer)
		st.RunOpID = s.drain.RunOpID()
		st.ManagedPolicy = s.managedPolicyAvailable()
		if _, ok := s.Agent.(projectionReader); ok && st.ManagedPolicy {
			st.ManagedProjectionVersion = domain.ManagedProjectionVersion
		}
		var procSnap tmpfsProcSnapshot
		st.RuntimeIdentityReady = s.dirReadyWithSnapshot(s.RuntimeStateDir, s.RuntimeUID, s.RuntimeGID, nil, &procSnap)
		st.SecretInjectionReady = s.dirReadyWithSnapshot(s.SecretsDir, s.SecretsUID, s.SecretsGID, nil, &procSnap)
		st.T3EphemeralReady = s.dirReadyWithSnapshot(s.EphemeralDir, s.EphemeralUID, s.EphemeralGID, s.VerifyEphemeral, &procSnap)
		st.AppliedPolicyRunOpID = s.getAppliedPolicyRunOpID()
		st.PolicyReceipt = s.managedProjectionReceipt()
		st.OgInitBootEpoch = s.bootEpoch()
		st.ObservedConfigSeq = s.lastConfigSeq.Load()
		st.CurrentProcessBootID = s.currentBootID()
		s.populateDiskUsage(ctx, &st)
		s.observeT3Migrations(ctx, &st)
		var ide *IDEStatus
		if sr, ok := s.IDE.(IDEStatusReader); ok {
			cur := sr.Status()
			if cur.Running && cur.Port > 0 {
				ide = &cur
			}
		}
		return Response{OK: true, Status: &st, IDE: ide}
	}
	return fail(errors.New("unknown operation"))
}

func (s *Server) runInstallOp(
	ctx context.Context,
	req Request,
	items []ACPInstall,
	label, itemKey string,
	run func(context.Context) []ACPInstallResult,
) ([]ACPInstallResult, error) {
	if err := ValidateACPInstalls(items); err != nil {
		return nil, err
	}
	if err := ValidateEnv(req.Env); err != nil {
		return nil, err
	}
	if req.ColdStartReservationID != "" {
		resCtx, exitRes, rerr := s.enterColdStartReservation(ctx, req.ColdStartReservationID)
		if rerr != nil {
			return nil, rerr
		}
		defer exitRes()
		ctx = resCtx
	} else {
		finishUnreserved, uerr := s.beginUnreservedMutation()
		if uerr != nil {
			return nil, uerr
		}
		defer finishUnreserved()
	}
	res := run(ctx)
	for _, r := range res {
		if !r.OK || !r.Cached {
			s.clearWarmDigest()
		}
		if r.OK {
			s.Logger.Info(label+" installed", itemKey, r.Key, "version", r.Version, "cached", r.Cached)
		} else {
			s.Logger.Warn(label+" install failed", itemKey, r.Key, "version", r.Version, "error", r.Error)
		}
	}
	return res, nil
}

func (s *Server) canSkipEmptySecretsWrite() bool {
	if s.SecretsDir == "" {
		return false
	}
	info, err := os.Lstat(s.SecretsDir)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(s.SecretsDir)
	return err == nil && len(entries) == 0
}

func (s *Server) canSkipEmptyCLISync() bool {
	hp, ok := s.Agent.(agentHomeProvider)
	if !ok {
		return false
	}
	home := hp.agentHomeDir()
	if home == "" {
		return false
	}
	cur := filepath.Clean(home)
	info, err := os.Lstat(cur)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	for part := range strings.SplitSeq(CLIRoot, "/") {
		cur = filepath.Join(cur, part)
		info, err = os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	}
	entries, err := os.ReadDir(cur)
	return err == nil && len(entries) == 0
}

func (s *Server) currentDiskTime() time.Time {
	if s.diskNow != nil {
		return s.diskNow()
	}
	return time.Now()
}

func diskUsageErrorBackoff(ttl time.Duration, consecutiveErrs int) time.Duration {
	base := min(ttl, defaultDiskUsageErrCooldown)
	if base <= 0 {
		base = defaultDiskUsageErrCooldown
	}
	capDur := maxDiskUsageErrBackoff
	if ttl > 0 && ttl < defaultDiskUsageErrCooldown {
		capDur = max(ttl*16, defaultDiskUsageErrCooldown)
	}
	backoff := base
	for i := 1; i < consecutiveErrs && backoff < capDur; i++ {
		if backoff > capDur/2 {
			backoff = capDur
			break
		}
		backoff *= 2
	}
	return min(backoff, capDur)
}

func (s *Server) populateDiskUsage(ctx context.Context, st *Status) {
	reader, ok := s.Agent.(DiskUsageReader)
	if !ok {
		return
	}
	ttl := s.DiskUsageTTL
	if ttl <= 0 {
		ttl = defaultDiskUsageTTL
	}
	now := s.currentDiskTime()
	s.diskMu.Lock()
	if s.diskCached {
		st.WorkspaceDiskBytes = s.diskWorkspaceBytes
		st.AgentHomeDiskBytes = s.diskAgentHomeBytes
	}
	effectiveTTL := max(ttl, s.diskLastElapsed*diskUsageDutyCycleFactor)
	fresh := s.diskCached && now.Sub(s.diskCachedAt) < effectiveTTL
	inCooldown := !s.diskRetryAfter.IsZero() && now.Before(s.diskRetryAfter)
	serveStopped := false
	if s.diskServeDone != nil {
		select {
		case <-s.diskServeDone:
			serveStopped = true
		default:
		}
	}
	if fresh || inCooldown || s.diskRefreshing || s.diskShuttingDown || serveStopped || ctx.Err() != nil {
		s.diskMu.Unlock()
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), diskUsageRefreshTimeout)
	s.diskRefreshing = true
	s.diskCancel = cancel
	s.diskWG.Add(1)
	s.diskMu.Unlock()
	go s.refreshDiskUsage(rctx, cancel, reader, ttl)
}

func (s *Server) refreshDiskUsage(rctx context.Context, cancel context.CancelFunc, reader DiskUsageReader, ttl time.Duration) {
	defer s.diskWG.Done()
	defer cancel()
	started := s.currentDiskTime()
	ws, home, err := reader.DiskUsage(rctx)
	finished := s.currentDiskTime()
	elapsed := finished.Sub(started)
	if elapsed < 0 {
		elapsed = 0
	}
	s.diskMu.Lock()
	s.diskRefreshing = false
	s.diskCancel = nil
	if err == nil {
		s.diskWorkspaceBytes = ws
		s.diskAgentHomeBytes = home
		s.diskCachedAt = finished
		s.diskCached = true
		s.diskLastElapsed = elapsed
		s.diskConsecutiveErr = 0
		s.diskRetryAfter = time.Time{}
	} else {
		s.diskConsecutiveErr++
		s.diskRetryAfter = finished.Add(diskUsageErrorBackoff(ttl, s.diskConsecutiveErr))
	}
	s.diskMu.Unlock()
}

func (s *Server) waitDiskUsage() {
	s.diskWG.Wait()
}

func (s *Server) probeRuntimeReady(ctx context.Context) (ready, probed bool) {
	if s.RuntimeReady != nil {
		return s.RuntimeReady(ctx), true
	}
	if ae, ok := s.Agent.(*AgentExec); ok {
		return ProbeT3LoopbackReady(ctx, ae.Port), true
	}
	return false, false
}

func (s *Server) isRuntimeReady(ctx context.Context) bool {
	ready, _ := s.probeRuntimeReady(ctx)
	return ready
}

func canAccessBit(uid, gid uint32, key fileStatKey, needBit uint32) bool {
	perm := key.mode & 0o777
	switch {
	case uid == key.uid:
		return (perm>>6)&needBit == needBit
	case gid == key.gid:
		return (perm>>3)&needBit == needBit
	default:
		return perm&needBit == needBit
	}
}

func statRegularFileKey(p string, uid, gid uint32, hasACL func(string) bool) (fileStatKey, bool) {
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return fileStatKey{exists: false}, true
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fileStatKey{}, false
	}
	key, ok := statFileKeyFromInfo(info)
	if !ok || !canAccessBit(uid, gid, key, 0o4) {
		return fileStatKey{}, false
	}
	if hasACL != nil && hasACL(p) {
		return fileStatKey{}, false
	}
	return key, true
}

func statDirKey(p string, uid, gid uint32, hasACL func(string) bool) (fileStatKey, bool) {
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return fileStatKey{exists: false}, true
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fileStatKey{}, false
	}
	key, ok := statFileKeyFromInfo(info)
	if !ok || !canAccessBit(uid, gid, key, 0o1) {
		return fileStatKey{}, false
	}
	if hasACL != nil && hasACL(p) {
		return fileStatKey{}, false
	}
	return key, true
}

func migrationAncestorDirs(dbPath string) ([]string, bool) {
	if dbPath == "" {
		return nil, false
	}
	cleanDB := filepath.Clean(dbPath)
	if !filepath.IsAbs(cleanDB) {
		return nil, false
	}
	parent := filepath.Dir(cleanDB)
	var rev []string
	for cur := parent; ; cur = filepath.Dir(cur) {
		rev = append(rev, cur)
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
	}
	slices.Reverse(rev)
	return rev, true
}

func migrationCacheKey(bootID int64, dbPath string, uid, gid uint32, hasACL func(string) bool) (t3MigrationCacheKey, bool) {
	if dbPath == "" {
		return t3MigrationCacheKey{}, false
	}
	cleanDB := filepath.Clean(dbPath)
	ancestorsList, ok := migrationAncestorDirs(cleanDB)
	if !ok {
		return t3MigrationCacheKey{}, false
	}
	h := sha256.New()
	missingParent := false
	for _, dir := range ancestorsList {
		dk, ok := statDirKey(dir, uid, gid, hasACL)
		if !ok {
			return t3MigrationCacheKey{}, false
		}
		if missingParent && dk.exists {
			return t3MigrationCacheKey{}, false
		}
		if !dk.exists {
			missingParent = true
		}
		_, _ = fmt.Fprintf(h, "%s:%t:%d:%d:%d:%d:%d:%d:%d:%d:%d:%d\n",
			dir, dk.exists, dk.dev, dk.ino, dk.size, dk.modTimeSec, dk.modTimeNsec, dk.chgTimeSec, dk.chgTimeNsec, dk.mode, dk.uid, dk.gid)
	}
	dbStat, ok := statRegularFileKey(cleanDB, uid, gid, hasACL)
	if !ok {
		return t3MigrationCacheKey{}, false
	}
	walStat, ok := statRegularFileKey(cleanDB+"-wal", uid, gid, hasACL)
	if !ok {
		return t3MigrationCacheKey{}, false
	}
	shmStat, ok := statRegularFileKey(cleanDB+"-shm", uid, gid, hasACL)
	if !ok {
		return t3MigrationCacheKey{}, false
	}
	if missingParent && (dbStat.exists || walStat.exists || shmStat.exists) {
		return t3MigrationCacheKey{}, false
	}
	var ancestors [sha256.Size]byte
	h.Sum(ancestors[:0])
	return t3MigrationCacheKey{
		bootID:    bootID,
		dbPath:    cleanDB,
		uid:       uid,
		gid:       gid,
		ancestors: ancestors,
		db:        dbStat,
		wal:       walStat,
		shm:       shmStat,
	}, true
}

func postReadyMigrationKeyMatch(a, b t3MigrationCacheKey) bool {
	return a.bootID == b.bootID &&
		a.dbPath == b.dbPath &&
		a.uid == b.uid &&
		a.gid == b.gid &&
		a.ancestors == b.ancestors &&
		a.db.exists && b.db.exists &&
		a.db.dev == b.db.dev &&
		a.db.ino == b.db.ino &&
		a.db.mode == b.db.mode &&
		a.db.uid == b.db.uid &&
		a.db.gid == b.db.gid
}

func migrationPostReadyCacheKey(bootID int64, dbPath string, uid, gid uint32, hasACL func(string) bool) (t3MigrationCacheKey, bool) {
	if dbPath == "" {
		return t3MigrationCacheKey{}, false
	}
	cleanDB := filepath.Clean(dbPath)
	ancestorsList, ok := migrationAncestorDirs(cleanDB)
	if !ok {
		return t3MigrationCacheKey{}, false
	}
	h := sha256.New()
	for _, dir := range ancestorsList {
		dk, ok := statDirKey(dir, uid, gid, hasACL)
		if !ok || !dk.exists {
			return t3MigrationCacheKey{}, false
		}
		_, _ = fmt.Fprintf(h, "%s:%t:%d:%d:%d:%d:%d\n",
			dir, dk.exists, dk.dev, dk.ino, dk.mode, dk.uid, dk.gid)
	}
	dbStat, ok := statRegularFileKey(cleanDB, uid, gid, hasACL)
	if !ok || !dbStat.exists {
		return t3MigrationCacheKey{}, false
	}
	var ancestors [sha256.Size]byte
	h.Sum(ancestors[:0])
	return t3MigrationCacheKey{
		bootID:    bootID,
		dbPath:    cleanDB,
		uid:       uid,
		gid:       gid,
		ancestors: ancestors,
		db:        dbStat,
	}, true
}

func (s *Server) currentMigTime() time.Time {
	if s.migNow != nil {
		return s.migNow()
	}
	return time.Now()
}

func (s *Server) postReadyMigrationTTL() time.Duration {
	if s.migPostReadyTTL > 0 {
		return s.migPostReadyTTL
	}
	return postReadyMigrationCacheTTL
}

func (s *Server) readT3MigrationsCached(ctx context.Context, reader T3MigrationReader, bootID int64, postReadyMode bool, confirmPostReady func() bool) ([]T3MigrationEntry, error) {
	var dbPath string
	if p, ok := reader.(t3MigrationDBPathProvider); ok {
		dbPath = p.T3MigrationDBPath()
	}
	uid := uint32(os.Geteuid()) //nolint:gosec // effective uid/gid are non-negative on Unix
	gid := uint32(os.Getegid()) //nolint:gosec // effective uid/gid are non-negative on Unix
	if cp, ok := reader.(t3MigrationCredentialsProvider); ok {
		uid, gid = cp.T3MigrationCredentials()
	}
	hasACL := s.migPathHasACL
	if hasACL == nil {
		hasACL = pathHasAccessACL
	}
	var (
		prBefore      t3MigrationCacheKey
		prBeforeOK    bool
		fullBefore    t3MigrationCacheKey
		fullCacheable bool
	)
	if postReadyMode {
		prBefore, prBeforeOK = migrationPostReadyCacheKey(bootID, dbPath, uid, gid, hasACL)
		if prBeforeOK {
			now := s.currentMigTime()
			ttl := s.postReadyMigrationTTL()
			s.migMu.Lock()
			if s.migCache.valid &&
				s.migCache.postReady &&
				len(s.migCache.entries) > 0 &&
				!s.migCache.cachedAt.IsZero() &&
				now.Sub(s.migCache.cachedAt) >= 0 &&
				now.Sub(s.migCache.cachedAt) < ttl &&
				postReadyMigrationKeyMatch(s.migCache.key, prBefore) {
				entries := slices.Clone(s.migCache.entries)
				s.migMu.Unlock()
				return entries, nil
			}
			s.migMu.Unlock()
		}
		fullBefore, fullCacheable = migrationCacheKey(bootID, dbPath, uid, gid, hasACL)
		if fullCacheable {
			s.migMu.Lock()
			if s.migCache.valid && !s.migCache.postReady && s.migCache.key == fullBefore {
				entries := slices.Clone(s.migCache.entries)
				s.migMu.Unlock()
				return entries, nil
			}
			s.migMu.Unlock()
		}
	} else {
		fullBefore, fullCacheable = migrationCacheKey(bootID, dbPath, uid, gid, hasACL)
		if fullCacheable {
			s.migMu.Lock()
			if s.migCache.valid && !s.migCache.postReady && s.migCache.key == fullBefore {
				entries := slices.Clone(s.migCache.entries)
				s.migMu.Unlock()
				return entries, nil
			}
			s.migMu.Unlock()
		}
	}
	if !prBeforeOK && !fullCacheable {
		s.migMu.Lock()
		s.migCache = t3MigrationCache{}
		s.migMu.Unlock()
	}
	entries, err := reader.ReadT3Migrations(ctx)
	if err != nil {
		s.migMu.Lock()
		s.migCache = t3MigrationCache{}
		s.migMu.Unlock()
		return nil, err
	}
	if postReadyMode && prBeforeOK && len(entries) > 0 {
		prAfter, prAfterOK := migrationPostReadyCacheKey(bootID, dbPath, uid, gid, hasACL)
		confirmed := confirmPostReady == nil || confirmPostReady()
		now := s.currentMigTime()
		s.migMu.Lock()
		if prAfterOK && confirmed && postReadyMigrationKeyMatch(prBefore, prAfter) {
			s.migCache = t3MigrationCache{
				valid:     true,
				postReady: true,
				cachedAt:  now,
				key:       prAfter,
				entries:   slices.Clone(entries),
			}
		} else {
			s.migCache = t3MigrationCache{}
		}
		s.migMu.Unlock()
		return entries, nil
	}
	if fullCacheable {
		fullAfter, fullAfterOK := migrationCacheKey(bootID, dbPath, uid, gid, hasACL)
		s.migMu.Lock()
		if fullAfterOK && fullAfter == fullBefore {
			s.migCache = t3MigrationCache{
				valid:     true,
				postReady: false,
				key:       fullAfter,
				entries:   slices.Clone(entries),
			}
		} else {
			s.migCache = t3MigrationCache{}
		}
		s.migMu.Unlock()
	}
	return entries, nil
}

func (s *Server) observeT3Migrations(ctx context.Context, st *Status) {
	reader, ok := s.Agent.(T3MigrationReader)
	if !ok {
		return
	}
	if bootBefore, quiescent := s.quiescentStoppedBootID(); quiescent {
		entries, err := s.readT3MigrationsCached(ctx, reader, bootBefore, false, nil)
		if err != nil {
			st.VerifiedMigrationState = domain.T3MigrationStatePending
			return
		}
		if bootAfter, quiescentAfter := s.quiescentStoppedBootID(); quiescentAfter && bootAfter == bootBefore {
			st.VerifiedMigrationState = domain.T3MigrationStateAtRest
			st.RecordedMigrations = entries
			st.ObservedProcessBootID = bootBefore
			st.CurrentProcessBootID = bootAfter
			if runID := s.drain.RunOpID(); runID != "" {
				st.ObservedRunOpID = runID
			} else {
				st.ObservedRunOpID = s.getLastMigrationRunOpID()
			}
			return
		}
		st.VerifiedMigrationState = domain.T3MigrationStatePending
		return
	}
	bootBefore := st.CurrentProcessBootID
	if bootBefore <= 0 {
		bootBefore = s.currentBootID()
	}
	runOpBefore := st.RunOpID
	restartsBefore := st.Restarts
	sameRunning := func() bool {
		cur := s.Runtime.Status()
		return cur.RuntimeRunning && cur.Restarts == restartsBefore && s.currentBootID() == bootBefore && s.drain.RunOpID() == runOpBefore
	}
	if st.RuntimeRunning && bootBefore > 0 {
		ready, probed := s.probeRuntimeReady(ctx)
		if !probed {
			st.VerifiedMigrationState = domain.T3MigrationStatePending
			return
		}
		if !ready || !sameRunning() {
			falseVal := false
			st.RuntimeReady = &falseVal
			st.VerifiedMigrationState = domain.T3MigrationStatePending
			return
		}
		entries, err := s.readT3MigrationsCached(ctx, reader, bootBefore, true, sameRunning)
		if !sameRunning() {
			falseVal := false
			st.RuntimeReady = &falseVal
			st.VerifiedMigrationState = domain.T3MigrationStatePending
			return
		}
		trueVal := true
		st.RuntimeReady = &trueVal
		if err == nil {
			st.VerifiedMigrationState = domain.T3MigrationStatePostReady
			st.RecordedMigrations = entries
			st.ObservedProcessBootID = bootBefore
			st.ObservedRunOpID = runOpBefore
			st.CurrentProcessBootID = bootBefore
			return
		}
	}
	st.VerifiedMigrationState = domain.T3MigrationStatePending
}

func (s *Server) managedPolicyAvailable() bool {
	return managedPolicyReady(s.ManagedPolicyPath, s.ManagedPolicyLinkPath)
}

func (s *Server) migrateSubscriptionState(ctx context.Context, allowDrivers []string) ([]string, error) {
	found, err := s.Agent.ScrubSubscriptions(ctx, true, allowDrivers)
	if err != nil {
		return nil, fmt.Errorf("check personal subscription credentials: %w", err)
	}
	if len(found) == 0 {
		return nil, nil
	}
	s.Runtime.Stop()
	s.drain.ResetForRun("")
	s.setAppliedPolicyRunOpID("")
	s.setCapabilityBaseline(nil)
	removed, err := s.Agent.ScrubSubscriptions(ctx, false, allowDrivers)
	removed = SanitizeScrubbedSubscriptionPaths(removed)
	if len(removed) > 0 {
		s.Logger.Warn("removed personal subscription credentials before starting the runtime", "files", removed)
	}
	if err != nil {
		return removed, fmt.Errorf("remove personal subscription credentials: %w", err)
	}
	return removed, nil
}

type capabilityPlanInfo struct {
	digest           string
	revision         int64
	revisionOK       bool
	projectionMetaOK bool
	hasMCP           bool
}

type capabilityPlanField struct {
	keyStart             int
	keyEnd               int
	valStart             int
	valEnd               int
	needsCompactOrEscape bool
}

const (
	capPlanMaxFastDepth = 64

	jsonContainerObject byte = iota
	jsonContainerArray
)

const (
	swarLo1        uint64 = 0x0101010101010101
	swarHi80       uint64 = 0x8080808080808080
	swarMinSafe    uint64 = 0x2727272727272727
	swarAngleMask  uint64 = 0x9d9d9d9d9d9d9d9d
	swarAngleMatch uint64 = 0x1c1c1c1c1c1c1c1c
)

const (
	strCharPlain uint8 = iota
	strCharControl
	strCharQuote
	strCharEscape
	strCharHTML
	strCharE2
)

const emptyJSONObjectSHA256 = "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"

var (
	keyRevisionBytes = []byte("revision")
	keyMCPBytes      = []byte("mcp")
	literalNullBytes = []byte("null")

	jsonOpenBrace  = []byte("{")
	jsonCloseBrace = []byte("}")
	jsonQuote      = []byte("\"")
	jsonCommaQuote = []byte(",\"")
	jsonQuoteColon = []byte("\":")

	escHTMLlt = []byte(`\u003c`)
	escHTMLgt = []byte(`\u003e`)
	escHTMLam = []byte(`\u0026`)
	escU2028  = []byte(`\u2028`)
	escU2029  = []byte(`\u2029`)
)

var jsonStringSpecial = [256]uint8{
	0x00: strCharControl, 0x01: strCharControl, 0x02: strCharControl, 0x03: strCharControl,
	0x04: strCharControl, 0x05: strCharControl, 0x06: strCharControl, 0x07: strCharControl,
	0x08: strCharControl, 0x09: strCharControl, 0x0a: strCharControl, 0x0b: strCharControl,
	0x0c: strCharControl, 0x0d: strCharControl, 0x0e: strCharControl, 0x0f: strCharControl,
	0x10: strCharControl, 0x11: strCharControl, 0x12: strCharControl, 0x13: strCharControl,
	0x14: strCharControl, 0x15: strCharControl, 0x16: strCharControl, 0x17: strCharControl,
	0x18: strCharControl, 0x19: strCharControl, 0x1a: strCharControl, 0x1b: strCharControl,
	0x1c: strCharControl, 0x1d: strCharControl, 0x1e: strCharControl, 0x1f: strCharControl,
	'"':  strCharQuote,
	'&':  strCharHTML,
	'<':  strCharHTML,
	'>':  strCharHTML,
	'\\': strCharEscape,
	0xe2: strCharE2,
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func equalFoldASCII(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func inspectCapabilityPlan(plan json.RawMessage) capabilityPlanInfo {
	if len(plan) == 0 {
		return capabilityPlanInfo{revisionOK: true, projectionMetaOK: true}
	}
	if info, ok := inspectCapabilityPlanFast(plan); ok {
		return info
	}
	return inspectCapabilityPlanSlow(plan)
}

func inspectCapabilityPlanSlow(plan json.RawMessage) capabilityPlanInfo {
	if len(plan) == 0 {
		return capabilityPlanInfo{revisionOK: true, projectionMetaOK: true}
	}
	var info capabilityPlanInfo
	var revMeta struct {
		Revision int64 `json:"revision"`
	}
	revErr := json.Unmarshal(plan, &revMeta)
	info.revision = revMeta.Revision
	info.revisionOK = revErr == nil

	var projMeta struct {
		Revision int64
		MCP      []json.RawMessage
	}
	if json.Unmarshal(plan, &projMeta) == nil {
		info.projectionMetaOK = true
		info.hasMCP = len(projMeta.MCP) > 0
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal(plan, &fields) == nil && fields != nil {
		delete(fields, "revision")
		if canonical, err := json.Marshal(fields); err == nil {
			sum := sha256.Sum256(canonical)
			info.digest = hex.EncodeToString(sum[:])
		}
	}
	return info
}

func inspectCapabilityPlanFast(plan json.RawMessage) (capabilityPlanInfo, bool) {
	n := len(plan)
	i := 0
	for i < n && isJSONSpace(plan[i]) {
		i++
	}
	if i >= n || plan[i] != '{' {
		return capabilityPlanInfo{}, false
	}
	i++
	for i < n && isJSONSpace(plan[i]) {
		i++
	}
	if i >= n {
		return capabilityPlanInfo{}, false
	}
	if plan[i] == '}' {
		i++
		for i < n && isJSONSpace(plan[i]) {
			i++
		}
		if i != n {
			return capabilityPlanInfo{}, false
		}
		return capabilityPlanInfo{
			digest:           emptyJSONObjectSHA256,
			revisionOK:       true,
			projectionMetaOK: true,
		}, true
	}

	var fieldsArr [16]capabilityPlanField
	fields := fieldsArr[:0]

	var (
		revision         int64
		seenRevision     bool
		seenMCP          bool
		projectionMetaOK = true
		hasMCP           bool
	)

	for {
		if i >= n || plan[i] != '"' {
			return capabilityPlanInfo{}, false
		}
		keyStart := i + 1
		i++
		for i < n {
			c := plan[i]
			if c == '"' {
				break
			}
			if c < 0x20 || c >= 0x80 || c == '\\' || c == '<' || c == '>' || c == '&' {
				return capabilityPlanInfo{}, false
			}
			i++
		}
		if i >= n || plan[i] != '"' {
			return capabilityPlanInfo{}, false
		}
		keyEnd := i
		i++

		for i < n && isJSONSpace(plan[i]) {
			i++
		}
		if i >= n || plan[i] != ':' {
			return capabilityPlanInfo{}, false
		}
		i++

		for i < n && isJSONSpace(plan[i]) {
			i++
		}
		if i >= n {
			return capabilityPlanInfo{}, false
		}

		valStart := i
		valEnd, needsCompact, ok := scanJSONValue(plan, i)
		if !ok {
			return capabilityPlanInfo{}, false
		}
		i = valEnd

		key := plan[keyStart:keyEnd]
		switch {
		case bytes.Equal(key, keyRevisionBytes):
			if seenRevision {
				return capabilityPlanInfo{}, false
			}
			seenRevision = true
			rev, ok := parseFastRevision(plan[valStart:valEnd])
			if !ok {
				return capabilityPlanInfo{}, false
			}
			revision = rev
		case equalFoldASCII(key, keyRevisionBytes):
			return capabilityPlanInfo{}, false
		default:
			if bytes.Equal(key, keyMCPBytes) {
				if seenMCP {
					return capabilityPlanInfo{}, false
				}
				seenMCP = true
				projectionMetaOK, hasMCP = inspectFastMCP(plan[valStart:valEnd])
			} else if equalFoldASCII(key, keyMCPBytes) {
				return capabilityPlanInfo{}, false
			}
			fields = append(fields, capabilityPlanField{
				keyStart:             keyStart,
				keyEnd:               keyEnd,
				valStart:             valStart,
				valEnd:               valEnd,
				needsCompactOrEscape: needsCompact,
			})
		}

		for i < n && isJSONSpace(plan[i]) {
			i++
		}
		if i >= n {
			return capabilityPlanInfo{}, false
		}
		if plan[i] == ',' {
			i++
			for i < n && isJSONSpace(plan[i]) {
				i++
			}
			continue
		}
		if plan[i] == '}' {
			i++
			break
		}
		return capabilityPlanInfo{}, false
	}

	for i < n && isJSONSpace(plan[i]) {
		i++
	}
	if i != n {
		return capabilityPlanInfo{}, false
	}

	if len(fields) == 0 {
		return capabilityPlanInfo{
			digest:           emptyJSONObjectSHA256,
			revision:         revision,
			revisionOK:       true,
			projectionMetaOK: projectionMetaOK,
			hasMCP:           hasMCP,
		}, true
	}

	if len(fields) > 1 {
		sorted := true
		for j := 1; j < len(fields); j++ {
			c := bytes.Compare(plan[fields[j-1].keyStart:fields[j-1].keyEnd], plan[fields[j].keyStart:fields[j].keyEnd])
			if c == 0 {
				return capabilityPlanInfo{}, false
			}
			if c > 0 {
				sorted = false
			}
		}
		if !sorted {
			slices.SortFunc(fields, func(a, b capabilityPlanField) int {
				return bytes.Compare(plan[a.keyStart:a.keyEnd], plan[b.keyStart:b.keyEnd])
			})
			for j := 1; j < len(fields); j++ {
				if bytes.Equal(plan[fields[j-1].keyStart:fields[j-1].keyEnd], plan[fields[j].keyStart:fields[j].keyEnd]) {
					return capabilityPlanInfo{}, false
				}
			}
		}
	}

	h := sha256.New()
	_, _ = h.Write(jsonOpenBrace)
	for idx, f := range fields {
		if idx == 0 {
			_, _ = h.Write(jsonQuote)
		} else {
			_, _ = h.Write(jsonCommaQuote)
		}
		_, _ = h.Write(plan[f.keyStart:f.keyEnd])
		_, _ = h.Write(jsonQuoteColon)
		val := plan[f.valStart:f.valEnd]
		if f.needsCompactOrEscape {
			writeCompactedJSONToHash(h, val)
		} else {
			_, _ = h.Write(val)
		}
	}
	_, _ = h.Write(jsonCloseBrace)

	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	var hexBuf [sha256.Size * 2]byte
	hex.Encode(hexBuf[:], sum[:])
	return capabilityPlanInfo{
		digest:           string(hexBuf[:]),
		revision:         revision,
		revisionOK:       true,
		projectionMetaOK: projectionMetaOK,
		hasMCP:           hasMCP,
	}, true
}

func parseFastRevision(val []byte) (int64, bool) {
	if bytes.Equal(val, literalNullBytes) {
		return 0, true
	}
	n, err := strconv.ParseInt(string(val), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func inspectFastMCP(val []byte) (projectionMetaOK, hasMCP bool) {
	if bytes.Equal(val, literalNullBytes) {
		return true, false
	}
	if len(val) == 0 || val[0] != '[' {
		return false, false
	}
	j := 1
	for j < len(val) && isJSONSpace(val[j]) {
		j++
	}
	if j < len(val) && val[j] == ']' {
		return true, false
	}
	return true, true
}

func scanJSONValue(data []byte, i int) (end int, needsCompact bool, ok bool) {
	n := len(data)
	var stack [capPlanMaxFastDepth]byte
	depth := 0

expectValue:
	if i >= n {
		return 0, false, false
	}
	switch data[i] {
	case '"':
		var strNeedsEscape bool
		i, strNeedsEscape, ok = scanJSONString(data, i)
		if !ok {
			return 0, false, false
		}
		if strNeedsEscape {
			needsCompact = true
		}
	case '{':
		i++
		if i < n && isJSONSpace(data[i]) {
			needsCompact = true
			for i < n && isJSONSpace(data[i]) {
				i++
			}
		}
		if i >= n {
			return 0, false, false
		}
		if data[i] == '}' {
			i++
			break
		}
		if depth >= capPlanMaxFastDepth {
			return 0, false, false
		}
		stack[depth] = jsonContainerObject
		depth++
		goto expectObjectKey
	case '[':
		i++
		if i < n && isJSONSpace(data[i]) {
			needsCompact = true
			for i < n && isJSONSpace(data[i]) {
				i++
			}
		}
		if i >= n {
			return 0, false, false
		}
		if data[i] == ']' {
			i++
			break
		}
		if depth >= capPlanMaxFastDepth {
			return 0, false, false
		}
		stack[depth] = jsonContainerArray
		depth++
		goto expectValue
	case 't':
		if i+4 > n || data[i+1] != 'r' || data[i+2] != 'u' || data[i+3] != 'e' {
			return 0, false, false
		}
		i += 4
	case 'f':
		if i+5 > n || data[i+1] != 'a' || data[i+2] != 'l' || data[i+3] != 's' || data[i+4] != 'e' {
			return 0, false, false
		}
		i += 5
	case 'n':
		if i+4 > n || data[i+1] != 'u' || data[i+2] != 'l' || data[i+3] != 'l' {
			return 0, false, false
		}
		i += 4
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		i, ok = scanJSONNumber(data, i)
		if !ok {
			return 0, false, false
		}
	default:
		return 0, false, false
	}

	for depth > 0 {
		if i < n && isJSONSpace(data[i]) {
			needsCompact = true
			for i < n && isJSONSpace(data[i]) {
				i++
			}
		}
		if i >= n {
			return 0, false, false
		}
		if stack[depth-1] == jsonContainerArray {
			if data[i] == ',' {
				i++
				if i < n && isJSONSpace(data[i]) {
					needsCompact = true
					for i < n && isJSONSpace(data[i]) {
						i++
					}
				}
				goto expectValue
			}
			if data[i] == ']' {
				i++
				depth--
				continue
			}
			return 0, false, false
		}
		if data[i] == ',' {
			i++
			if i < n && isJSONSpace(data[i]) {
				needsCompact = true
				for i < n && isJSONSpace(data[i]) {
					i++
				}
			}
			goto expectObjectKey
		}
		if data[i] == '}' {
			i++
			depth--
			continue
		}
		return 0, false, false
	}
	return i, needsCompact, true

expectObjectKey:
	if i >= n || data[i] != '"' {
		return 0, false, false
	}
	{
		var strNeedsEscape bool
		i, strNeedsEscape, ok = scanJSONString(data, i)
		if !ok {
			return 0, false, false
		}
		if strNeedsEscape {
			needsCompact = true
		}
	}
	if i < n && isJSONSpace(data[i]) {
		needsCompact = true
		for i < n && isJSONSpace(data[i]) {
			i++
		}
	}
	if i >= n || data[i] != ':' {
		return 0, false, false
	}
	i++
	if i < n && isJSONSpace(data[i]) {
		needsCompact = true
		for i < n && isJSONSpace(data[i]) {
			i++
		}
	}
	goto expectValue
}

func specialStringMask64(w uint64) uint64 {
	masked := (w & swarAngleMask) ^ swarAngleMatch
	return w | (w - swarMinSafe) | (masked - swarLo1)
}

func hasPotentialSpecialStringByte64(w uint64) bool {
	return specialStringMask64(w)&swarHi80 != 0
}

func scanJSONString(data []byte, i int) (int, bool, bool) {
	n := len(data)
	i++
	needsEscape := false
	for {
		for i+16 <= n {
			s := data[i : i+16]
			w0 := binary.LittleEndian.Uint64(s)
			w1 := binary.LittleEndian.Uint64(s[8:])
			if (specialStringMask64(w0)|specialStringMask64(w1))&swarHi80 != 0 {
				break
			}
			i += 16
		}
		for i+8 <= n {
			if hasPotentialSpecialStringByte64(binary.LittleEndian.Uint64(data[i:])) {
				break
			}
			i += 8
		}
		for i < n && jsonStringSpecial[data[i]] == strCharPlain {
			i++
		}
		if i >= n {
			return 0, false, false
		}
		switch jsonStringSpecial[data[i]] {
		case strCharQuote:
			return i + 1, needsEscape, true
		case strCharEscape:
			i++
			if i >= n {
				return 0, false, false
			}
			switch data[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= n || !isHexByte(data[i+1]) || !isHexByte(data[i+2]) || !isHexByte(data[i+3]) || !isHexByte(data[i+4]) {
					return 0, false, false
				}
				i += 5
			default:
				return 0, false, false
			}
		case strCharHTML:
			needsEscape = true
			i++
		case strCharE2:
			if i+2 < n && data[i+1] == 0x80 && (data[i+2] == 0xA8 || data[i+2] == 0xA9) {
				needsEscape = true
				i += 3
			} else {
				i++
			}
		default:
			return 0, false, false
		}
	}
}

func scanJSONNumber(data []byte, i int) (int, bool) {
	n := len(data)
	if i < n && data[i] == '-' {
		i++
	}
	if i >= n {
		return 0, false
	}
	if data[i] == '0' {
		i++
	} else if data[i] >= '1' && data[i] <= '9' {
		i++
		for i < n && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < n && data[i] == '.' {
		i++
		if i >= n || data[i] < '0' || data[i] > '9' {
			return 0, false
		}
		i++
		for i < n && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	if i < n && (data[i] == 'e' || data[i] == 'E') {
		i++
		if i < n && (data[i] == '+' || data[i] == '-') {
			i++
		}
		if i >= n || data[i] < '0' || data[i] > '9' {
			return 0, false
		}
		i++
		for i < n && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	return i, true
}

func writeCompactedJSONToHash(h hash.Hash, raw []byte) {
	var buf [4096]byte
	w := 0
	flush := func() {
		if w > 0 {
			_, _ = h.Write(buf[:w])
			w = 0
		}
	}
	writeBytes := func(p []byte) {
		if len(p) == 0 {
			return
		}
		if len(p) >= len(buf)-w {
			flush()
			if len(p) >= len(buf) {
				_, _ = h.Write(p)
				return
			}
		}
		w += copy(buf[w:], p)
	}

	inString := false
	start := 0
	n := len(raw)
	for i := 0; i < n; {
		if !inString {
			c := raw[i]
			if isJSONSpace(c) {
				writeBytes(raw[start:i])
				i++
				for i < n && isJSONSpace(raw[i]) {
					i++
				}
				start = i
				continue
			}
			if c == '"' {
				inString = true
			}
			i++
			continue
		}
		for i+16 <= n {
			s := raw[i : i+16]
			w0 := binary.LittleEndian.Uint64(s)
			w1 := binary.LittleEndian.Uint64(s[8:])
			if (specialStringMask64(w0)|specialStringMask64(w1))&swarHi80 != 0 {
				break
			}
			i += 16
		}
		for i+8 <= n {
			if hasPotentialSpecialStringByte64(binary.LittleEndian.Uint64(raw[i:])) {
				break
			}
			i += 8
		}
		for i < n && jsonStringSpecial[raw[i]] == strCharPlain {
			i++
		}
		if i >= n {
			break
		}
		switch jsonStringSpecial[raw[i]] {
		case strCharQuote:
			inString = false
			i++
		case strCharEscape:
			i += 2
		case strCharHTML:
			writeBytes(raw[start:i])
			switch raw[i] {
			case '<':
				writeBytes(escHTMLlt)
			case '>':
				writeBytes(escHTMLgt)
			case '&':
				writeBytes(escHTMLam)
			}
			i++
			start = i
		case strCharE2:
			if i+2 < n && raw[i+1] == 0x80 && (raw[i+2] == 0xA8 || raw[i+2] == 0xA9) {
				writeBytes(raw[start:i])
				if raw[i+2] == 0xA8 {
					writeBytes(escU2028)
				} else {
					writeBytes(escU2029)
				}
				i += 3
				start = i
			} else {
				i++
			}
		default:
			i++
		}
	}
	writeBytes(raw[start:])
	flush()
}

func (s *Server) isStaleCapabilityRevisionInfo(info capabilityPlanInfo) bool {
	if !info.revisionOK {
		return false
	}
	if info.revision < s.latestRevision {
		s.Logger.Info("skipped stale capability plan", "revision", info.revision, "latest_revision", s.latestRevision)
		return true
	}
	return false
}

func (s *Server) commitCapabilityRevisionInfo(info capabilityPlanInfo) {
	if !info.revisionOK {
		return
	}
	if info.revision > s.latestRevision {
		s.latestRevision = info.revision
	}
}

func (s *Server) acceptCapabilityRevisionInfo(info capabilityPlanInfo) bool {
	if s.isStaleCapabilityRevisionInfo(info) {
		return true
	}
	s.commitCapabilityRevisionInfo(info)
	return false
}

func (s *Server) reloadAfterSyncWithPlan(ctx context.Context, info capabilityPlanInfo, syncErr error) string {
	var applyErr *CapabilityApplyError
	if syncErr != nil && !errors.As(syncErr, &applyErr) {
		return ""
	}
	digest := info.digest
	if syncErr == nil && digest != "" && digest == s.appliedPlan {
		return ""
	}
	s.appliedPlan = ""
	if err := s.Agent.SignalProviderReload(ctx, info.revision); err != nil {
		s.Logger.Warn("signal provider session reload", "error", err)
		return "provider session reload was not signalled; agent sessions pick up the new configuration when they restart: " + err.Error()
	}
	if syncErr == nil {
		s.appliedPlan = digest
	}
	s.Logger.Info("provider session reload signalled", "revision", info.revision)
	return ""
}

func planDigest(plan json.RawMessage) string {
	return inspectCapabilityPlan(plan).digest
}

func (s *Server) syncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error) {
	if len(plan) == 0 {
		return CapabilityReport{}, nil
	}
	report, err := s.Agent.SyncCapabilities(ctx, plan)
	for _, w := range report.Warnings {
		s.Logger.Warn("capability sync", "warning", w)
	}
	if err != nil {
		return report, fmt.Errorf("sync capabilities: %w", err)
	}
	if len(report.Warnings) == 0 {
		s.Logger.Info("capabilities synced")
	}
	return report, nil
}

func prelaunchFiles(files []File) []File {
	for i := len(files) - 1; i >= 0; i-- {
		if path.Clean(files[i].Path) == EnvironmentIDFilePath && !files[i].Delete && !files[i].MergeJSON {
			return []File{files[i]}
		}
	}
	return nil
}

func prelaunchWrittenByFiles(files, prelaunch []File) bool {
	if len(prelaunch) == 0 {
		return false
	}
	for i := len(files) - 1; i >= 0; i-- {
		if path.Clean(files[i].Path) == EnvironmentIDFilePath {
			return !files[i].Delete && !files[i].MergeJSON
		}
	}
	return false
}

func previewPortsEnv(ports []int) string {
	if len(ports) == 0 || len(ports) > 32 {
		return ""
	}
	values := make([]string, len(ports))
	for i, port := range ports {
		if port < 1 || port > 65535 || slices.Contains(ports[:i], port) {
			return ""
		}
		values[i] = strconv.Itoa(port)
	}
	return strings.Join(values, ",")
}

func warmStartDigest(req Request, personalLoginDrivers []string) string {
	return warmStartDigestWithPlan(req, personalLoginDrivers, planDigest(req.Capabilities))
}

func warmStartDigestWithPlan(req Request, personalLoginDrivers []string, capabilityDigest string) string {
	h := sha256.New()
	writeStr := func(v string) {
		_, _ = io.WriteString(h, strconv.Itoa(len(v))+":")
		_, _ = io.WriteString(h, v)
		_, _ = io.WriteString(h, ";")
	}
	writeBool := func(v bool) {
		if v {
			_, _ = io.WriteString(h, "1;")
		} else {
			_, _ = io.WriteString(h, "0;")
		}
	}
	envKeys := slices.Sorted(maps.Keys(req.Env))
	writeStr("env:" + strconv.Itoa(len(envKeys)))
	for _, k := range envKeys {
		writeStr(k)
		writeStr(req.Env[k])
	}
	writeStr("files:" + strconv.Itoa(len(req.Files)))
	for _, f := range req.Files {
		writeStr(path.Clean(f.Path))
		writeStr(f.Content)
		writeStr(strconv.FormatUint(uint64(f.Mode), 10))
		writeBool(f.Delete)
		writeBool(f.MergeJSON)
		mlKeys := slices.Sorted(maps.Keys(f.ModelLists))
		writeStr(strconv.Itoa(len(mlKeys)))
		for _, mk := range mlKeys {
			writeStr(mk)
			vals := f.ModelLists[mk]
			writeStr(strconv.Itoa(len(vals)))
			for _, mv := range vals {
				writeStr(mv)
			}
		}
	}
	secrets := slices.Clone(req.Secrets)
	slices.SortFunc(secrets, func(a, b SecretFile) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	writeStr("secrets:" + strconv.Itoa(len(secrets)))
	for _, sec := range secrets {
		writeStr(sec.Name)
		writeStr(sec.Content)
	}
	writeStr("plan:" + capabilityDigest)
	writeStr("policy:" + string(req.ManagedPolicy))
	if req.T3SecretStoreKey != "" {
		keySum := sha256.Sum256([]byte(req.T3SecretStoreKey))
		writeStr("t3key:" + hex.EncodeToString(keySum[:]))
	} else {
		writeStr("t3key:")
	}
	writeStr("personal:" + strconv.Itoa(len(personalLoginDrivers)))
	for _, drv := range personalLoginDrivers {
		writeStr(drv)
	}
	if req.ManagedProjection != nil {
		digest := projectionInputDigest(req.ManagedProjection)
		writeStr("projection:" + hex.EncodeToString(digest[:]))
	} else {
		writeStr("projection:")
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum)
}
