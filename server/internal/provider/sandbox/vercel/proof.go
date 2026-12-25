package vercel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type ProofStore interface {
	LoadVercelProof(ctx context.Context, tenantID, targetID, instanceID string) ([]byte, error)
	SaveVercelProof(ctx context.Context, tenantID, targetID, instanceID string, previous, next []byte) error
}

type proofScope struct {
	Tenant    string `json:"tenant"`
	Target    string `json:"target"`
	Instance  string `json:"instance"`
	Team      string `json:"team"`
	Project   string `json:"project"`
	Region    string `json:"region"`
	Endpoint  string `json:"endpointHash"`
	Name      string `json:"name"`
	Ephemeral bool   `json:"ephemeral"`
}

type resourceProof struct {
	Version  int               `json:"version"`
	Scope    proofScope        `json:"scope"`
	Session  string            `json:"session"`
	Snapshot string            `json:"snapshot"`
	Sources  map[string]string `json:"sources"`
	Deleting bool              `json:"deleting"`
	Removed  bool              `json:"removed"`
}

type resource struct {
	d     *Driver
	t     sandbox.Target
	proof resourceProof
	raw   []byte
}

func (d *Driver) resource(ctx context.Context, t sandbox.Target, inst provider.Instance) (*resource, error) {
	scope := proofScope{
		Tenant: t.TenantID, Target: t.ID, Instance: inst.ID, Name: SandboxName(inst.ID), Ephemeral: inst.IsEphemeral(),
		Team: t.Options[OptionTeamID], Project: t.Options[OptionProjectID], Region: t.Options[OptionRegion],
		Endpoint: fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimRight(t.Endpoint, "/")))),
	}
	if t.TenantID == "" || inst.TenantID != t.TenantID || t.ID == "" || inst.TargetID != t.ID ||
		!validHandle(inst.ID) || !validHandle(scope.Name) || scope.Name == "og-" || scope.Team == "" || scope.Project == "" || t.Endpoint == "" {
		return nil, fmt.Errorf("%w: incomplete or mismatched instance scope", ErrOwnership)
	}
	r := &resource{d: d, t: t, proof: resourceProof{Version: 1, Scope: scope, Sources: make(map[string]string)}}
	var raw []byte
	if d.Proofs != nil {
		var err error
		raw, err = d.Proofs.LoadVercelProof(ctx, scope.Tenant, scope.Target, scope.Instance)
		if err != nil {
			return nil, fmt.Errorf("vercel: load resource proof: %w", err)
		}
	}
	if raw != nil {
		var p resourceProof
		if len(raw) > 2<<20 || json.Unmarshal(raw, &p) != nil || !p.valid(scope) {
			return nil, fmt.Errorf("%w: invalid resource proof", ErrOwnership)
		}
		canonical, err := json.Marshal(p)
		if err != nil || !bytes.Equal(canonical, raw) {
			return nil, fmt.Errorf("%w: ambiguous resource proof", ErrOwnership)
		}
		r.proof, r.raw = p, raw
	}
	if _, err := d.project(ctx, t); err != nil {
		return nil, err
	}
	return r, nil
}

func (p *resourceProof) valid(scope proofScope) bool {
	if p.Version != 1 || p.Scope != scope || p.Sources == nil || len(p.Sources) > maxSnapshots || p.Removed && !p.Deleting {
		return false
	}
	if !validHandle(p.Session) || p.Snapshot != "" && p.Sources[p.Snapshot] == "" {
		return false
	}
	if scope.Ephemeral && len(p.Sources) > 0 {
		return false
	}
	for id, source := range p.Sources {
		if !validHandle(id) || !validHandle(source) {
			return false
		}
	}
	return true
}

func (d *Driver) acquire(ctx context.Context, t sandbox.Target, inst provider.Instance) (*resource, func(), error) {
	key := [3]string{t.TenantID, t.ID, inst.ID}
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		prior, loaded := d.resources.LoadOrStore(key, done)
		if !loaded {
			break
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-prior.(chan struct{}):
		}
	}
	release := func() {
		d.resources.Delete(key)
		close(done)
	}
	r, err := d.resource(ctx, t, inst)
	if err != nil {
		release()
		return nil, nil, err
	}
	return r, release, nil
}

func (r *resource) checkRevision(ctx context.Context) error {
	if r.d.Proofs == nil {
		return ctx.Err()
	}
	s := r.proof.Scope
	latest, err := r.d.Proofs.LoadVercelProof(ctx, s.Tenant, s.Target, s.Instance)
	if err != nil {
		return fmt.Errorf("vercel: recheck resource proof: %w", err)
	}
	if (latest == nil) != (r.raw == nil) || !bytes.Equal(latest, r.raw) {
		return fmt.Errorf("%w: concurrent resource change", ErrOwnership)
	}
	return nil
}

func (r *resource) saveBound(ctx context.Context, expected *sandboxResponse) error {
	if r.raw == nil && r.d.Proofs != nil {
		if err := r.recheck(ctx, expected); err != nil {
			return err
		}
	}
	return r.save(ctx)
}

