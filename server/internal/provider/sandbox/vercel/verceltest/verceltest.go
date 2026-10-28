// Package verceltest 是 Vercel Sandbox REST API 与 Vercel Container Registry（VCR）的测试替身（M7-4）：按官方 OpenAPI
// （https://vercel.com/openapi.json）与 @vercel/sandbox 3.9.0 的请求 / 应答形状实现驱动用到的接口，状态机与真实平台一致的
// 部分：持久沙箱停止时快照文件系统、只保留最近 N 份；恢复只经 GET …?resume=true（其余调用从不恢复）；恢复是冷启动——
// 进程与 tmpfs 丢失、文件系统保留；会话上限 24 小时；删除沙箱不级联删除快照（deleteOrphanSnapshots 在后台删除）。
//
// 命令接口不执行任意 shell：替身按驱动脚本首行的标记（`# opengent:vercel-*`）识别挂载 identity tmpfs、启动 og-init、投递
// 引导令牌三类命令，另外识别 AgentWriteScript / AgentReadScript（一致性测试以 agent 读写文件）。启动 og-init 时调用
// OnInit（集成测试在其中运行真实的 Runtime Agent 注册与实例隧道），会话停止时取消其 ctx 并清空 tmpfs 目录。
//
// 本包不依赖 vercel 驱动包（驱动的单元测试也使用它），标记字符串与驱动中的脚本保持一致。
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

// 一致性测试以 agent 身份读写文件的脚本（命令为 runuser -u agent -- /bin/sh -c <脚本>，路径与内容经环境变量传入）。
const (
	// AgentWriteScript 通过环境变量传入路径和内容，用于验证 agent 的写入权限。
	AgentWriteScript = `printf %s "$OG_CONTENT" > "$OG_PATH"`
	// AgentReadScript 通过环境变量传入路径，用于验证 agent 的读取权限。
	AgentReadScript = `cat "$OG_PATH"`
)

// AgentCommand 返回以 agent 身份执行 script 的命令请求体（命令以 root 运行，runuser 切换到 agent）。
func AgentCommand(script string, env map[string]string) map[string]any {
	cmd := map[string]any{"command": "runuser", "args": []string{"-u", "agent", "--", "/bin/sh", "-c", script}}
	if env != nil {
		cmd["env"] = env // Vercel 拒绝 "env": null（400）
	}
	return cmd
}

// SessionCap 是会话上限（Pro / Enterprise）。
const SessionCap = 24 * time.Hour

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// Server 是假的 Vercel：API 与 VCR 各一个 httptest 服务器，另有一个匿名可读写的源镜像仓库（模拟平台发布 Runtime 镜像的仓库）。
type Server struct {
	Token, TeamID, TeamSlug, ProjectID, ProjectName string
	// Plan 是 team 的 billing.plan（hobby / pro / enterprise；空表示 billing 为 null）。
	Plan string
	// TokenExpiresAt 为 nil 表示 Token 没有过期时间。
	TokenExpiresAt *int64
	// PreparePolls 是 VCR 把推送的镜像准备好之前 tag 状态为 preparing 的查询次数。
	PreparePolls int
	// StoppingPolls 是停止后沙箱保持 stopping 的读取次数（模拟快照耗时）。
	StoppingPolls int
	// KeepOrphans 让 deleteOrphanSnapshots 不生效（模拟后台删除未完成或不级联）。
	KeepOrphans bool
	// OnInit 在 og-init 启动时调用（会话停止时取消 ctx）。
	OnInit func(ctx context.Context, s Session)
	// Dir 是会话 tmpfs 目录的父目录。
	Dir string

	API, VCR, Source *httptest.Server

	mu        sync.Mutex
	now       func() time.Time
	seq       int
	sandboxes map[string]*Sandbox
	snapshots map[string]*Snapshot
	images    map[string]*image // "<repo>@<digest>" 与 "<repo>:<tag>"
	calls     []string
	failures  []failure
	resumes   int
}

// Session 是交给 OnInit 的会话信息。
type Session struct {
	Sandbox, ID string
	Env         map[string]string
	// IdentityDir 是 /var/lib/opengent-runtime/identity 在宿主机上的位置（tmpfs：每个会话一个新目录，停止时删除）。
	IdentityDir string
}

