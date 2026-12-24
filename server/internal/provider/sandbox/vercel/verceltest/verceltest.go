package verceltest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
)

const (
	AgentWriteScript = `printf %s "$OG_CONTENT" > "$OG_PATH"`
	AgentReadScript  = `cat "$OG_PATH"`
)

func AgentCommand(script string, env map[string]string) map[string]any {
	cmd := map[string]any{"command": "runuser", "args": []string{"-u", "agent", "--", "/bin/sh", "-c", script}}
	if env != nil {
		// external: Vercel API rejects "env": null with HTTP 400.
		cmd["env"] = env
	}
	return cmd
}

const SessionCap = 24 * time.Hour

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type Server struct {
	Token, TeamID, TeamSlug, ProjectID, ProjectName string
	Plan                                            string
	TokenExpiresAt                                  *int64
	PreparePolls                                    int
	StoppingPolls                                   int
	KeepOrphans                                     bool
	FailFirstReadAfterResume                        bool
	OnInit                                          func(ctx context.Context, s Session)
	Dir                                             string

	API, VCR, Source *httptest.Server

	mu                 sync.Mutex
	now                func() time.Time
	seq                int
	sandboxes          map[string]*Sandbox
	snapshots          map[string]*Snapshot
	stoppedSessions    map[string]map[string]any
	images             map[string]*image
	calls              []string
	failures           []failure
	resumes            int
	resumeReadFailures int
}

type Session struct {
	Sandbox, ID string
	Env         map[string]string
	IdentityDir string
}

type Sandbox struct {
	Name, Status, Image, Region string
	Persistent                  bool
	SnapshotExpiration          int64
	KeepLast                    int
	DeleteEvicted               bool
	VCPUs, Memory               int64
	Timeout                     int64
	Tags                        map[string]string
	Policy                      json.RawMessage
	CurrentSnapshot             string
	Files                       map[string]string
	Session                     *session
	Sessions                    int
	CreateBody                  map[string]any
	stopping                    int
	stoppedID                   string
}

type session struct {
	id, status    string
	startedAt     int64
	timeout       int64
	policy        json.RawMessage
	stateDir      string
	mounted       bool
	initRunning   bool
	cancel        context.CancelFunc
	commands      map[string]*int
	output        map[string]string
	tokens        []string
	initEnv       map[string]string
	policyUpdates int
}

type Snapshot struct {
	ID, Sandbox, Status, SourceSessionID string
	Expiration                           int64
	background                           int
}

type image struct {
	digest string
	polls  int
}

type failure struct {
	method, prefix string
	status         int
	code           string
	times          int
}

func New(dir string) *Server {
	s := &Server{ //nolint:gosec // 替身的测试 Token
		Token: "vercel-token", TeamID: "team_test", TeamSlug: "acme", ProjectID: "prj_test", ProjectName: "opengent",
		Plan: "pro", Dir: dir, now: time.Now,
		sandboxes: map[string]*Sandbox{}, snapshots: map[string]*Snapshot{}, images: map[string]*image{},
		stoppedSessions: make(map[string]map[string]any),
	}
	s.API = httptest.NewServer(http.HandlerFunc(s.serveAPI))
	s.VCR = httptest.NewServer(s.vcrHandler(testRegistry()))
	s.Source = httptest.NewServer(testRegistry())
	return s
}

func (s *Server) Close() {
	s.mu.Lock()
	for _, sb := range s.sandboxes {
		s.endSession(sb)
	}
	s.mu.Unlock()
	s.API.Close()
	s.VCR.Close()
	s.Source.Close()
}

func (s *Server) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

func (s *Server) Fail(method, pathPrefix string, status int, code string, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, failure{method: method, prefix: pathPrefix, status: status, code: code, times: times})
}

func (s *Server) ClearFailures() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = nil
}

func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *Server) Resumes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resumes
}

func (s *Server) ResumeReadFailures() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resumeReadFailures
}

func (s *Server) Get(name string) *Sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, ok := s.sandboxes[name]
	if !ok {
		return nil
	}
	c := *sb
	c.Files = mapsClone(sb.Files)
	return &c
}

func (s *Server) Snapshots(name string) []Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Snapshot
	for _, sn := range s.snapshots {
		if sn.Sandbox == name && sn.Status != "deleted" {
			out = append(out, *sn)
		}
	}
	return out
}