func (r *resource) save(ctx context.Context) error {
	if !r.proof.valid(r.proof.Scope) {
		return fmt.Errorf("%w: incomplete resource proof", ErrOwnership)
	}
	raw, err := json.Marshal(r.proof)
	if err != nil {
		return err
	}
	return r.replace(ctx, raw)
}

func (r *resource) replace(ctx context.Context, next []byte) error {
	if bytes.Equal(r.raw, next) {
		return r.checkRevision(ctx)
	}
	s := r.proof.Scope
	if r.d.Proofs != nil {
		if err := r.d.Proofs.SaveVercelProof(ctx, s.Tenant, s.Target, s.Instance, r.raw, next); err != nil {
			return fmt.Errorf("vercel: save resource proof: %w", err)
		}
	}
	r.raw = next
	return nil
}

func (r *resource) get(ctx context.Context) (*sandboxResponse, error) {
	s := r.proof.Scope
	var res sandboxResponse
	err := r.d.do(ctx, r.t, http.MethodGet, "/v2/sandboxes/"+url.PathEscape(s.Name), url.Values{"projectId": {s.Project}}, nil, &res)
	if ae, ok := asAPI(err); ok && ae.Status == http.StatusNotFound && ae.Code == codeNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := s.verify(&res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (scope proofScope) verify(res *sandboxResponse) error {
	if err := scope.verifySandbox(res.Sandbox); err != nil {
		return err
	}
	sb, ss := &res.Sandbox, res.Session
	if !scope.ownsSession(ss, sb.CurrentSessionID) {
		return fmt.Errorf("%w: incomplete or mismatched session", ErrOwnership)
	}
	if !sessionStateCompatible(sb.Status, ss.Status) {
		return fmt.Errorf("%w: unexpected session status", ErrOwnership)
	}
	if sb.Status == "running" {
		if sb.CurrentSnapshotID != "" && sb.CurrentSnapshotID != ss.SourceSnapshotID {
			return fmt.Errorf("%w: conflicting boot snapshot", ErrOwnership)
		}
		sb.CurrentSnapshotID = ss.SourceSnapshotID
	}
	return nil
}

func sessionStateCompatible(sandboxStatus, sessionStatus string) bool {
	switch sandboxStatus {
	case "running":
		return sessionStatus == "running" || sessionStatus == "pending" || sessionStatus == "snapshotting"
	case "stopped":
		return sessionStatus == "stopped"
	case "stopping":
		return sessionStatus == "running" || sessionStatus == "stopped" || sessionStatus == "stopping" || sessionStatus == "snapshotting"
	default:
		return false
	}
}

func (scope proofScope) verifySandbox(sb apiSandbox) error {
	if sb.TeamID != nil && *sb.TeamID != scope.Team || sb.ProjectID != nil && *sb.ProjectID != scope.Project || sb.Name != scope.Name ||
		scope.Region != "" && sb.Region != "" && sb.Region != scope.Region ||
		sb.Tags[tagInstance] != scope.Instance || sb.Tags[tagTenant] != scope.Tenant {
		return fmt.Errorf("%w: sandbox account, project, name or ownership tags", ErrOwnership)
	}
	switch sb.Status {
	case "running", "stopped", "stopping":
	default:
		return fmt.Errorf("%w: unknown sandbox status", ErrOwnership)
	}
	if sb.CurrentSnapshotID != "" && (!validHandle(sb.CurrentSnapshotID) || scope.Ephemeral) {
		return fmt.Errorf("%w: unexpected snapshot handle", ErrOwnership)
	}
	if scope.Ephemeral && (sb.Persistent == nil || *sb.Persistent) {
		return fmt.Errorf("%w: expected a non-persistent sandbox", ErrOwnership)
	}
	return nil
}

func (scope proofScope) ownsSession(ss *apiSession, expected string) bool {
	return ss != nil && validHandle(ss.ID) && ss.ID == expected && (ss.TeamID == nil || *ss.TeamID == scope.Team) &&
		ss.ProjectID == scope.Project && ss.SandboxName == scope.Name && (scope.Region == "" || ss.Region == scope.Region) &&
		(ss.SourceSnapshotID == "" || !scope.Ephemeral && validHandle(ss.SourceSnapshotID)) &&
		(ss.LegacySandbox == nil || *ss.LegacySandbox == scope.Name)
}

func (r *resource) bind(ctx context.Context, s *sandboxResponse, resumed bool) error {
	p := &r.proof
	sb := s.Sandbox
	if p.Removed {
		return fmt.Errorf("%w: sandbox state cannot be bound", ErrOwnership)
	}
	if sb.Status == "stopping" || s.Session.Status != sb.Status {
		return errSnapshotBusy
	}
	session := sb.CurrentSessionID
	if sb.Status == "stopped" && !p.Scope.Ephemeral && sb.CurrentSnapshotID == "" {
		return fmt.Errorf("%w: %w", ErrOwnership, ErrSnapshotLost)
	}
	if resumed {
		if sb.Status != "running" || p.Snapshot == "" || sb.CurrentSnapshotID != p.Snapshot ||
			s.Session.SourceSnapshotID != p.Snapshot || session == p.Session {
			return fmt.Errorf("%w: unverified resume", ErrOwnership)
		}
	} else if r.raw != nil && (session != p.Session || sb.Status == "running" && sb.CurrentSnapshotID != p.Snapshot) {
		return fmt.Errorf("%w: pinned session or snapshot changed", ErrOwnership)
	}
	snaps, err := r.d.snapshots(ctx, r.t, p.Scope.Name)
	if err != nil {
		return err
	}
	if err := r.verifySnapshots(snaps, sb.CurrentSnapshotID); err != nil {
		return err
	}
	if sb.Status == "running" && p.Sources[sb.CurrentSnapshotID] == sb.CurrentSessionID {
		return fmt.Errorf("%w: running session reused its source", ErrOwnership)
	}
	if r.raw == nil && sb.Status == "running" && sb.CurrentSnapshotID != "" {
		source := p.Sources[sb.CurrentSnapshotID]
		var previous sandboxResponse
		if err := r.d.do(ctx, r.t, http.MethodGet, "/v2/sandboxes/sessions/"+url.PathEscape(source), nil, nil, &previous); err != nil {
			return fmt.Errorf("%w: read snapshot source: %w", ErrOwnership, err)
		}
		if !p.Scope.ownsSession(previous.Session, source) || previous.Session.Status != "stopped" {
			return fmt.Errorf("%w: snapshot came from an unverified session", ErrOwnership)
		}
	}
	if sb.Status == "stopped" && !p.Scope.Ephemeral && p.Sources[sb.CurrentSnapshotID] != session {
		return fmt.Errorf("%w: stopped session does not match snapshot source", ErrOwnership)
	}
	p.Session, p.Snapshot = session, sb.CurrentSnapshotID
	return nil
}

func (r *resource) verifySnapshots(snaps map[string]string, current string) error {
	p := &r.proof
	if current != "" && snaps[current] == "" {
		return fmt.Errorf("%w: %w", ErrOwnership, ErrSnapshotLost)
	}
	if len(snaps) > 0 && p.Scope.Ephemeral {
		return fmt.Errorf("%w: ephemeral sandbox has snapshots", ErrOwnership)
	}
	for id, source := range snaps {
		switch {
		case p.Sources[id] != "":
			if p.Sources[id] != source {
				return fmt.Errorf("%w: snapshot source changed", ErrOwnership)
			}
		case r.raw == nil && id == current:
		case source == p.Session && (id == current || p.Removed):
			for _, prev := range p.Sources {
				if source == prev {
					return fmt.Errorf("%w: snapshot handle replaced", ErrOwnership)
				}
			}
		default:
			return fmt.Errorf("%w: snapshot has no verified source session", ErrOwnership)
		}
		p.Sources[id] = source
	}
	if !p.Deleting {
		p.Sources = snaps
	}
	return nil
}

func (r *resource) observe(ctx context.Context) (*sandboxResponse, error) {
	if r.proof.Deleting {
		return nil, ErrDataCleanupRequired
	}
	s, err := r.get(ctx)
	if err != nil || s == nil {
		return s, err
	}
	if err := r.bind(ctx, s, false); err != nil {
		return nil, err
	}
	return s, nil
}

func (r *resource) waitForSandbox(ctx context.Context, initial *sandboxResponse) (*sandboxResponse, error) {
	if r.proof.Deleting {
		return nil, ErrDataCleanupRequired
	}
	var session string
	for attempt := 0; ; attempt++ {
		s := initial
		var err error
		if attempt != 0 || s == nil {
			s, err = r.get(ctx)
		}
		if s != nil {
			if session != "" && session != s.Sandbox.CurrentSessionID {
				return nil, fmt.Errorf("%w: session changed while busy", ErrOwnership)
			}
			if initial != nil && (s.Sandbox.Status != "running" || s.Sandbox.CurrentSnapshotID != initial.Sandbox.CurrentSnapshotID) {
				return nil, fmt.Errorf("%w: start response changed while busy", ErrOwnership)
			}
			session = s.Sandbox.CurrentSessionID
			err = r.bind(ctx, s, initial != nil && initial.Resumed)
		}
		if attempt >= 10 || err != errSnapshotBusy && !isBusy(err) {
			if attempt != 0 && err == nil && s == nil {
				return nil, fmt.Errorf("%w: sandbox disappeared while busy", ErrOwnership)
			}
			return s, err
		}
		if err := r.d.sleep(ctx, "waiting for snapshot completion"); err != nil {
			return nil, err
		}
	}
}

func (r *resource) recheck(ctx context.Context, expected *sandboxResponse) error {
	current, err := r.get(ctx)
	if err != nil {
		return err
	}
	if current == nil || current.Sandbox.Status != expected.Sandbox.Status ||
		current.Sandbox.CurrentSessionID != expected.Sandbox.CurrentSessionID ||
		current.Sandbox.CurrentSnapshotID != expected.Sandbox.CurrentSnapshotID {
		return fmt.Errorf("%w: sandbox disappeared or was replaced", ErrOwnership)
	}
	if err := r.bind(ctx, current, false); err != nil {
		return err
	}
	return r.checkRevision(ctx)
}