// Sandbox 是假平台上的沙箱。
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
	// Files 是 rootfs 上的文件（随快照保留）。
	Files    map[string]string
	Session  *session
	Sessions int
	// CreateBody 是创建请求（断言用）。
	CreateBody map[string]any
	stopping   int
}

type session struct {
	id, status    string
	startedAt     int64
	timeout       int64
	policy        json.RawMessage
	stateDir      string // tmpfs 挂载点（/var/lib/opengent-runtime）
	mounted       bool
	initRunning   bool
	cancel        context.CancelFunc
	commands      map[string]*int
	output        map[string]string // 命令的标准输出（经 /cmd/{id}/logs 读取）
	tokens        []string
	initEnv       map[string]string
	policyUpdates int
}

// Snapshot 是假平台上的快照。
type Snapshot struct {
	ID, Sandbox, Status string
	Expiration          int64
	background          int // deleteOrphanSnapshots 后经过几次列出才真正删除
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

// New 启动假平台。
func New(dir string) *Server {
	s := &Server{ //nolint:gosec // 替身的测试 Token
		Token: "vercel-token", TeamID: "team_test", TeamSlug: "acme", ProjectID: "prj_test", ProjectName: "opengent",
		Plan: "pro", Dir: dir, now: time.Now,
		sandboxes: map[string]*Sandbox{}, snapshots: map[string]*Snapshot{}, images: map[string]*image{},
	}
	s.API = httptest.NewServer(http.HandlerFunc(s.serveAPI))
	s.VCR = httptest.NewServer(s.vcrHandler(registry.New(registry.Logger(discardLogger()))))
	s.Source = httptest.NewServer(registry.New(registry.Logger(discardLogger())))
	return s
}

// Close 停止所有会话与服务器。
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

// SetClock 替换时钟（会话开始时间、续期上限）。
func (s *Server) SetClock(now func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = now
}

// Fail 让之后 times 次匹配 method 与路径前缀的请求返回错误。
func (s *Server) Fail(method, pathPrefix string, status int, code string, times int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, failure{method: method, prefix: pathPrefix, status: status, code: code, times: times})
}

// ClearFailures 取消尚未触发的注入错误。
func (s *Server) ClearFailures() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = nil
}

// Calls 返回收到的请求（"METHOD 路径?查询"）。
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Resumes 返回经 resume=true 恢复的次数。
func (s *Server) Resumes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resumes
}

// Get 返回沙箱的副本（不存在时 nil）。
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

// Snapshots 返回沙箱名下未删除的快照。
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

// SessionState 是当前会话的可观察状态。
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

// Session 返回沙箱当前会话的状态（没有运行中的会话时 ok 为 false）。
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

// Expire 模拟会话到期（超时或 24 小时上限）：与停止相同，持久沙箱自动快照。
func (s *Server) Expire(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sb, ok := s.sandboxes[name]; ok && sb.Session != nil {
		s.stop(sb)
		sb.stopping = 0
		sb.Status = "stopped"
	}
}

// DeleteSnapshotsOutOfBand 模拟快照在平台侧丢失（例如在 Vercel 控制台被删除、或过期）。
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
	// 与真实 Vercel 相同：POST 必须带 JSON 正文（没有 Content-Type 时 415）。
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
	// 与真实 Vercel 相同，网络策略的 subnets 只接受 IPv4 网段（创建、PATCH 与会话的 network-policy）。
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
		writeJSON(w, http.StatusOK, map[string]any{"id": s.ProjectID, "name": s.ProjectName})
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

// imageReady 解析创建请求中的镜像（`<team slug>/<project>/<repo>@sha256:…`）并报告 VCR 是否已准备好。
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
	dir := filepath.Join(s.Dir, fmt.Sprintf("session-%d", s.seq))
	sb.Session = &session{
		id: fmt.Sprintf("sbx_%d", s.seq), status: "running", startedAt: s.now().UnixMilli(), timeout: sb.Timeout,
		policy: sb.Policy, stateDir: dir, commands: map[string]*int{}, output: map[string]string{},
	}
	sb.Status = "running"
	sb.Sessions++
}

// stop 结束会话：进程与 tmpfs 丢失；持久沙箱快照文件系统，按 keepLastSnapshots 淘汰旧快照。
func (s *Server) stop(sb *Sandbox) {
	if sb.Session == nil {
		return
	}
	s.endSession(sb)
	sb.Session = nil
	if sb.Persistent {
		s.seq++
		sn := &Snapshot{ID: fmt.Sprintf("snap_%028d", s.seq), Sandbox: sb.Name, Status: "created", Expiration: sb.SnapshotExpiration}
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
		writeJSON(w, http.StatusOK, map[string]any{"sandbox": map[string]any{"name": name, "status": "stopped"}})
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
	return map[string]any{"id": sn.ID, "sourceSessionId": "", "status": sn.Status, "expiration": sn.Expiration}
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
		writeJSON(w, http.StatusOK, map[string]any{"sandbox": s.sandboxView(sb), "session": map[string]any{"id": id, "status": "stopped"}})
	case r.Method == http.MethodPost && rest[0] == "extend-timeout":
		d, _ := body["duration"].(float64)
		if d < 1000 || time.Duration(ss.timeout+int64(d))*time.Millisecond > SessionCap {
			apiErr(w, http.StatusBadRequest, "sandbox_timeout_invalid", "the timeout exceeds the plan limit")
			return
		}
		ss.timeout += int64(d)
		writeJSON(w, http.StatusOK, map[string]any{"session": s.sessionView(ss)})
	case r.Method == http.MethodPost && rest[0] == "network-policy":
		ss.policy, _ = json.Marshal(body)
		ss.policyUpdates++
		writeJSON(w, http.StatusOK, map[string]any{"session": s.sessionView(ss)})
	case r.Method == http.MethodPost && rest[0] == "cmd" && len(rest) == 1:
		s.command(w, sb, body)
	case r.Method == http.MethodGet && rest[0] == "cmd" && len(rest) == 2:
		code, ok := ss.commands[rest[1]]
		if !ok {
			apiErr(w, http.StatusNotFound, "command_not_found_or_exited", "command not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"command": map[string]any{"id": rest[1], "exitCode": code}})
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

// command 执行命令（见包注释）。wait 时以 JSON 行流应答（与真实 Vercel 相同只有命令记录，输出经 /cmd/{id}/logs 读取），
// 否则立即返回命令记录（分离运行）。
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
		// 与真实 Vercel 上的 Runtime 镜像相同：sudo 在镜像中执行 sudo，镜像里没有它。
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
			if os.MkdirAll(dir, 0o700) == nil && os.WriteFile(filepath.Join(dir, "bootstrap-token"), []byte(env["OG_TOKEN"]), 0o600) == nil {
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

func (s *Server) sessionView(ss *session) map[string]any {
	return map[string]any{
		"id": ss.id, "status": ss.status, "timeout": ss.timeout, "requestedAt": ss.startedAt, "startedAt": ss.startedAt,
		"networkPolicy": legacyPolicy(ss.policy),
	}
}

func (s *Server) sandboxView(sb *Sandbox) map[string]any {
	v := map[string]any{
		"name": sb.Name, "status": sb.Status, "persistent": sb.Persistent, "region": sb.Region, "image": sb.Image,
		"vcpus": sb.VCPUs, "memory": sb.Memory, "timeout": sb.Timeout, "snapshotExpiration": sb.SnapshotExpiration,
		"networkPolicy": legacyPolicy(sb.Policy), "tags": sb.Tags, "currentSessionId": "",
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
	if sb.Session != nil {
		res["session"] = s.sessionView(sb.Session)
	}
	return res
}

// ipv6CIDR 返回策略 subnets 中第一个 IPv6 网段。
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

// legacyPolicy 把下发的策略（SDK 格式）换成应答中的旧格式。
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

// vcrHandler 是 VCR：要求 Basic 认证（用户名 team ID、密码 Token），只允许本 team / project 下的仓库；记录推送的清单
// （按 tag 与 digest），供 REST 的 tag 状态与创建时的镜像校验使用。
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
		rec := &statusRecorder{ResponseWriter: w}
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

// WriteHeader 同时记录状态码，供测试替身判断镜像清单是否推送成功。
func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Write 在首次写入正文时补记隐式的 HTTP 200 状态。
func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Pushed 报告 VCR 中是否有 ref（`<team slug>/<project>/<repo>@<digest>` 或 `:<tag>`）。
func (s *Server) Pushed(ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.images[ref]
	return ok
}

// Host 返回服务器的 host:port。
func Host(srv *httptest.Server) string {
	return strings.TrimPrefix(srv.URL, "http://")
}

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }
