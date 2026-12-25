package oginit

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	valid   bool
	key     t3MigrationCacheKey
	entries []T3MigrationEntry
}

type PeerUID func(conn net.Conn) (uint32, error)

const (
	defaultDiskUsageTTL         = 30 * time.Second
	defaultDiskUsageErrCooldown = 2 * time.Second
	diskUsageRefreshTimeout     = 10 * time.Second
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
	diskWorkspaceBytes      int64
	diskAgentHomeBytes      int64
	diskRefreshing          bool
	migMu                   sync.Mutex
	migCache                t3MigrationCache
	migPathHasACL           func(string) bool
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
		var plan struct {
			Revision int64
			MCP      []json.RawMessage
		}
		if (len(req.Capabilities) > 0 && json.Unmarshal(req.Capabilities, &plan) != nil) || plan.Revision != p.CapabilityRevision || len(plan.MCP) != 0 {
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
	s.projection = cloneManagedProjection(req.ManagedProjection)
	s.projectionInputDigest = projectionInputDigest(req.ManagedProjection)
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

func (s *Server) dirReady(dir string, uid, gid uint32, override func(string, uint32, uint32) error) bool {
	if dir == "" {
		return false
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
		fw := FrameWriter{W: conn}
		err := s.Agent.PackVolumes(ctx, fw, format)
		if cerr := fw.Close(); err == nil {
			err = cerr
		}
		respond(err)
		return
	}
	fr := &FrameReader{R: br}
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
			if err := ValidateManagedPolicy(req.ManagedPolicy); err != nil {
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
		if s.isStaleCapabilityRevision(req.Capabilities) {
			return s.staleStartResponse(s.lastConfigSeq.Load())
		}
		if err := s.validateProjectionRequest(req); err != nil {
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
		digest := warmStartDigest(req, personalLoginDrivers)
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
				s.commitCapabilityRevision(req.Capabilities)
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
			s.commitCapabilityRevision(req.Capabilities)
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
		scrubStart := time.Now()
		scrubbedNow, err := s.migrateSubscriptionState(ctx, personalLoginDrivers)
		timings.ScrubMS = MSPtr(time.Since(scrubStart))
		scrubbed := mergeSortedUnique(carryScrubbed, scrubbedNow)
		if req.RunOpID != "" {
			s.setRunReceipts(req.RunOpID, carryRemoved, scrubbed)
		}
		if err != nil {
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(err)
			response.Removed = carryRemoved
			response.ScrubbedSubscriptions = scrubbed
			response.Timings = timings
			return response
		}
		s.setPersonalLoginDrivers(personalLoginDrivers)
		filesSecretsStart := time.Now()
		if err := s.Agent.WriteFiles(ctx, req.Files); err != nil {
			timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(err)
			response.Removed = carryRemoved
			response.ScrubbedSubscriptions = scrubbed
			response.Timings = timings
			return response
		}
		if len(req.Secrets) > 0 && s.SecretsDir != "" {
			if verr := s.verifyDir(s.SecretsDir, s.SecretsUID, s.SecretsGID, nil); verr != nil {
				timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
				timings.TotalMS = MSPtr(time.Since(opStart))
				response := fail(verr)
				response.Removed = carryRemoved
				response.ScrubbedSubscriptions = scrubbed
				response.Timings = timings
				return response
			}
		}
		if len(req.Secrets) > 0 || !s.canSkipEmptySecretsWrite() {
			if err := s.Agent.WriteSecrets(ctx, req.Secrets); err != nil {
				timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
				timings.TotalMS = MSPtr(time.Since(opStart))
				response := fail(err)
				response.Removed = carryRemoved
				response.ScrubbedSubscriptions = scrubbed
				response.Timings = timings
				return response
			}
		}
		timings.FilesSecretsMS = MSPtr(time.Since(filesSecretsStart))
		capSyncStart := time.Now()
		var report CapabilityReport
		var syncErr error
		if projection == nil {
			report, syncErr = s.syncCapabilities(ctx, req.Capabilities)
		}
		timings.CapSyncMS = MSPtr(time.Since(capSyncStart))
		removed := mergeSortedUnique(carryRemoved, report.Removed)
		if req.RunOpID != "" {
			s.setRunReceipts(req.RunOpID, removed, scrubbed)
		}
		var applyErr *CapabilityApplyError
		if syncErr != nil && !errors.As(syncErr, &applyErr) {
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(syncErr)
			response.Warnings, response.Removed, response.ScrubbedSubscriptions = report.Warnings, removed, scrubbed
			response.Timings = timings
			return response
		}
		policyRollback := func() {}
		if len(req.ManagedPolicy) > 0 {
			policyRollback, err = stageManagedPolicy(s.ManagedPolicyPath, req.ManagedPolicy)
			if err != nil {
				timings.TotalMS = MSPtr(time.Since(opStart))
				response := fail(err)
				response.Warnings, response.Removed, response.ScrubbedSubscriptions = report.Warnings, removed, scrubbed
				response.Timings = timings
				return response
			}
		}
		projectionRollback, err := s.stageManagedProjection(projection)
		if err != nil {
			policyRollback()
			timings.TotalMS = MSPtr(time.Since(opStart))
			response := fail(err)
			response.Warnings, response.Removed, response.ScrubbedSubscriptions = report.Warnings, removed, scrubbed
			response.PolicyReceipt = s.managedProjectionReceipt()
			response.Timings = timings
			return response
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
		var startErr error
		if req.ColdStartReservationID != "" {
			cr, ok := s.Runtime.(ColdStartReservationRuntime)
			if !ok {
				startErr = errors.New("cold-start reservation is not supported by this runtime")
			} else {
				startErr = cr.StartFromQuiescentReservation(req.ColdStartReservationID, startEnv, prelaunchFiles(req.Files))
			}
		} else {
			startErr = s.Runtime.Start(startEnv, prelaunchFiles(req.Files))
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
			timings.TotalMS = MSPtr(time.Since(opStart))
			s.appliedPlan = ""
			response := fail(startErr)
			response.PolicyReceipt = s.managedProjectionReceipt()
			response.Warnings, response.Removed, response.ScrubbedSubscriptions = report.Warnings, removed, scrubbed
			response.Timings = timings
			return response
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
		if applyErr == nil {
			s.appliedPlan = planDigest(req.Capabilities)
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
			var meta struct {
				Revision int64
				MCP      []json.RawMessage
			}
			if p == nil || s.projectionPending != nil || req.RunOpID != p.RunOpID || req.ConfigSeq != p.ConfigSeq || s.drain.RunOpID() != p.RunOpID || json.Unmarshal(req.Capabilities, &meta) != nil || meta.Revision != p.CapabilityRevision || len(meta.MCP) != 0 || !projectionMatches(s.managedProjectionReceipt(), p) {
				return fail(errors.New("managed capabilities require the active projection"))
			}
		}
		managedProjectionActive := s.projection != nil
		var stale bool
		if managedProjectionActive {
			stale = s.isStaleCapabilityRevision(req.Capabilities)
		} else {
			stale = s.acceptCapabilityRevision(req.Capabilities)
		}
		if stale {
			return Response{OK: true, Stale: true}
		}
		s.clearWarmDigest()
		report, err := s.syncCapabilities(ctx, req.Capabilities)
		if len(report.Removed) > 0 {
			s.appliedPlan = ""
		}
		if w := s.reloadAfterSync(ctx, req.Capabilities, err); w != "" {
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
			s.commitCapabilityRevision(req.Capabilities)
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
		if err := ValidateACPInstalls(req.ACP); err != nil {
			return fail(err)
		}
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		if req.ColdStartReservationID != "" {
			resCtx, exitRes, rerr := s.enterColdStartReservation(ctx, req.ColdStartReservationID)
			if rerr != nil {
				return fail(rerr)
			}
			defer exitRes()
			ctx = resCtx
		} else {
			finishUnreserved, uerr := s.beginUnreservedMutation()
			if uerr != nil {
				return fail(uerr)
			}
			defer finishUnreserved()
		}
		res := s.Agent.InstallACP(ctx, req.ACP, req.Env)
		for _, r := range res {
			if !r.OK || !r.Cached {
				s.clearWarmDigest()
			}
			if r.OK {
				s.Logger.Info("acp agent installed", "agent", r.Key, "version", r.Version, "cached", r.Cached)
			} else {
				s.Logger.Warn("acp agent install failed", "agent", r.Key, "version", r.Version, "error", r.Error)
			}
		}
		return Response{OK: true, ACP: res}
	case OpInstallCLI:
		if err := ValidateACPInstalls(req.CLI); err != nil {
			return fail(err)
		}
		if err := ValidateEnv(req.Env); err != nil {
			return fail(err)
		}
		if req.ColdStartReservationID != "" {
			resCtx, exitRes, rerr := s.enterColdStartReservation(ctx, req.ColdStartReservationID)
			if rerr != nil {
				return fail(rerr)
			}
			defer exitRes()
			ctx = resCtx
		} else {
			finishUnreserved, uerr := s.beginUnreservedMutation()
			if uerr != nil {
				return fail(uerr)
			}
			defer finishUnreserved()
		}
		res := s.Agent.InstallCLI(ctx, req.CLI, req.SyncCLI, req.Env)
		for _, r := range res {
			if !r.OK || !r.Cached {
				s.clearWarmDigest()
			}
			if r.OK {
				s.Logger.Info("cli override installed", "cli", r.Key, "version", r.Version, "cached", r.Cached)
			} else {
				s.Logger.Warn("cli override install failed", "cli", r.Key, "version", r.Version, "error", r.Error)
			}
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
		st.RuntimeIdentityReady = s.dirReady(s.RuntimeStateDir, s.RuntimeUID, s.RuntimeGID, nil)
		st.SecretInjectionReady = s.dirReady(s.SecretsDir, s.SecretsUID, s.SecretsGID, nil)
		st.T3EphemeralReady = s.dirReady(s.EphemeralDir, s.EphemeralUID, s.EphemeralGID, s.VerifyEphemeral)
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

func (s *Server) populateDiskUsage(ctx context.Context, st *Status) {
	reader, ok := s.Agent.(DiskUsageReader)
	if !ok {
		return
	}
	ttl := s.DiskUsageTTL
	if ttl <= 0 {
		ttl = defaultDiskUsageTTL
	}
	now := time.Now()
	s.diskMu.Lock()
	if s.diskCached {
		st.WorkspaceDiskBytes = s.diskWorkspaceBytes
		st.AgentHomeDiskBytes = s.diskAgentHomeBytes
	}
	fresh := s.diskCached && now.Sub(s.diskCachedAt) < ttl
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
	ws, home, err := reader.DiskUsage(rctx)
	s.diskMu.Lock()
	s.diskRefreshing = false
	s.diskCancel = nil
	if err == nil {
		s.diskWorkspaceBytes = ws
		s.diskAgentHomeBytes = home
		s.diskCachedAt = time.Now()
		s.diskCached = true
		s.diskRetryAfter = time.Time{}
	} else {
		s.diskRetryAfter = time.Now().Add(min(ttl, defaultDiskUsageErrCooldown))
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

func (s *Server) readT3MigrationsCached(ctx context.Context, reader T3MigrationReader, bootID int64) ([]T3MigrationEntry, error) {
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
	keyBefore, cacheable := migrationCacheKey(bootID, dbPath, uid, gid, hasACL)
	if cacheable {
		s.migMu.Lock()
		if s.migCache.valid && s.migCache.key == keyBefore {
			entries := slices.Clone(s.migCache.entries)
			s.migMu.Unlock()
			return entries, nil
		}
		s.migMu.Unlock()
	} else {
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
	if cacheable {
		keyAfter, okAfter := migrationCacheKey(bootID, dbPath, uid, gid, hasACL)
		s.migMu.Lock()
		if okAfter && keyAfter == keyBefore {
			s.migCache = t3MigrationCache{
				valid:   true,
				key:     keyAfter,
				entries: slices.Clone(entries),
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
		entries, err := s.readT3MigrationsCached(ctx, reader, bootBefore)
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
		entries, err := s.readT3MigrationsCached(ctx, reader, bootBefore)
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

func (s *Server) isStaleCapabilityRevision(plan json.RawMessage) bool {
	var meta struct {
		Revision int64 `json:"revision"`
	}
	if len(plan) > 0 && json.Unmarshal(plan, &meta) != nil {
		return false
	}
	if meta.Revision < s.latestRevision {
		s.Logger.Info("skipped stale capability plan", "revision", meta.Revision, "latest_revision", s.latestRevision)
		return true
	}
	return false
}

func (s *Server) commitCapabilityRevision(plan json.RawMessage) {
	var meta struct {
		Revision int64 `json:"revision"`
	}
	if len(plan) > 0 && json.Unmarshal(plan, &meta) != nil {
		return
	}
	if meta.Revision > s.latestRevision {
		s.latestRevision = meta.Revision
	}
}

func (s *Server) acceptCapabilityRevision(plan json.RawMessage) bool {
	if s.isStaleCapabilityRevision(plan) {
		return true
	}
	s.commitCapabilityRevision(plan)
	return false
}

func (s *Server) reloadAfterSync(ctx context.Context, plan json.RawMessage, syncErr error) string {
	var applyErr *CapabilityApplyError
	if syncErr != nil && !errors.As(syncErr, &applyErr) {
		return ""
	}
	digest := planDigest(plan)
	if syncErr == nil && digest != "" && digest == s.appliedPlan {
		return ""
	}
	s.appliedPlan = ""
	var meta struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(plan, &meta)
	if err := s.Agent.SignalProviderReload(ctx, meta.Revision); err != nil {
		s.Logger.Warn("signal provider session reload", "error", err)
		return "provider session reload was not signalled; agent sessions pick up the new configuration when they restart: " + err.Error()
	}
	if syncErr == nil {
		s.appliedPlan = digest
	}
	s.Logger.Info("provider session reload signalled", "revision", meta.Revision)
	return ""
}

func planDigest(plan json.RawMessage) string {
	var fields map[string]json.RawMessage
	if len(plan) == 0 || json.Unmarshal(plan, &fields) != nil || fields == nil {
		return ""
	}
	delete(fields, "revision")
	canonical, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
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
	writeStr("plan:" + planDigest(req.Capabilities))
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
