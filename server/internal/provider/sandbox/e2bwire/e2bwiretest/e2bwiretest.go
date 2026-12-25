package e2bwiretest

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

const (
	DialectE2B         = "e2b"
	DialectCubeSandbox = "cubesandbox"
	DialectSpace       = "space"
)

type Server struct {
	Mu sync.Mutex

	Dialect string
	APIKey  string
	Domain  string

	Templates map[string]*Template
	Sandboxes map[string]*Sandbox
	Created   []map[string]any
	Starts    []Start
	Renewed   []string
	Deleted   []string
	Networks  []Network
	Events    []string

	BuildBody   map[string]any
	BuildStarts []map[string]any
	Seq         int
	Lists       int
	HiddenLists int

	BuildPolls             int
	BuildFails             bool
	ImmediateTemplateReady bool
	ExitCode               int
	NetworkFails           bool
	PauseBusy              bool
	LingerAfterDel         bool
	EnableFileOps          bool
	Now                    func() time.Time

	V3Requested       bool
	TemplateDetailHit bool

	OnInit  func(sb *Sandbox, env map[string]string)
	OnToken func(sb *Sandbox, token string)
	OnStop  func(sb *Sandbox)
}

type Network struct {
	Sandbox string
	Body    map[string]any
}

type Template struct {
	ID, Build, Status string
	Polls             int
	Created           time.Time
}

type Sandbox struct {
	Metadata                      map[string]any
	ID, Instance, State, Template string
	Started                       time.Time
	Files                         map[string]string
}

type Start struct {
	Sandbox, Host, Token, Auth string
	Script                     string
	Args                       []string
	Env                        map[string]string
}

var (
	writeFileRegexp = regexp.MustCompile(`printf %s "([^"]*)" > "([^"]+)"`)
	readFileRegexp  = regexp.MustCompile(`^cat (.+)$`)
)

func New(dialect string) *Server {
	domain := ""
	switch dialect {
	case DialectCubeSandbox:
		domain = "cube.app"
	case DialectSpace:
		domain = "local.e2b.test"
	}
	return &Server{
		Dialect:    dialect,
		APIKey:     "key",
		Domain:     domain,
		Templates:  map[string]*Template{},
		Sandboxes:  map[string]*Sandbox{},
		BuildPolls: 2,
	}
}

func (f *Server) clock() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now().UTC()
}

func (f *Server) ByID(id string) *Template {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.ByIDLocked(id)
}

func (f *Server) ByIDLocked(id string) *Template {
	for _, t := range f.Templates {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func (f *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if r.URL.Path == "/process.Process/Start" {
		f.serveStart(w, r)
		return
	}
	if r.Header.Get(e2bwire.APIKeyHeader) != f.APIKey {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":401,"message":"Invalid API key"}`)
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	p := r.URL.Path
	parts := strings.Split(strings.Trim(p, "/"), "/")
	writeJSON := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func() { writeJSON(http.StatusNotFound, map[string]any{"code": 404, "message": "not found"}) }
	session := func(s *Sandbox) map[string]any {
		out := map[string]any{"sandboxID": s.ID, "templateID": s.Template, "envdAccessToken": "tok-" + s.ID}
		if f.Domain != "" {
			out["domain"] = f.Domain
		}
		if f.Dialect == DialectE2B {
			out["clientID"] = "c"
			out["envdVersion"] = "0.5.0"
		}
		return out
	}
	switch {
	case p == "/v3/templates" && r.Method == http.MethodPost && f.Dialect == DialectCubeSandbox:
		f.V3Requested = true
		notFound()
	case p == "/v2/sandboxes" && r.Method == http.MethodGet:
		f.Lists++
		want := strings.TrimPrefix(r.URL.Query().Get("metadata"), e2bwire.MetaInstance+"=")
		var states []string
		for _, v := range r.URL.Query()["state"] {
			states = append(states, strings.Split(v, ",")...)
		}
		if f.Dialect == DialectE2B && len(r.URL.Query()["state"]) > 1 {
			writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "parameter 'state' is not exploded, but is specified multiple times"})
			return
		}
		items := []any{}
		for _, s := range f.Sandboxes {
			if f.HiddenLists > 0 && want != "" && s.Instance == want {
				f.HiddenLists--
				continue
			}
			if (want == "" || s.Instance == want) && (len(states) == 0 || slices.Contains(states, s.State)) {
				items = append(items, map[string]any{
					"metadata": s.Metadata, "sandboxID": s.ID, "state": s.State,
					"startedAt": s.Started.Format(time.RFC3339Nano), "templateID": s.Template,
				})
			}
		}
		writeJSON(http.StatusOK, items)
	case p == "/sandboxes" && r.Method == http.MethodPost:
		tpl, _ := body["templateID"].(string)
		if t := f.ByIDLocked(tpl); t == nil || t.Status != "ready" {
			writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "template not ready"})
			return
		}
		f.Created = append(f.Created, body)
		f.Seq++
		meta, _ := body["metadata"].(map[string]any)
		instID, _ := meta[e2bwire.MetaInstance].(string)
		s := &Sandbox{
			Metadata: meta, ID: fmt.Sprintf("sb%d", f.Seq), Instance: instID,
			State: "running", Started: f.clock(), Template: tpl, Files: map[string]string{},
		}
		f.Sandboxes[s.ID] = s
		writeJSON(http.StatusCreated, session(s))
	case len(parts) == 3 && parts[0] == "sandboxes" && r.Method == http.MethodPost:
		s, ok := f.Sandboxes[parts[1]]
		if !ok {
			notFound()
			return
		}
		switch parts[2] {
		case "connect":
			code := http.StatusOK
			if s.State == "paused" {
				s.State, s.Started = "running", f.clock()
				if f.Dialect == DialectE2B {
					code = http.StatusCreated
				}
			}
			writeJSON(code, session(s))
		case "pause":
			if f.Dialect == DialectE2B && s.State == "paused" {
				writeJSON(http.StatusConflict, map[string]any{"code": 409, "message": "already paused"})
				return
			}
			s.State = "paused"
			if f.OnStop != nil {
				f.OnStop(s)
			}
			if f.PauseBusy {
				f.HiddenLists = 2
				writeJSON(http.StatusServiceUnavailable, map[string]any{"code": 503, "message": "sandbox changed before suspended pod retirement"})
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "timeout":
			f.Renewed = append(f.Renewed, s.ID)
			w.WriteHeader(http.StatusNoContent)
		default:
			notFound()
		}
	case len(parts) == 3 && parts[0] == "sandboxes" && parts[2] == "network" && r.Method == http.MethodPut && f.Dialect == DialectE2B:
		if _, ok := f.Sandboxes[parts[1]]; !ok {
			notFound()
			return
		}
		if f.NetworkFails {
			writeJSON(http.StatusInternalServerError, map[string]any{"code": 500, "message": "network update failed"})
			return
		}
		f.Networks = append(f.Networks, Network{Sandbox: parts[1], Body: body})
		f.Events = append(f.Events, "network:"+parts[1])
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodGet:
		s, ok := f.Sandboxes[parts[1]]
		if !ok {
			notFound()
			return
		}
		writeJSON(http.StatusOK, map[string]any{
			"sandboxID": s.ID, "state": s.State, "startedAt": s.Started.Format(time.RFC3339Nano),
			"templateID": s.Template, "metadata": s.Metadata,
		})
	case len(parts) == 2 && parts[0] == "sandboxes" && r.Method == http.MethodDelete:
		s, ok := f.Sandboxes[parts[1]]
		if !ok {
			if f.Dialect == DialectE2B {
				notFound()
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if f.OnStop != nil {
			f.OnStop(s)
		}
		if !f.LingerAfterDel {
			delete(f.Sandboxes, parts[1])
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[0] == "templates" && parts[1] == "aliases" && r.Method == http.MethodGet:
		t, ok := f.Templates[parts[2]]
		if !ok || (f.Dialect == DialectSpace && t.Status != "ready") {
			notFound()
			return
		}
		res := map[string]any{"templateID": t.ID}
		if f.Dialect == DialectE2B {
			res["public"] = false
		}
		writeJSON(http.StatusOK, res)
	case p == "/v3/templates" && r.Method == http.MethodPost:
		name, _ := body["name"].(string)
		f.Seq++
		t := &Template{ID: fmt.Sprintf("tpl%d", f.Seq), Build: fmt.Sprintf("b%d", f.Seq), Status: "waiting", Created: f.clock()}
		f.Templates[name] = t
		res := map[string]any{"templateID": t.ID, "buildID": t.Build}
		if f.Dialect == DialectE2B {
			res["public"] = false
			res["names"] = []string{name}
			res["tags"] = []string{}
			res["aliases"] = []string{}
		}
		writeJSON(http.StatusAccepted, res)
	case p == "/templates" && r.Method == http.MethodPost && f.Dialect == DialectCubeSandbox:
		name, _ := body["name"].(string)
		f.BuildBody = body
		f.Seq++
		status := "building"
		if f.ImmediateTemplateReady {
			status = "ready"
		}
		t := &Template{ID: fmt.Sprintf("tpl-%d", f.Seq), Build: fmt.Sprintf("job%d", f.Seq), Status: status, Created: f.clock()}
		f.Templates[name] = t
		writeJSON(http.StatusAccepted, map[string]any{"jobID": t.Build, "templateID": t.ID, "status": "PENDING"})
	case len(parts) == 5 && parts[0] == "v2" && parts[1] == "templates" && parts[3] == "builds" && r.Method == http.MethodPost:
		t := f.ByIDLocked(parts[2])
		if t == nil || t.Build != parts[4] || body["fromImage"] == "" {
			notFound()
			return
		}
		if f.Dialect == DialectSpace {
			if _, hasCreds := body["fromImageRegistry"]; hasCreds {
				writeJSON(http.StatusBadRequest, map[string]any{"code": 400, "message": "fromImageRegistry not supported"})
				return
			}
		}
		f.BuildStarts = append(f.BuildStarts, body)
		if f.ImmediateTemplateReady {
			t.Status = "ready"
		} else {
			t.Status = "building"
		}
		w.WriteHeader(http.StatusAccepted)
	case len(parts) == 5 && parts[0] == "templates" && parts[2] == "builds" && parts[4] == "status" && r.Method == http.MethodGet:
		t := f.ByIDLocked(parts[1])
		if t == nil {
			notFound()
			return
		}
		t.Polls++
		if t.Status == "building" && t.Polls >= f.BuildPolls {
			if f.BuildFails {
				if f.Dialect == DialectE2B {
					t.Status = "error"
				} else {
					t.Status = "failed"
				}
			} else {
				t.Status = "ready"
			}
		}
		res := map[string]any{"templateID": t.ID, "buildID": t.Build, "status": t.Status}
		if f.Dialect == DialectE2B {
			res["logs"] = []string{}
			res["logEntries"] = []any{}
		}
		if t.Status == "error" || t.Status == "failed" {
			msg := "pull failed"
			if f.Dialect == DialectE2B {
				msg = "image pull failed"
			}
			res["reason"] = map[string]any{"message": msg}
		}
		writeJSON(http.StatusOK, res)
	case len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodGet:
		if f.Dialect == DialectSpace {
			f.TemplateDetailHit = true
			writeJSON(http.StatusNotImplemented, map[string]any{"code": 501, "message": "not supported by SPACE ECW"})
			return
		}
		t := f.ByIDLocked(parts[1])
		if t == nil {
			notFound()
			return
		}
		if f.Dialect == DialectCubeSandbox {
			writeJSON(http.StatusOK, map[string]any{"templateID": t.ID, "status": strings.ToUpper(t.Status)})
			return
		}
		writeJSON(http.StatusOK, map[string]any{"templateID": t.ID, "builds": []any{
			map[string]any{"buildID": t.Build, "status": t.Status, "createdAt": t.Created.Format(time.RFC3339Nano)},
		}})
	case len(parts) == 2 && parts[0] == "templates" && r.Method == http.MethodDelete:
		for name, t := range f.Templates {
			if t.ID == parts[1] {
				delete(f.Templates, name)
				f.Deleted = append(f.Deleted, t.ID)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		notFound()
	default:
		notFound()
	}
}

func (f *Server) serveStart(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	if len(raw) < 5 || r.Header.Get("Content-Type") != "application/connect+json" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var sid string
	if f.Dialect == DialectE2B {
		sid = r.Header.Get("E2b-Sandbox-Id")
	} else {
		host, _, _ := strings.Cut(r.Host, ".")
		port, hostSID, ok := strings.Cut(host, "-")
		wantPort := strconv.Itoa(e2bwire.EnvdPort)
		hdrSID := r.Header.Get("E2b-Sandbox-Id")
		badHost := !ok || port != wantPort || (f.Domain != "" && r.Host != wantPort+"-"+hostSID+"."+f.Domain) || (hdrSID != "" && hdrSID != hostSID)
		if badHost {
			if f.Dialect == DialectCubeSandbox {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"bad request"}`)
			} else {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"code":404,"message":"Endpoint not found"}`)
			}
			return
		}
		sid = hostSID
	}
	sb, ok := f.Sandboxes[sid]
	if !ok || sb.State != "running" || r.Header.Get("X-Access-Token") != "tok-"+sid {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		Process struct {
			Args []string          `json:"args"`
			Envs map[string]string `json:"envs"`
		} `json:"process"`
	}
	_ = json.Unmarshal(raw[5:], &req)
	f.Events = append(f.Events, "start:"+sid)
	f.Starts = append(f.Starts, Start{
		Sandbox: sid, Host: r.Host, Token: r.Header.Get("X-Access-Token"), Auth: r.Header.Get("Authorization"),
		Script: strings.Join(req.Process.Args, " "), Args: slices.Clone(req.Process.Args), Env: req.Process.Envs,
	})

	stdout := ""
	exitCode := f.ExitCode
	script := ""
	if len(req.Process.Args) >= 2 && req.Process.Args[0] == "-c" {
		script = req.Process.Args[1]
	}
	switch {
	case strings.Contains(script, "bootstrap-token") && f.OnToken != nil:
		f.OnToken(sb, req.Process.Envs[e2bwire.TokenDeliveryEnv])
	case strings.Contains(script, "/opt/opengent/runtime/og-init") && f.OnInit != nil:
		f.OnInit(sb, req.Process.Envs)
	case f.EnableFileOps && writeFileRegexp.MatchString(script):
		m := writeFileRegexp.FindStringSubmatch(script)
		if sb.Files == nil {
			sb.Files = map[string]string{}
		}
		sb.Files[m[2]] = m[1]
	case f.EnableFileOps && readFileRegexp.MatchString(script):
		m := readFileRegexp.FindStringSubmatch(script)
		if val, exists := sb.Files[m[1]]; exists {
			stdout = val
		} else {
			exitCode = 1
		}
	}

	w.Header().Set("Content-Type", "application/connect+json")
	w.WriteHeader(http.StatusOK)
	frame := func(flags byte, v any) {
		b, _ := json.Marshal(v)
		var buf bytes.Buffer
		buf.WriteByte(flags)
		_ = binary.Write(&buf, binary.BigEndian, uint32(len(b))) //nolint:gosec // bounded test frame
		buf.Write(b)
		_, _ = w.Write(buf.Bytes())
	}
	if f.Dialect == DialectE2B {
		frame(0, map[string]any{"event": map[string]any{"start": map[string]any{"pid": 7}}})
	}
	if stdout != "" {
		frame(0, map[string]any{"event": map[string]any{"data": map[string]any{"stdout": base64.StdEncoding.EncodeToString([]byte(stdout))}}})
	}
	end := map[string]any{"exitCode": exitCode, "status": fmt.Sprintf("exit status %d", exitCode)}
	if f.Dialect == DialectE2B {
		end["exited"] = true
	}
	frame(0, map[string]any{"event": map[string]any{"end": end}})
	frame(2, map[string]any{})
}