type SessionState struct {
	ID            string
	Mounted       bool
	InitRunning   bool
	InitEnv       map[string]string
	Tokens        []string
	StateDir      string
	PolicyUpdates int
	Policy        json.RawMessage
	Timeout       int64
}

func (s *Server) Session(name string) (SessionState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, ok := s.sandboxes[name]
	if !ok || sb.Session == nil {
		return SessionState{}, false
	}
	ss := sb.Session
	return SessionState{
		ID: ss.id, Mounted: ss.mounted, InitRunning: ss.initRunning, InitEnv: mapsClone(ss.initEnv),
		Tokens: slices.Clone(ss.tokens), StateDir: ss.stateDir, PolicyUpdates: ss.policyUpdates, Policy: ss.policy, Timeout: ss.timeout,
	}, true
}

func (s *Server) Expire(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sb, ok := s.sandboxes[name]; ok && sb.Session != nil {
		s.stop(sb)
		sb.stopping = 0
		sb.Status = "stopped"
	}
}

func (s *Server) DeleteSnapshotsOutOfBand(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sn := range s.snapshots {
		if sn.Sandbox == name {
			sn.Status = "deleted"
		}
	}
	if sb, ok := s.sandboxes[name]; ok {
		sb.CurrentSnapshot = ""
	}
}

func mapsClone[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return nil
	}
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func apiErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": msg}})
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if r.Header.Get("Authorization") != "Bearer "+s.Token {
		apiErr(w, http.StatusUnauthorized, "unauthorized", "Not authorized")
		return
	}
	if r.URL.Query().Get("teamId") != s.TeamID {
		apiErr(w, http.StatusForbidden, "forbidden", "Not authorized: team")
		return
	}
	for i := range s.failures {
		f := &s.failures[i]
		if f.times > 0 && f.method == r.Method && strings.HasPrefix(r.URL.Path, f.prefix) {
			f.times--
			if f.status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "0")
			}
			apiErr(w, f.status, f.code, "injected failure")
			return
		}
	}
	if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		apiErr(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Unsupported Media Type")
		return
	}
	var body map[string]any
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	p, q := r.URL.Path, r.URL.Query()
	parts := strings.Split(strings.Trim(p, "/"), "/")
	pol := body
	if np, ok := body["networkPolicy"].(map[string]any); ok {
		pol = np
	}
	if cidr := ipv6CIDR(pol); cidr != "" {
		apiErr(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("Invalid CIDR %q.", cidr))
		return
	}
	switch {
	case r.Method == http.MethodGet && p == "/v2/teams/"+s.TeamID:
		team := map[string]any{"id": s.TeamID, "slug": s.TeamSlug, "billing": nil}
		if s.Plan != "" {
			team["billing"] = map[string]any{"plan": s.Plan}
		}
		writeJSON(w, http.StatusOK, team)
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/v2/teams/"):
		apiErr(w, http.StatusNotFound, "not_found", "Team not found")
	case r.Method == http.MethodGet && p == "/v9/projects/"+s.ProjectID:
		writeJSON(w, http.StatusOK, map[string]any{"id": s.ProjectID, "accountId": s.TeamID, "name": s.ProjectName})
	case r.Method == http.MethodGet && strings.HasPrefix(p, "/v9/projects/"):
		apiErr(w, http.StatusNotFound, "not_found", "Project not found")
	case r.Method == http.MethodGet && p == "/v5/user/tokens/current":
		writeJSON(w, http.StatusOK, map[string]any{"token": map[string]any{"id": "tok_1", "expiresAt": s.TokenExpiresAt}})
	case len(parts) == 6 && parts[0] == "v1" && parts[1] == "vcr" && parts[2] == "repository" && parts[4] == "tags" && r.Method == http.MethodGet:
		s.serveTag(w, q.Get("projectId"), parts[3], parts[5])
	case r.Method == http.MethodGet && p == "/v2/sandboxes":
		s.listSandboxes(w, q)
	case r.Method == http.MethodPost && p == "/v3/sandboxes":
		s.create(w, body)
	case r.Method == http.MethodGet && p == "/v2/sandboxes/snapshots":
		s.listSnapshots(w, q)
	case r.Method == http.MethodDelete && len(parts) == 4 && parts[2] == "snapshots":
		sn, ok := s.snapshots[parts[3]]
		if !ok || sn.Status == "deleted" {
			apiErr(w, http.StatusNotFound, "not_found", "Snapshot not found")
			return
		}
		sn.Status = "deleted"
		writeJSON(w, http.StatusOK, map[string]any{"snapshot": s.snapshotView(sn)})
	case r.Method == http.MethodGet && len(parts) == 4 && parts[1] == "sandboxes" && parts[2] == "sessions":
		session := s.stoppedSessions[parts[3]]
		if sb := s.findSession(parts[3]); sb != nil {
			session = s.sessionView(sb)
		}
		if session == nil {
			apiErr(w, http.StatusNotFound, "not_found", "Session not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"session": session})
	case len(parts) >= 5 && parts[1] == "sandboxes" && parts[2] == "sessions":
		s.serveSession(w, r, parts[3], parts[4:], body)
	case len(parts) == 3 && parts[0] == "v2" && parts[1] == "sandboxes":
		s.serveSandbox(w, r, parts[2], q, body)
	default:
		apiErr(w, http.StatusNotFound, "not_found", "no route "+r.Method+" "+p)
	}
}

func (s *Server) serveTag(w http.ResponseWriter, projectID, repo, tag string) {
	if projectID != s.ProjectID {
		apiErr(w, http.StatusNotFound, "not_found", "Repository not found")
		return
	}
	img, ok := s.images[s.TeamSlug+"/"+s.ProjectName+"/"+repo+":"+tag]
	if !ok {
		apiErr(w, http.StatusNotFound, "not_found", "Tag not found")
		return
	}
	status := "ready"
	if img.polls < s.PreparePolls {
		img.polls++
		status = "preparing"
	}
	writeJSON(w, http.StatusOK, map[string]any{"tag": map[string]any{"name": tag, "manifestDigest": img.digest, "arch": "amd64", "status": status}})
}

func (s *Server) listSandboxes(w http.ResponseWriter, q map[string][]string) {
	if first(q, "project") != s.ProjectID {
		apiErr(w, http.StatusNotFound, "not_found", "Project not found")
		return
	}
	items := []any{}
	for _, sb := range s.sandboxes {
		items = append(items, s.sandboxView(sb))
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandboxes": items, "pagination": map[string]any{"count": len(items), "next": nil}})
}

func first(q map[string][]string, k string) string {
	if v := q[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func (s *Server) imageReady(ref string) (known, ready bool) {
	img, ok := s.images[ref]
	if !ok {
		return false, false
	}
	return true, img.polls >= s.PreparePolls
}

func (s *Server) create(w http.ResponseWriter, body map[string]any) {
	name, _ := body["name"].(string)
	if !namePattern.MatchString(name) {
		apiErr(w, http.StatusBadRequest, "bad_request", "invalid name")
		return
	}
	if body["projectId"] != s.ProjectID {
		apiErr(w, http.StatusNotFound, "not_found", "Project not found")
		return
	}
	if _, ok := s.sandboxes[name]; ok {
		apiErr(w, http.StatusConflict, "conflict", "A sandbox with the name '"+name+"' already exists for this project.")
		return
	}
	img, _ := body["image"].(string)
	switch known, ready := s.imageReady(img); {
	case !known:
		apiErr(w, http.StatusNotFound, "not_found", "image "+img+" not found")
		return
	case !ready:
		apiErr(w, http.StatusBadRequest, "image_not_ready", "the image is being prepared")
		return
	}
	res, _ := body["resources"].(map[string]any)
	cpus, _ := res["vcpus"].(float64)
	mem, _ := res["memory"].(float64)
	if cpus < 1 || (cpus > 1 && int(cpus)%2 == 1) || mem != cpus*2048 {
		apiErr(w, http.StatusBadRequest, "bad_request", "invalid resources")
		return
	}
	limit := 8.0
	if s.Plan == "enterprise" {
		limit = 32
	}
	if cpus > limit {
		apiErr(w, http.StatusBadRequest, "bad_request", "vcpus exceeds the plan limit")
		return
	}
	timeout, _ := body["timeout"].(float64)
	if timeout < 1000 || time.Duration(timeout)*time.Millisecond > SessionCap {
		apiErr(w, http.StatusBadRequest, "sandbox_timeout_invalid", "invalid timeout")
		return
	}
	sb := &Sandbox{
		Name: name, Status: "running", Image: img, Persistent: true, SnapshotExpiration: 30 * 24 * 3600 * 1000, KeepLast: 0,
		VCPUs: int64(cpus), Memory: int64(mem), Timeout: int64(timeout), Files: map[string]string{}, CreateBody: body, Region: "iad1",
	}
	if v, ok := body["persistent"].(bool); ok {
		sb.Persistent = v
	}
	if v, ok := body["snapshotExpiration"].(float64); ok {
		sb.SnapshotExpiration = int64(v)
	}
	if kl, ok := body["keepLastSnapshots"].(map[string]any); ok {
		c, _ := kl["count"].(float64)
		sb.KeepLast = int(c)
		sb.DeleteEvicted = kl["deleteEvicted"] != false
	}
	if v, ok := body["region"].(string); ok && v != "" {
		sb.Region = v
	}
	if tags, ok := body["tags"].(map[string]any); ok {
		sb.Tags = map[string]string{}
		for k, v := range tags {
			sb.Tags[k], _ = v.(string)
		}
	}
	if pol, ok := body["networkPolicy"]; ok {
		sb.Policy, _ = json.Marshal(pol)
	} else {
		sb.Policy = json.RawMessage(`{"mode":"allow-all"}`)
	}
	s.sandboxes[name] = sb
	s.startSession(sb)
	writeJSON(w, http.StatusOK, s.response(sb, false))
}

func (s *Server) startSession(sb *Sandbox) {
	s.seq++
	sb.stoppedID = ""
	dir := filepath.Join(s.Dir, fmt.Sprintf("session-%d", s.seq))
	sb.Session = &session{
		id: fmt.Sprintf("sbx_%d", s.seq), status: "running", startedAt: s.now().UnixMilli(), timeout: sb.Timeout,
		policy: sb.Policy, stateDir: dir, commands: map[string]*int{}, output: map[string]string{},
	}
	sb.Status = "running"
	sb.Sessions++
}

func (s *Server) stop(sb *Sandbox) {
	if sb.Session == nil {
		return
	}
	sessionID := sb.Session.id
	sb.stoppedID = sessionID
	s.endSession(sb)
	s.stoppedSessions[sessionID] = s.sessionView(sb)
	sb.Session = nil
	if sb.Persistent {
		s.seq++
		sn := &Snapshot{ID: fmt.Sprintf("snap_%028d", s.seq), Sandbox: sb.Name, SourceSessionID: sessionID, Status: "created", Expiration: sb.SnapshotExpiration}
		s.snapshots[sn.ID] = sn
		sb.CurrentSnapshot = sn.ID
		if sb.KeepLast > 0 && sb.DeleteEvicted {
			var live []*Snapshot
			for _, o := range s.snapshots {
				if o.Sandbox == sb.Name && o.Status != "deleted" {
					live = append(live, o)
				}
			}
			slices.SortFunc(live, func(a, b *Snapshot) int { return strings.Compare(b.ID, a.ID) })
			for _, o := range live[min(sb.KeepLast, len(live)):] {
				o.Status = "deleted"
			}
		}
	} else {
		sb.Files = map[string]string{}
	}
	sb.Status = "stopping"
	sb.stopping = s.StoppingPolls
	if sb.stopping == 0 {
		sb.Status = "stopped"
	}
}

func (s *Server) endSession(sb *Sandbox) {
	ss := sb.Session
	if ss == nil {
		return
	}
	if ss.cancel != nil {
		ss.cancel()
	}
	_ = os.RemoveAll(ss.stateDir)
	ss.status = "stopped"
}

func (s *Server) serveSandbox(w http.ResponseWriter, r *http.Request, name string, q map[string][]string, body map[string]any) {
	if first(q, "projectId") != s.ProjectID {
		apiErr(w, http.StatusNotFound, "not_found", "Project not found")
		return
	}
	sb, ok := s.sandboxes[name]
	if !ok {
		apiErr(w, http.StatusNotFound, "not_found", "Sandbox not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		if s.FailFirstReadAfterResume && sb.Sessions > 1 && first(q, "resume") != "true" && s.resumeReadFailures == 0 {
			s.resumeReadFailures++
			apiErr(w, http.StatusServiceUnavailable, "unavailable", "injected read failure after resume")
			return
		}
		if sb.Status == "stopping" {
			if sb.stopping > 0 {
				sb.stopping--
			}
			if sb.stopping == 0 {
				sb.Status = "stopped"
			}
		}
		if first(q, "resume") == "true" && sb.Status != "running" {
			if sb.Status == "stopping" {
				apiErr(w, http.StatusUnprocessableEntity, "sandbox_stopping", "The sandbox is stopping")
				return
			}
			if s.snapshots[sb.CurrentSnapshot] == nil || s.snapshots[sb.CurrentSnapshot].Status == "deleted" {
				apiErr(w, http.StatusGone, "snapshot_not_found", "The snapshot of the sandbox was not found")
				return
			}
			s.resumes++
			s.startSession(sb)
			writeJSON(w, http.StatusOK, s.response(sb, true))
			return
		}
		writeJSON(w, http.StatusOK, s.response(sb, false))
	case http.MethodPatch:
		if pol, ok := body["networkPolicy"]; ok {
			sb.Policy, _ = json.Marshal(pol)
		}
		if v, ok := body["persistent"].(bool); ok {
			sb.Persistent = v
		}
		if v, ok := body["snapshotExpiration"].(float64); ok {
			sb.SnapshotExpiration = int64(v)
		}
		if kl, ok := body["keepLastSnapshots"].(map[string]any); ok {
			c, _ := kl["count"].(float64)
			sb.KeepLast = int(c)
		}
		writeJSON(w, http.StatusOK, s.response(sb, false))
	case http.MethodDelete:
		if sb.Session != nil {
			s.stop(sb)
		}
		delete(s.sandboxes, name)
		if first(q, "deleteOrphanSnapshots") == "true" && !s.KeepOrphans {
			for _, sn := range s.snapshots {
				if sn.Sandbox == name && sn.Status != "deleted" {
					sn.background = 1
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"sandbox": s.sandboxView(sb)})
	default:
		apiErr(w, http.StatusMethodNotAllowed, "bad_request", "method not allowed")
	}
}

func (s *Server) listSnapshots(w http.ResponseWriter, q map[string][]string) {
	if first(q, "project") != s.ProjectID {
		apiErr(w, http.StatusNotFound, "not_found", "Project not found")
		return
	}
	name := first(q, "name")
	items := []any{}
	for _, sn := range s.snapshots {
		if name != "" && sn.Sandbox != name {
			continue
		}
		if sn.background > 0 {
			sn.background--
			if sn.background == 0 {
				sn.Status = "deleted"
			}
		}
		if sn.Status != "deleted" {
			items = append(items, s.snapshotView(sn))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": items, "pagination": map[string]any{"count": len(items), "next": nil}})
}

func (s *Server) snapshotView(sn *Snapshot) map[string]any {
	return map[string]any{"id": sn.ID, "sourceSessionId": sn.SourceSessionID, "status": sn.Status, "expiration": sn.Expiration}
}

func (s *Server) findSession(id string) *Sandbox {
	for _, sb := range s.sandboxes {
		if sb.Session != nil && sb.Session.id == id {
			return sb
		}
	}
	return nil
}

func (s *Server) serveSession(w http.ResponseWriter, r *http.Request, id string, rest []string, body map[string]any) {
	sb := s.findSession(id)
	if sb == nil {
		apiErr(w, http.StatusGone, "sandbox_stopped", "The session has stopped")
		return
	}
	ss := sb.Session
	switch {
	case r.Method == http.MethodPost && rest[0] == "stop":
		s.stop(sb)
		res := s.response(sb, false)
		if sn := s.snapshots[sb.CurrentSnapshot]; sn != nil {
			res["snapshot"] = s.snapshotView(sn)
		}
		writeJSON(w, http.StatusOK, res)
	case r.Method == http.MethodPost && rest[0] == "extend-timeout":
		d, _ := body["duration"].(float64)
		if d < 1000 || time.Duration(ss.timeout+int64(d))*time.Millisecond > SessionCap {
			apiErr(w, http.StatusBadRequest, "sandbox_timeout_invalid", "the timeout exceeds the plan limit")
			return
		}
		ss.timeout += int64(d)
		writeJSON(w, http.StatusOK, map[string]any{"session": s.sessionView(sb)})
	case r.Method == http.MethodPost && rest[0] == "network-policy":
		ss.policy, _ = json.Marshal(body)
		ss.policyUpdates++
		writeJSON(w, http.StatusOK, map[string]any{"session": s.sessionView(sb)})
	case r.Method == http.MethodPost && rest[0] == "cmd" && len(rest) == 1:
		s.command(w, sb, body)
	case r.Method == http.MethodGet && rest[0] == "cmd" && len(rest) == 2:
		code, ok := ss.commands[rest[1]]
		if !ok {
			apiErr(w, http.StatusNotFound, "command_not_found_or_exited", "command not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"command": map[string]any{"id": rest[1], "sessionId": id, "exitCode": code}})
	case r.Method == http.MethodGet && rest[0] == "cmd" && len(rest) == 3 && rest[2] == "logs":
		if _, ok := ss.commands[rest[1]]; !ok {
			apiErr(w, http.StatusNotFound, "command_not_found_or_exited", "command not found")
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		if out := ss.output[rest[1]]; out != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"stream": "stdout", "data": out})
		}
	default:
		apiErr(w, http.StatusNotFound, "not_found", "no route")
	}
}

func (s *Server) command(w http.ResponseWriter, sb *Sandbox, body map[string]any) {
	ss := sb.Session
	cmd, _ := body["command"].(string)
	var args []string
	if a, ok := body["args"].([]any); ok {
		for _, v := range a {
			str, _ := v.(string)
			args = append(args, str)
		}
	}
	env := map[string]string{}
	if e, ok := body["env"].(map[string]any); ok {
		for k, v := range e {
			env[k], _ = v.(string)
		}
	}
	wait := body["wait"] == true
	if body["sudo"] == true {
		apiErr(w, http.StatusBadRequest, "executable_not_found", "executable file not found in $PATH: sudo")
		return
	}
	s.seq++
	cid := fmt.Sprintf("cmd_%d", s.seq)
	exit, stdout := 127, ""
	running := false
	script := ""
	if cmd == "/bin/sh" && len(args) == 2 && args[0] == "-c" {
		script = args[1]
	}
	marker, _, _ := strings.Cut(script, "\n")
	switch {
	case marker == "# opengent:vercel-prepare":
		ss.mounted = true
		_ = os.MkdirAll(ss.stateDir, 0o700)
		exit = 0
		if ss.initRunning {
			stdout = "og-init-running\n"
		}
	case marker == "# opengent:vercel-init" && !wait:
		ss.initRunning, ss.initEnv, running = true, env, true
		if s.OnInit != nil {
			ctx, cancel := context.WithCancel(context.Background())
			ss.cancel = cancel
			info := Session{Sandbox: sb.Name, ID: ss.id, Env: mapsClone(env), IdentityDir: filepath.Join(ss.stateDir, "identity")}
			go s.OnInit(ctx, info)
		}
	case marker == "# opengent:vercel-token":
		exit = 3
		if ss.mounted {
			dir := filepath.Join(ss.stateDir, "identity")
			path := filepath.Join(dir, "bootstrap-token")
			if os.MkdirAll(dir, 0o700) == nil &&
				os.WriteFile(path+".tmp", []byte(env["OG_TOKEN"]), 0o600) == nil &&
				os.Rename(path+".tmp", path) == nil {
				ss.tokens = append(ss.tokens, env["OG_TOKEN"])
				exit = 0
			}
		}
	case cmd == "runuser" && len(args) == 6 && args[0] == "-u" && args[1] == "agent":
		switch args[5] {
		case AgentWriteScript:
			sb.Files[env["OG_PATH"]] = env["OG_CONTENT"]
			exit = 0
		case AgentReadScript:
			if c, ok := sb.Files[env["OG_PATH"]]; ok {
				exit, stdout = 0, c
			} else {
				exit = 1
			}
		}
	}
	if running {
		ss.commands[cid] = nil
	} else {
		ss.commands[cid] = &exit
	}
	ss.output[cid] = stdout
	rec := map[string]any{"id": cid, "name": cmd, "args": args, "sessionId": ss.id, "exitCode": nil, "startedAt": s.now().UnixMilli()}
	if !wait {
		if !running {
			rec["exitCode"] = exit
		}
		writeJSON(w, http.StatusOK, map[string]any{"command": rec})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	_ = enc.Encode(map[string]any{"command": rec})
	done := mapsClone(rec)
	done["exitCode"] = exit
	_ = enc.Encode(map[string]any{"command": done})
}

func (s *Server) sessionView(sb *Sandbox) map[string]any {
	ss := sb.Session
	if ss == nil {
		return s.stoppedSessions[sb.stoppedID]
	}
	v := map[string]any{
		"projectId": s.ProjectID, "sourceSandboxName": sb.Name, "region": sb.Region,
		"id": ss.id, "status": ss.status, "timeout": ss.timeout, "requestedAt": ss.startedAt, "startedAt": ss.startedAt,
		"networkPolicy": legacyPolicy(ss.policy),
	}
	if sb.CurrentSnapshot != "" {
		v["sourceSnapshotId"] = sb.CurrentSnapshot
	}
	return v
}

func (s *Server) sandboxView(sb *Sandbox) map[string]any {
	v := map[string]any{
		"name": sb.Name, "status": sb.Status, "persistent": sb.Persistent, "region": sb.Region, "image": sb.Image,
		"vcpus": sb.VCPUs, "memory": sb.Memory, "timeout": sb.Timeout, "snapshotExpiration": sb.SnapshotExpiration,
		"networkPolicy": legacyPolicy(sb.Policy), "tags": sb.Tags, "currentSessionId": sb.stoppedID,
	}
	if sb.KeepLast > 0 {
		v["keepLastSnapshots"] = map[string]any{"count": sb.KeepLast, "deleteEvicted": sb.DeleteEvicted}
	}
	if sb.CurrentSnapshot != "" {
		v["currentSnapshotId"] = sb.CurrentSnapshot
	}
	if sb.Session != nil {
		v["currentSessionId"] = sb.Session.id
	}
	return v
}

func (s *Server) response(sb *Sandbox, resumed bool) map[string]any {
	res := map[string]any{"sandbox": s.sandboxView(sb), "routes": []any{}, "resumed": resumed}
	if sb.Session != nil || sb.stoppedID != "" {
		res["session"] = s.sessionView(sb)
	}
	return res
}

func ipv6CIDR(pol map[string]any) string {
	sub, _ := pol["subnets"].(map[string]any)
	for _, k := range []string{"allow", "deny"} {
		list, _ := sub[k].([]any)
		for _, v := range list {
			if c, _ := v.(string); strings.Contains(c, ":") {
				return c
			}
		}
	}
	return ""
}

func legacyPolicy(raw json.RawMessage) map[string]any {
	var p struct {
		Mode    string `json:"mode"`
		Allow   any    `json:"allow"`
		Subnets *struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"subnets"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.Mode == "allow-all" || p.Mode == "deny-all" {
		return map[string]any{"mode": p.Mode}
	}
	domains := []string{}
	if list, ok := p.Allow.([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok {
				domains = append(domains, s)
			}
		}
	}
	out := map[string]any{"mode": "custom", "allowedDomains": domains, "allowedCIDRs": []string{}, "deniedCIDRs": []string{}}
	if p.Subnets != nil {
		if p.Subnets.Allow != nil {
			out["allowedCIDRs"] = p.Subnets.Allow
		}
		if p.Subnets.Deny != nil {
			out["deniedCIDRs"] = p.Subnets.Deny
		}
	}
	return out
}

func testRegistry() http.Handler {
	reg := registry.New(registry.Logger(discardLogger()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", "attachment")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		reg.ServeHTTP(w, r)
	})
}

func (s *Server) vcrHandler(reg http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != s.TeamID || pass != s.Token {
			w.Header().Set("WWW-Authenticate", `Basic realm="vcr.vercel.com"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		prefix := "/v2/" + s.TeamSlug + "/" + s.ProjectName + "/"
		if r.URL.Path != "/v2/" && !strings.HasPrefix(r.URL.Path, prefix) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		reg.ServeHTTP(rec, r)
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/") && rec.status/100 == 2 {
			repo, ref, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/manifests/")
			dg := rec.Header().Get("Docker-Content-Digest")
			s.mu.Lock()
			img := &image{digest: dg}
			s.images[repo+"@"+dg] = img
			if !strings.HasPrefix(ref, "sha256:") {
				s.images[repo+":"+ref] = img
			}
			s.mu.Unlock()
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) Pushed(ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.images[ref]
	return ok
}

func Host(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "http://")
}

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }
