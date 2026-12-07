package daytonatest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const Key = "dtn_test_key"

const AgentScriptEnv = "OG_AGENT_SCRIPT"

const AgentCommand = `if command -v runuser >/dev/null 2>&1; then exec runuser -u agent -- /bin/sh -c "$` + AgentScriptEnv + `"; fi
exec su -s /bin/sh agent -c "$` + AgentScriptEnv + `"`

type Sandbox struct {
	ID, Name, Snapshot, Target, State, ErrorReason string
	Recoverable                                    bool
	Labels                                         map[string]string
	Env                                            map[string]string
	NetworkBlockAll                                bool
	NetworkAllowList, DomainAllowList              string
	AutoStopInterval, AutoArchiveInterval          int
	AutoDeleteInterval                             int
	AutoDestroyAt                                  string
	Public                                         bool
	ToolboxOverride                                string
	Pending                                        int
	Next                                           string
	InitRunning                                    bool
	InitStarts                                     int
	Hosts                                          []string
	Token                                          string
	Files                                          map[string]string
}

type Snapshot struct {
	ID, Name, ImageName, State, ErrorReason, RegionID string
	Entrypoint                                        []string
	CPU, Memory, Disk                                 int
	Pending                                           int
	pullDenied                                        bool
}

type Registry struct {
	ID, Name, URL, Username, Password string
}

type Exec struct {
	Sandbox, Command string
	Env              map[string]string
}

type Server struct {
	Mu sync.Mutex
	*httptest.Server

	Sandboxes       map[string]*Sandbox
	Snapshots       map[string]*Snapshot
	Registries      []*Registry
	PrivatePrefix   string
	PullAuth        func(image, username, password string) bool
	Creates         []map[string]any
	SnapshotCreates []map[string]any
	Execs           []Exec
	Calls           []string
	seq             int

	OrgID                   string
	Permissions             []string
	KeyExpiresAt            *time.Time
	LimitedEgress           *bool
	OrgForbidden            bool
	Suspended               bool
	MaxCPU, MaxMem, MaxDisk float64
	Regions                 []string

	TransitionPolls    int
	SnapshotFails      string
	IgnoreNetwork      bool
	ForceTTLMinutes    int
	ExecExitCode       int
	ToolboxUnavailable int
	CreateConflictOnce bool

	// OnInitStart/OnStop 在持有 Mu 时调用，回调中禁止重入 Server（需另起 goroutine）。
	OnInitStart func(sb *Sandbox, env map[string]string)
	OnStop      func(sb *Sandbox)
	IdentityDir func(sb *Sandbox) string
}

// 使用 TLS：驱动仅向 https 的 Toolbox 发 API Key。
func New() *Server {
	f := &Server{
		Sandboxes: map[string]*Sandbox{}, Snapshots: map[string]*Snapshot{}, OrgID: "org-1",
		Permissions:   []string{"write:sandboxes", "delete:sandboxes", "write:snapshots", "delete:snapshots", "write:registries"},
		LimitedEgress: ptr(false),
		MaxCPU:        4, MaxMem: 8, MaxDisk: 10, Regions: []string{"us", "eu"}, TransitionPolls: 1,
	}
	f.Server = httptest.NewTLSServer(f)
	return f
}

func ptr[T any](v T) *T { return &v }

func (f *Server) Endpoint() string { return f.URL + "/api" }

func (f *Server) ByName(name string) *Sandbox {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.byName(name)
}

func (f *Server) ByNameLocked(name string) *Sandbox { return f.byName(name) }

func (f *Server) byName(name string) *Sandbox {
	for _, s := range f.Sandboxes {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func (f *Server) lookup(idOrName string) *Sandbox {
	if s, ok := f.Sandboxes[idOrName]; ok {
		return s
	}
	return f.byName(idOrName)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"statusCode": code, "message": msg, "error": http.StatusText(code)})
}

var imageNameRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)*:[A-Za-z0-9._-]+$`)

func (f *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Calls = append(f.Calls, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "Bearer "+Key {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"statusCode": 401, "message": "Invalid API key", "error": "Unauthorized"})
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	p := r.URL.Path
	if strings.HasPrefix(p, "/toolbox/") {
		f.serveToolbox(w, strings.Split(strings.TrimPrefix(p, "/toolbox/"), "/"), body)
		return
	}
	if !strings.HasPrefix(p, "/api/") {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(p, "/api"), "/"), "/")
	switch {
	case p == "/api/api-keys/current" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"name": "opengent", "value": "dtn_****", "permissions": f.Permissions, "organizationId": f.OrgID, "userId": "u1",
			"createdAt": "2026-10-01T00:00:00Z", "lastUsedAt": nil, "expiresAt": f.KeyExpiresAt,
		})
	case len(parts) == 2 && parts[0] == "organizations" && r.Method == http.MethodGet:
		if f.OrgForbidden {
			fail(w, http.StatusForbidden, "Forbidden resource")
			return
		}
		if parts[1] != f.OrgID {
			fail(w, http.StatusNotFound, "Organization not found")
			return
		}
		org := map[string]any{
			"id": f.OrgID, "name": "opengent", "suspended": f.Suspended, "maxCpuPerSandbox": f.MaxCPU, "maxMemoryPerSandbox": f.MaxMem,
			"maxDiskPerSandbox": f.MaxDisk, "defaultRegionId": f.Regions[0],
		}
		if f.Suspended {
			org["suspensionReason"] = "payment required"
		}
		if f.LimitedEgress != nil {
			org["sandboxLimitedNetworkEgress"] = *f.LimitedEgress
		}
		writeJSON(w, http.StatusOK, org)
	case p == "/api/regions" && r.Method == http.MethodGet:
		var out []map[string]any
		for _, id := range f.Regions {
			out = append(out, map[string]any{"id": id, "name": id, "regionType": "shared", "createdAt": "", "updatedAt": ""})
		}
		writeJSON(w, http.StatusOK, out)
	case parts[0] == "snapshots":
		f.serveSnapshots(w, r, parts, body)
	case parts[0] == "docker-registry":
		f.serveRegistries(w, r, parts, body)
	case len(parts) == 1 && parts[0] == "sandbox" && r.Method == http.MethodGet:
		f.listSandboxes(w, r)
	case parts[0] == "sandbox":
		f.serveSandbox(w, r, parts, body)
	default:
		fail(w, http.StatusNotFound, "Cannot "+r.Method+" "+p)
	}
}

func (f *Server) serveSnapshots(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	find := func(idOrName string) *Snapshot {
		for _, s := range f.Snapshots {
			if s.ID == idOrName || s.Name == idOrName {
				return s
			}
		}
		return nil
	}
	dto := func(s *Snapshot) map[string]any {
		return map[string]any{
			"id": s.ID, "name": s.Name, "imageName": s.ImageName, "state": s.State, "errorReason": nullable(s.ErrorReason), "cpu": s.CPU,
			"mem": s.Memory, "disk": s.Disk, "gpu": 0, "entrypoint": s.Entrypoint, "general": false, "size": nil, "lastUsedAt": nil,
			"sourceSandboxId": nil, "createdAt": "", "updatedAt": "", "regionIds": []string{s.RegionID},
		}
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		f.SnapshotCreates = append(f.SnapshotCreates, body)
		name, _ := body["name"].(string)
		image, _ := body["imageName"].(string)
		switch {
		case name == "":
			fail(w, http.StatusBadRequest, "name must be a string")
			return
		case strings.HasSuffix(image, ":latest"):
			fail(w, http.StatusBadRequest, `Images with tag ":latest" are not allowed`)
			return
		case !strings.Contains(image, "@sha256:") && !imageNameRE.MatchString(image):
			fail(w, http.StatusBadRequest, "Image name must include a tag (e.g., ubuntu:22.04) or digest (@sha256:...)")
			return
		case find(name) != nil:
			fail(w, http.StatusConflict, fmt.Sprintf("Snapshot with name %s already exists", name))
			return
		}
		if ep, ok := body["entrypoint"]; ok {
			if _, isList := ep.([]any); !isList {
				fail(w, http.StatusBadRequest, "entrypoint must be an array")
				return
			}
		}
		region, _ := body["regionId"].(string)
		if region == "" {
			region = f.Regions[0]
		} else if !slices.Contains(f.Regions, region) {
			fail(w, http.StatusBadRequest, "Region not found")
			return
		}
		f.seq++
		s := &Snapshot{
			ID: fmt.Sprintf("snap-%d", f.seq), Name: name, ImageName: image, State: "pending", RegionID: region, Pending: f.TransitionPolls + 1,
			CPU: intOf(body["cpu"], 1), Memory: intOf(body["memory"], 1), Disk: intOf(body["disk"], 3),
		}
		if f.PrivatePrefix != "" && strings.HasPrefix(image, f.PrivatePrefix) && !f.canPull(image) {
			s.pullDenied = true
		}
		for _, e := range anyList(body["entrypoint"]) {
			s.Entrypoint = append(s.Entrypoint, fmt.Sprint(e))
		}
		f.Snapshots[s.ID] = s
		writeJSON(w, http.StatusOK, dto(s))
	case len(parts) == 2 && r.Method == http.MethodGet:
		s := find(parts[1])
		if s == nil {
			fail(w, http.StatusNotFound, "Snapshot not found")
			return
		}
		f.advanceSnapshot(s)
		writeJSON(w, http.StatusOK, dto(s))
	case len(parts) == 2 && r.Method == http.MethodDelete:
		s := find(parts[1])
		if s == nil {
			fail(w, http.StatusNotFound, "Snapshot not found")
			return
		}
		delete(f.Snapshots, s.ID)
		w.WriteHeader(http.StatusOK)
	case len(parts) == 3 && parts[2] == "activate" && r.Method == http.MethodPost:
		s := find(parts[1])
		if s == nil {
			fail(w, http.StatusNotFound, "Snapshot not found")
			return
		}
		if s.State != "inactive" {
			fail(w, http.StatusBadRequest, "Snapshot is already active")
			return
		}
		s.State, s.Pending = "pending", f.TransitionPolls
		writeJSON(w, http.StatusOK, dto(s))
	default:
		fail(w, http.StatusNotFound, "not found")
	}
}

func (f *Server) advanceSnapshot(s *Snapshot) {
	if s.State != "pending" && s.State != "pulling" {
		return
	}
	if s.Pending > 0 {
		s.Pending--
		s.State = "pulling"
		return
	}
	if f.SnapshotFails != "" {
		s.State, s.ErrorReason, f.SnapshotFails = "error", f.SnapshotFails, ""
		return
	}
	if s.pullDenied {
		s.State, s.ErrorReason = "error", "Failed to pull image "+s.ImageName+": unauthorized: authentication required"
		return
	}
	s.State = "active"
}

func (f *Server) canPull(image string) bool {
	for _, reg := range f.Registries {
		u := strings.TrimPrefix(strings.TrimPrefix(reg.URL, "https://"), "http://")
		if !strings.HasPrefix(image, u) {
			continue
		}
		if next := image[len(u):]; next != "" && next[0] != '/' && next[0] != ':' {
			continue
		}
		return f.PullAuth != nil && f.PullAuth(image, reg.Username, reg.Password)
	}
	return false
}

func (f *Server) serveRegistries(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if !slices.Contains(f.Permissions, "write:registries") && r.Method != http.MethodGet {
		fail(w, http.StatusForbidden, "Forbidden resource")
		return
	}
	dto := func(reg *Registry) map[string]any {
		return map[string]any{
			"id": reg.ID, "name": reg.Name, "url": reg.URL, "username": reg.Username, "project": "", "registryType": "organization",
			"createdAt": "", "updatedAt": "",
		}
	}
	str := func(k string) string { v, _ := body[k].(string); return v }
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, reg := range f.Registries {
			out = append(out, dto(reg))
		}
		writeJSON(w, http.StatusOK, out)
	case len(parts) == 1 && r.Method == http.MethodPost:
		if str("name") == "" || str("url") == "" || str("username") == "" || str("password") == "" {
			fail(w, http.StatusBadRequest, "name, url, username and password are required")
			return
		}
		f.seq++
		reg := &Registry{ID: fmt.Sprintf("reg-%d", f.seq), Name: str("name"), URL: strings.TrimRight(str("url"), "/"), Username: str("username"), Password: str("password")}
		f.Registries = append(f.Registries, reg)
		writeJSON(w, http.StatusCreated, dto(reg))
	case len(parts) == 2 && r.Method == http.MethodPatch:
		for _, reg := range f.Registries {
			if reg.ID == parts[1] {
				reg.Name, reg.URL, reg.Username = str("name"), strings.TrimRight(str("url"), "/"), str("username")
				if pw := str("password"); pw != "" {
					reg.Password = pw
				}
				writeJSON(w, http.StatusOK, dto(reg))
				return
			}
		}
		fail(w, http.StatusNotFound, "Docker registry not found")
	case len(parts) == 2 && r.Method == http.MethodDelete:
		for i, reg := range f.Registries {
			if reg.ID == parts[1] {
				f.Registries = slices.Delete(f.Registries, i, i+1)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		fail(w, http.StatusNotFound, "Docker registry not found")
	default:
		fail(w, http.StatusNotFound, "not found")
	}
}

func (f *Server) listSandboxes(w http.ResponseWriter, r *http.Request) {
	snaps := r.URL.Query()["snapshots"]
	items := []map[string]any{}
	for _, sb := range f.Sandboxes {
		if sb.State == "destroyed" || (len(snaps) > 0 && !slices.Contains(snaps, sb.Snapshot)) {
			continue
		}
		items = append(items, f.dto(sb))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": nil})
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func intOf(v any, def int) int {
	if n, ok := v.(float64); ok {
		return int(n)
	}
	return def
}

func anyList(v any) []any {
	l, _ := v.([]any)
	return l
}

func validAllowList(list string) error {
	items := strings.Split(list, ",")
	if len(items) > 10 {
		return fmt.Errorf("network allow list cannot contain more than 10 items")
	}
	for _, it := range items {
		pfx, err := netip.ParsePrefix(strings.TrimSpace(it))
		if err != nil || !pfx.Addr().Is4() {
			return fmt.Errorf("invalid CIDR %q", it)
		}
	}
	return nil
}

func (f *Server) dto(s *Sandbox) map[string]any {
	out := map[string]any{
		"id": s.ID, "organizationId": f.OrgID, "name": s.Name, "snapshot": s.Snapshot, "user": "daytona", "env": s.Env, "labels": s.Labels,
		"public": s.Public, "networkBlockAll": s.NetworkBlockAll, "target": s.Target, "cpu": 1, "gpu": 0, "memory": 1, "disk": 3, "kvm": false,
		"state": s.State, "recoverable": s.Recoverable, "autoStopInterval": s.AutoStopInterval, "autoArchiveInterval": s.AutoArchiveInterval,
		"autoDeleteInterval": s.AutoDeleteInterval, "toolboxProxyUrl": f.URL + "/toolbox", "sandboxClass": "container",
	}
	if s.ToolboxOverride != "" {
		out["toolboxProxyUrl"] = s.ToolboxOverride
	}
	if s.ErrorReason != "" {
		out["errorReason"] = s.ErrorReason
	}
	if s.NetworkAllowList != "" {
		out["networkAllowList"] = s.NetworkAllowList
	}
	if s.DomainAllowList != "" {
		out["domainAllowList"] = s.DomainAllowList
	}
	if s.AutoDestroyAt != "" {
		out["autoDestroyAt"] = s.AutoDestroyAt
	}
	return out
}

func (f *Server) advance(s *Sandbox) {
	if s.Next == "" {
		return
	}
	if s.Pending > 0 {
		s.Pending--
		return
	}
	s.State, s.Next = s.Next, ""
	switch s.State {
	case "stopped":
		f.stopped(s)
	case "destroyed":
		f.stopped(s)
		delete(f.Sandboxes, s.ID)
	}
}

func (f *Server) stopped(s *Sandbox) {
	s.InitRunning, s.Token = false, ""
	if f.IdentityDir != nil {
		if dir := f.IdentityDir(s); dir != "" {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
	if f.OnStop != nil {
		f.OnStop(s)
	}
}

func (f *Server) transition(s *Sandbox, via, to string) {
	s.State, s.Next, s.Pending = via, to, f.TransitionPolls
}

func (f *Server) serveSandbox(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if len(parts) == 1 && r.Method == http.MethodPost {
		f.createSandbox(w, body)
		return
	}
	if len(parts) < 2 {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	s := f.lookup(parts[1])
	if s == nil {
		fail(w, http.StatusNotFound, fmt.Sprintf("Sandbox with ID or name %s not found", parts[1]))
		return
	}
	switch {
	case len(parts) == 2 && r.Method == http.MethodGet:
		f.advance(s)
		writeJSON(w, http.StatusOK, f.dto(s))
	case len(parts) == 2 && r.Method == http.MethodDelete:
		if s.State != "destroying" {
			f.transition(s, "destroying", "destroyed")
		}
		writeJSON(w, http.StatusOK, f.dto(s))
	case len(parts) == 3 && parts[2] == "start" && r.Method == http.MethodPost:
		switch s.State {
		case "started":
		case "stopped":
			f.transition(s, "starting", "started")
		case "archived":
			f.transition(s, "restoring", "started")
		default:
			fail(w, http.StatusBadRequest, "Sandbox is not in a valid state to be started: "+s.State)
			return
		}
		writeJSON(w, http.StatusOK, f.dto(s))
	case len(parts) == 3 && parts[2] == "stop" && r.Method == http.MethodPost:
		if s.State != "started" {
			fail(w, http.StatusBadRequest, "Sandbox is not started")
			return
		}
		f.transition(s, "stopping", "stopped")
		writeJSON(w, http.StatusOK, f.dto(s))
	case len(parts) == 3 && parts[2] == "recover" && r.Method == http.MethodPost:
		if s.State != "error" || !s.Recoverable {
			fail(w, http.StatusBadRequest, "Sandbox is not recoverable")
			return
		}
		s.ErrorReason = ""
		f.transition(s, "restoring", "started")
		writeJSON(w, http.StatusOK, f.dto(s))
	case len(parts) == 3 && parts[2] == "network-settings" && r.Method == http.MethodPost:
		f.networkSettings(w, s, body)
	case len(parts) == 4 && parts[2] == "autostop" && r.Method == http.MethodPost:
		n, err := strconv.Atoi(parts[3])
		if err != nil || n < 0 {
			fail(w, http.StatusBadRequest, "Auto-stop interval must be a non-negative integer")
			return
		}
		s.AutoStopInterval = n
		writeJSON(w, http.StatusOK, f.dto(s))
	case len(parts) == 3 && parts[2] == "toolbox-proxy-url" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"url": f.URL + "/toolbox"})
	default:
		fail(w, http.StatusNotFound, "not found")
	}
}

func (f *Server) createSandbox(w http.ResponseWriter, body map[string]any) {
	f.Creates = append(f.Creates, body)
	name, _ := body["name"].(string)
	if name != "" && f.byName(name) != nil {
		fail(w, http.StatusConflict, fmt.Sprintf("Sandbox with name %s already exists", name))
		return
	}
	modes := 0
	block, _ := body["networkBlockAll"].(bool)
	allow, _ := body["networkAllowList"].(string)
	domains, _ := body["domainAllowList"].(string)
	for _, set := range []bool{block, allow != "", domains != ""} {
		if set {
			modes++
		}
	}
	if modes > 1 {
		fail(w, http.StatusBadRequest, "networkBlockAll, networkAllowList and domainAllowList are mutually exclusive")
		return
	}
	if allow != "" {
		if err := validAllowList(allow); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	snapName, _ := body["snapshot"].(string)
	var snap *Snapshot
	for _, s := range f.Snapshots {
		if s.Name == snapName || s.ID == snapName {
			snap = s
		}
	}
	if snap == nil {
		fail(w, http.StatusBadRequest, fmt.Sprintf("Snapshot %s not found. Did you add it through the Daytona Dashboard?", snapName))
		return
	}
	target, _ := body["target"].(string)
	if target == "" {
		target = f.Regions[0]
	}
	if snap.State != "active" {
		fail(w, http.StatusBadRequest, fmt.Sprintf("Snapshot %s is %s", snapName, snap.State))
		return
	}
	if snap.RegionID != target {
		fail(w, http.StatusBadRequest, fmt.Sprintf("Snapshot %s is not available in region %s", snapName, target))
		return
	}
	f.seq++
	s := &Sandbox{
		ID: fmt.Sprintf("0b7e%04d-sbx", f.seq), Name: name, Snapshot: snapName, Target: target, Labels: map[string]string{},
		Env: map[string]string{}, AutoStopInterval: 15, AutoArchiveInterval: 10080, AutoDeleteInterval: -1, Files: map[string]string{},
	}
	if s.Name == "" {
		s.Name = s.ID
	}
	for k, v := range mapOf(body["labels"]) {
		s.Labels[k] = fmt.Sprint(v)
	}
	for k, v := range mapOf(body["env"]) {
		s.Env[k] = fmt.Sprint(v)
	}
	if v, ok := body["autoStopInterval"].(float64); ok {
		s.AutoStopInterval = int(v)
	}
	if v, ok := body["autoArchiveInterval"].(float64); ok {
		s.AutoArchiveInterval = int(v)
	}
	if v, ok := body["autoDeleteInterval"].(float64); ok {
		s.AutoDeleteInterval = int(v)
	}
	s.Public, _ = body["public"].(bool)
	if !f.IgnoreNetwork {
		s.NetworkBlockAll, s.NetworkAllowList, s.DomainAllowList = block, allow, domains
	}
	if ttl, ok := body["ttlMinutes"].(float64); ok && ttl > 0 {
		s.AutoDestroyAt = time.Now().Add(time.Duration(ttl) * time.Minute).UTC().Format(time.RFC3339)
	}
	if f.ForceTTLMinutes > 0 {
		s.AutoDestroyAt = time.Now().Add(time.Duration(f.ForceTTLMinutes) * time.Minute).UTC().Format(time.RFC3339)
	}
	f.Sandboxes[s.ID] = s
	f.transition(s, "creating", "started")
	if f.CreateConflictOnce {
		f.CreateConflictOnce = false
		fail(w, http.StatusConflict, fmt.Sprintf("Sandbox with name %s already exists", name))
		return
	}
	writeJSON(w, http.StatusOK, f.dto(s))
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func (f *Server) networkSettings(w http.ResponseWriter, s *Sandbox, body map[string]any) {
	if f.LimitedEgress != nil && *f.LimitedEgress {
		fail(w, http.StatusForbidden, "Network settings can only be updated on Tier 3 and above")
		return
	}
	if v, ok := body["domainAllowList"].(string); ok {
		s.DomainAllowList = strings.TrimSpace(v)
	}
	if v, ok := body["networkBlockAll"].(bool); ok {
		s.NetworkBlockAll = v
		s.NetworkAllowList = ""
	}
	if v, ok := body["networkAllowList"].(string); ok {
		if v = strings.TrimSpace(v); v != "" {
			if err := validAllowList(v); err != nil {
				fail(w, http.StatusBadRequest, err.Error())
				return
			}
			s.NetworkBlockAll = false
		}
		s.NetworkAllowList = v
	}
	writeJSON(w, http.StatusOK, f.dto(s))
}

var hostsLineRE = regexp.MustCompile(`'([0-9.]+ [A-Za-z0-9.-]+)'`)

func (f *Server) serveToolbox(w http.ResponseWriter, parts []string, body map[string]any) {
	if f.ToolboxUnavailable > 0 {
		f.ToolboxUnavailable--
		fail(w, http.StatusBadGateway, "Bad Gateway")
		return
	}
	if len(parts) != 3 || parts[1] != "process" || parts[2] != "execute" {
		fail(w, http.StatusNotFound, "not found")
		return
	}
	s := f.Sandboxes[parts[0]]
	if s == nil {
		fail(w, http.StatusNotFound, "sandbox not found")
		return
	}
	if s.State != "started" {
		fail(w, http.StatusBadRequest, "Sandbox is not running")
		return
	}
	cmd, _ := body["command"].(string)
	if strings.TrimSpace(cmd) == "" {
		fail(w, http.StatusBadRequest, "command cannot be empty or whitespace-only")
		return
	}
	env := map[string]string{}
	for k, v := range mapOf(body["envs"]) {
		env[k] = fmt.Sprint(v)
	}
	f.Execs = append(f.Execs, Exec{Sandbox: s.ID, Command: cmd, Env: env})
	if f.ExecExitCode != 0 {
		writeJSON(w, http.StatusOK, map[string]any{"exitCode": f.ExecExitCode, "result": "simulated failure"})
		return
	}
	out := ""
	switch {
	case strings.Contains(cmd, "/opt/opengent/runtime/og-init"):
		var hosts []string
		for _, m := range hostsLineRE.FindAllStringSubmatch(strings.SplitN(cmd, "\n", 2)[0], -1) {
			hosts = append(hosts, m[1])
		}
		s.Hosts = hosts
		if !s.InitRunning {
			s.InitRunning = true
			s.InitStarts++
			if f.OnInitStart != nil {
				f.OnInitStart(s, env)
			}
		}
	case strings.Contains(cmd, "bootstrap-token"):
		s.Token = env["OG_BOOTSTRAP_TOKEN"]
		if f.IdentityDir != nil {
			if dir := f.IdentityDir(s); dir != "" {
				_ = os.MkdirAll(dir, 0o700)
				_ = os.WriteFile(filepath.Join(dir, "bootstrap-token"), []byte(s.Token), 0o600)
			}
		}
	case env[AgentScriptEnv] != "":
		out = f.agentCommand(s, env[AgentScriptEnv])
	default:
		out = f.agentCommand(s, cmd)
	}
	writeJSON(w, http.StatusOK, map[string]any{"exitCode": 0, "result": out})
}

var (
	writeRE = regexp.MustCompile(`printf %s '([^']*)' > '([^']+)'`)
	readRE  = regexp.MustCompile(`cat '([^']+)'`)
)

func (f *Server) agentCommand(s *Sandbox, cmd string) string {
	if m := writeRE.FindStringSubmatch(cmd); m != nil {
		s.Files[m[2]] = m[1]
		return ""
	}
	if m := readRE.FindStringSubmatch(cmd); m != nil {
		return s.Files[m[1]]
	}
	return ""
}
