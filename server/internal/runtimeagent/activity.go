package runtimeagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

const (
	runtimeActivityPath    = "/api/opengent/activity"
	defaultCPUSampleWindow = 200 * time.Millisecond
)

var errActivityEndpointUnsupported = errors.New("loopback runtime activity endpoint unsupported")

type Activity struct {
	// false 表示探测失败，控制面按活跃处理以防误休眠。
	Known                   bool       `json:"known"`
	Coverage                int        `json:"coverage,omitempty"`
	ActiveRuns              int        `json:"active_runs"`
	QueuedRuns              int        `json:"queued_runs,omitempty"`
	BackgroundTasks         int        `json:"background_tasks,omitempty"`
	OutstandingEffects      int        `json:"outstanding_effects,omitempty"`
	ActiveWorkflows         int        `json:"active_workflows,omitempty"`
	ActiveScheduledTasks    int        `json:"active_scheduled_tasks,omitempty"`
	PendingApprovalSince    *time.Time `json:"pending_approval_since,omitempty"`
	LatestPendingApprovalAt *time.Time `json:"latest_pending_approval_at,omitempty"`
	TerminalProcesses       int        `json:"terminal_processes"`
	IDEConnections          int        `json:"ide_connections,omitempty"`
	// 确认无定时任务或旧版不支持时为 nil；读取出错时 Known 置 false。
	NextScheduledRunAt *time.Time `json:"next_scheduled_run_at,omitempty"`
	LastWorkEndedAt    *time.Time `json:"last_work_ended_at,omitempty"`
	Reasons            []string   `json:"reasons,omitempty"`
}

// BusyWorkReason 返回阻止空闲休眠或空闲重启的确定性在途任务原因（不含待审批宽限与远期定时任务策略）。
func (a Activity) BusyWorkReason() (bool, string) {
	switch {
	case !a.Known:
		return true, "activity_unknown"
	case a.ActiveRuns > 0:
		return true, "active_run"
	case a.QueuedRuns > 0:
		return true, "queued_run"
	case a.BackgroundTasks > 0:
		return true, "background_task"
	case a.OutstandingEffects > 0:
		return true, "outstanding_effect"
	case a.ActiveWorkflows > 0:
		return true, "active_workflow"
	case a.ActiveScheduledTasks > 0:
		return true, "active_scheduled_task"
	case a.TerminalProcesses > 0:
		return true, "terminal_process"
	case a.IDEConnections > 0:
		return true, "ide_connection"
	}
	return false, ""
}

// 须与 t3code contracts ORCHESTRATION_PROTOCOL_HEADER / _VERSION_TEXT 一致。
const (
	orchestrationProtocolHeader  = "x-t3-orchestration-protocol"
	orchestrationProtocolVersion = "2"
)

type t3ActivityPayload struct {
	Version                 int        `json:"version"`
	Known                   bool       `json:"known"`
	ActiveRuns              int        `json:"activeRuns"`
	QueuedRuns              int        `json:"queuedRuns"`
	BackgroundTasks         int        `json:"backgroundTasks"`
	OutstandingEffects      int        `json:"outstandingEffects"`
	ActiveWorkflows         int        `json:"activeWorkflows"`
	ActiveScheduledTasks    int        `json:"activeScheduledTasks"`
	TerminalSubprocesses    int        `json:"terminalSubprocesses"`
	PendingApprovalSince    *time.Time `json:"pendingApprovalSince"`
	LatestPendingApprovalAt *time.Time `json:"latestPendingApprovalAt"`
	NextScheduledRunAt      *time.Time `json:"nextScheduledRunAt"`
	LastWorkEndedAt         *time.Time `json:"lastWorkEndedAt"`
	Reasons                 []string   `json:"reasons"`
}

func (p t3ActivityPayload) toActivity() Activity {
	out := Activity{
		Known:                p.Known,
		Coverage:             2,
		ActiveRuns:           p.ActiveRuns,
		QueuedRuns:           p.QueuedRuns,
		BackgroundTasks:      p.BackgroundTasks,
		OutstandingEffects:   p.OutstandingEffects,
		ActiveWorkflows:      p.ActiveWorkflows,
		ActiveScheduledTasks: p.ActiveScheduledTasks,
		TerminalProcesses:    p.TerminalSubprocesses,
		Reasons:              p.Reasons,
	}
	if p.PendingApprovalSince != nil {
		t := p.PendingApprovalSince.UTC()
		out.PendingApprovalSince = &t
	}
	if p.LatestPendingApprovalAt != nil {
		t := p.LatestPendingApprovalAt.UTC()
		out.LatestPendingApprovalAt = &t
	}
	if p.NextScheduledRunAt != nil {
		t := p.NextScheduledRunAt.UTC()
		out.NextScheduledRunAt = &t
	}
	if p.LastWorkEndedAt != nil {
		t := p.LastWorkEndedAt.UTC()
		out.LastWorkEndedAt = &t
	}
	return out
}

type shellSnapshot struct {
	Threads []struct {
		ActiveRunID            *string `json:"activeRunId"`
		Status                 string  `json:"status"`
		ActivityRunStatus      *string `json:"activityRunStatus"`
		BlockedOnThreadWait    bool    `json:"blockedOnThreadWait"`
		RunningSubagentCount   int     `json:"runningSubagentCount"`
		PendingBackgroundTasks []struct {
			TaskID          string `json:"taskId"`
			NeedsUserAction bool   `json:"needsUserAction"`
		} `json:"pendingBackgroundTasks"`
		PendingRuntimeRequest *struct {
			CreatedAt time.Time `json:"createdAt"`
		} `json:"pendingRuntimeRequest"`
		LatestRunCompletedAt *time.Time `json:"latestRunCompletedAt"`
	} `json:"threads"`
}

type activityReader struct {
	init            InitClient
	runtimeAddr     string
	procRoot        string
	agentUID        int
	cpuSampleWindow time.Duration
	client          *http.Client

	mu                   sync.Mutex
	token                string
	wasLocalBusy         bool
	lastLocalWorkEndedAt time.Time
}

var interactiveShells = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true,
	"ksh": true, "mksh": true, "tcsh": true, "csh": true, "nu": true,
	"login": true, "tmux": true, "screen": true,
}

var supervisedDaemonRoots = map[string]bool{
	"t3": true, "code-server": true, "og-init": true, "runtime-agent": true,
}

var ignoredDetachedHelpers = map[string]bool{
	"dbus-daemon": true, "ssh-agent": true, "gpg-agent": true,
	"chrome_crashpad": true, "crashpad_handle": true, "tini": true,
}

func (r *activityReader) read(ctx context.Context) Activity {
	out, err := r.t3Activity(ctx)
	if errors.Is(err, errActivityEndpointUnsupported) {
		out, err = r.orchestrationShell(ctx)
		if err == nil {
			out.Known = true
			out.Coverage = 1
		}
		if r.init != nil {
			resp, serr := r.init.Do(ctx, oginit.Request{Op: oginit.OpNextScheduledRun})
			switch {
			case serr != nil:
				out.Known = false
			case resp == nil:
				out.Known = false
			case resp.OK:
				out.NextScheduledRunAt = resp.NextScheduledRun
			case !strings.HasPrefix(resp.Error, "unknown"):
				// 读取定时任务表失败时 fail-closed，防丢弃下次唤醒时间。
				out.Known = false
			}
		}
	} else if err != nil {
		out = Activity{Known: false}
	}
	r.mergeLocalProcesses(ctx, &out)
	return out
}

func (r *activityReader) mergeLocalProcesses(ctx context.Context, out *Activity) {
	terminalProcesses, procErr := r.terminalProcesses(ctx)
	if terminalProcesses > out.TerminalProcesses {
		out.TerminalProcesses = terminalProcesses
	}
	if procErr != nil {
		out.Known = false
	}
}

func (r *activityReader) recordLocalWork(out *Activity) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if out.TerminalProcesses > 0 || out.IDEConnections > 0 {
		r.wasLocalBusy = true
	} else if out.Known && r.wasLocalBusy {
		r.wasLocalBusy = false
		r.lastLocalWorkEndedAt = time.Now().UTC()
	}
	if !r.lastLocalWorkEndedAt.IsZero() && (out.LastWorkEndedAt == nil || r.lastLocalWorkEndedAt.After(*out.LastWorkEndedAt)) {
		t := r.lastLocalWorkEndedAt
		out.LastWorkEndedAt = &t
	}
}

func (r *activityReader) noteLocalWorkEnded(at time.Time) {
	if at.IsZero() {
		return
	}
	at = at.UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	if at.After(r.lastLocalWorkEndedAt) {
		r.lastLocalWorkEndedAt = at
	}
}

func (r *activityReader) t3Activity(ctx context.Context) (Activity, error) {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := r.readerToken(ctx, attempt > 0)
		if err != nil {
			return Activity{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+r.runtimeAddr+runtimeActivityPath, nil)
		if err != nil {
			return Activity{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := r.client.Do(req)
		if err != nil {
			return Activity{}, fmt.Errorf("read runtime activity: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
		isJSON := strings.HasPrefix(ct, "application/json")
		if resp.StatusCode == http.StatusNotFound ||
			resp.StatusCode == http.StatusMethodNotAllowed ||
			resp.StatusCode == http.StatusNotImplemented ||
			(resp.StatusCode == http.StatusOK && strings.HasPrefix(ct, "text/html")) ||
			(resp.StatusCode == http.StatusServiceUnavailable && !isJSON) {
			return Activity{}, errActivityEndpointUnsupported
		}
		if readErr != nil || resp.StatusCode != http.StatusOK {
			return Activity{}, fmt.Errorf("read runtime activity: HTTP %d", resp.StatusCode)
		}
		var payload t3ActivityPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			if !isJSON {
				return Activity{}, errActivityEndpointUnsupported
			}
			return Activity{}, fmt.Errorf("decode runtime activity: %w", err)
		}
		if payload.Version < 1 {
			return Activity{}, errActivityEndpointUnsupported
		}
		return payload.toActivity(), nil
	}
	return Activity{}, errors.New("read runtime activity: unauthorized")
}

func (r *activityReader) orchestrationShell(ctx context.Context) (Activity, error) {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := r.readerToken(ctx, attempt > 0)
		if err != nil {
			return Activity{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+r.runtimeAddr+"/api/orchestration/shell", nil)
		if err != nil {
			return Activity{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(orchestrationProtocolHeader, orchestrationProtocolVersion)
		resp, err := r.client.Do(req)
		if err != nil {
			return Activity{}, fmt.Errorf("read orchestration state: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue // 会话被吊销或过期，重新签发一次
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			return Activity{}, fmt.Errorf("read orchestration state: HTTP %d", resp.StatusCode)
		}
		var snap shellSnapshot
		if err := json.Unmarshal(body, &snap); err != nil {
			return Activity{}, fmt.Errorf("decode orchestration state: %w", err)
		}
		var out Activity
		for _, t := range snap.Threads {
			activeRun := t.ActiveRunID != nil && *t.ActiveRunID != ""
			if !activeRun {
				switch t.Status {
				case "preparing", "starting", "running":
					activeRun = true
				case "waiting":
					if t.PendingRuntimeRequest == nil {
						activeRun = true
					}
				}
			}
			if !activeRun && t.ActivityRunStatus != nil {
				switch *t.ActivityRunStatus {
				case "preparing", "starting", "running":
					activeRun = true
				case "waiting":
					if t.PendingRuntimeRequest == nil {
						activeRun = true
					}
				}
			}
			if !activeRun && t.BlockedOnThreadWait {
				activeRun = true
			}
			if activeRun {
				out.ActiveRuns++
			}
			if t.Status == "queued" {
				out.QueuedRuns++
			}
			bgCount := 0
			for _, task := range t.PendingBackgroundTasks {
				if !task.NeedsUserAction {
					bgCount++
				}
			}
			if t.RunningSubagentCount > bgCount {
				bgCount = t.RunningSubagentCount
			}
			out.BackgroundTasks += bgCount
			if p := t.PendingRuntimeRequest; p != nil {
				at := p.CreatedAt.UTC()
				if out.PendingApprovalSince == nil || at.Before(*out.PendingApprovalSince) {
					c := at
					out.PendingApprovalSince = &c
				}
				if out.LatestPendingApprovalAt == nil || at.After(*out.LatestPendingApprovalAt) {
					c := at
					out.LatestPendingApprovalAt = &c
				}
			}
			if t.LatestRunCompletedAt != nil {
				at := t.LatestRunCompletedAt.UTC()
				if out.LastWorkEndedAt == nil || at.After(*out.LastWorkEndedAt) {
					c := at
					out.LastWorkEndedAt = &c
				}
			}
		}
		return out, nil
	}
	return Activity{}, errors.New("read orchestration state: unauthorized")
}

func (r *activityReader) readerToken(ctx context.Context, renew bool) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.token != "" && !renew {
		return r.token, nil
	}
	resp, err := r.init.Do(ctx, oginit.Request{Op: oginit.OpIssueReaderSession})
	if err != nil {
		return "", fmt.Errorf("issue reader session: %w", err)
	}
	if !resp.OK || resp.Token == "" {
		return "", fmt.Errorf("issue reader session: %s", resp.Error)
	}
	r.token = resp.Token
	return r.token, nil
}

type procInfo struct {
	pid      int
	dir      string
	comm     string
	state    byte
	ppid     int
	pgrp     int
	session  int
	ttyNr    int
	tpgid    int
	cpuTicks uint64
	uid      int
}

func (r *activityReader) terminalProcesses(ctx context.Context) (int, error) {
	entries, err := os.ReadDir(r.procRoot)
	if err != nil {
		return 0, fmt.Errorf("read proc: %w", err)
	}
	allProcs := make(map[int]procInfo, len(entries))
	children := make(map[int][]int, len(entries))
	numeric, uidReadable, statAttempts, statReadable := 0, 0, 0, 0
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		numeric++
		dir := filepath.Join(r.procRoot, e.Name())
		uid := -1
		if r.agentUID > 0 {
			uid = procUID(dir)
			if uid >= 0 {
				uidReadable++
			}
		}
		info, ok := procStat(dir, pid)
		if !ok {
			if r.agentUID <= 0 || uid == r.agentUID {
				statAttempts++
			}
			continue
		}
		info.uid = uid
		allProcs[pid] = info
		children[info.ppid] = append(children[info.ppid], pid)
		if r.agentUID <= 0 || uid == r.agentUID {
			statAttempts++
			statReadable++
		}
	}
	if numeric > 0 && r.agentUID > 0 && uidReadable == 0 {
		return 0, errors.New("read proc: no process status was readable")
	}
	if statAttempts > 0 && statReadable == 0 {
		return 0, errors.New("read proc: no matching process stat was readable")
	}

	// 标记平台托管进程树（t3、code-server、og-init、runtime-agent 及其子孙），防把空闲 LSP/MCP/Provider 误判为独立后台任务。
	supervised := markSupervisedSubtree(allProcs, children)

	n := 0
	var detachedCandidates []procInfo
	for _, p := range allProcs {
		if r.agentUID > 0 && p.uid != r.agentUID {
			continue
		}
		if p.state == 'Z' || p.state == 'X' || p.state == 'x' {
			continue
		}
		if p.ttyNr != 0 {
			if !interactiveShells[p.comm] {
				// 伪终端上的任意非交互 shell 进程（无论前台还是 `cmd &` 后台作业）均视为运行中任务。
				n++
				continue
			}
			// 伪终端上的 shell 若正在执行脚本/命令（如 `bash build.sh` / `sh -c ...`），视为运行中任务。
			if isShellRunningScript(p.dir) {
				n++
				continue
			}
			// 嵌套子 shell（父进程同为该终端的 shell）且本身处于前台或仍有活跃子进程，视为运行中任务。
			if parent, ok := allProcs[p.ppid]; ok && parent.ttyNr == p.ttyNr && interactiveShells[parent.comm] {
				if (p.tpgid > 0 && p.pgrp == p.tpgid && p.pgrp != parent.pgrp) || hasLiveChild(p.pid, allProcs, children) {
					n++
				}
			}
			continue
		}
		// 非 PTY 孤儿/脱离终端进程（如 `nohup cmd &`）：仅检查不在托管守护进程树下的 agent 进程。
		if supervised[p.pid] || interactiveShells[p.comm] || ignoredDetachedHelpers[p.comm] {
			continue
		}
		if p.state == 'R' || p.state == 'D' {
			n++
			continue
		}
		if r.cpuSampleWindow > 0 {
			detachedCandidates = append(detachedCandidates, p)
		}
	}

	if len(detachedCandidates) > 0 && r.cpuSampleWindow > 0 {
		timer := time.NewTimer(r.cpuSampleWindow)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
			for _, cand := range detachedCandidates {
				after, ok := procStat(cand.dir, cand.pid)
				if !ok || after.state == 'Z' || after.state == 'X' || after.state == 'x' {
					continue
				}
				if after.state == 'R' || after.state == 'D' || after.cpuTicks > cand.cpuTicks {
					n++
				}
			}
		}
	}
	return n, nil
}

func markSupervisedSubtree(allProcs map[int]procInfo, children map[int][]int) map[int]bool {
	marked := make(map[int]bool)
	var stack []int
	for pid, p := range allProcs {
		if pid == 1 {
			// PID 1（og-init / tini）自身是托管进程，但绝不能递归标记其后代：
			// 脱离终端的用户后台进程（nohup cmd &）在父 shell 退出后会被 PID 1 收养。
			marked[pid] = true
			continue
		}
		if isSupervisedDaemonRoot(p) {
			marked[pid] = true
			stack = append(stack, pid)
		}
	}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, child := range children[cur] {
			if !marked[child] {
				marked[child] = true
				stack = append(stack, child)
			}
		}
	}
	return marked
}

func isSupervisedDaemonRoot(p procInfo) bool {
	if supervisedDaemonRoots[p.comm] {
		return true
	}
	if p.comm != "node" && p.comm != "bun" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(p.dir, "cmdline")) //nolint:gosec // /proc 下的固定文件
	if err != nil || len(raw) == 0 {
		return false
	}
	cmdline := strings.ToLower(string(raw))
	return strings.Contains(cmdline, "code-server") ||
		strings.Contains(cmdline, "/t3code/") ||
		strings.Contains(cmdline, "/opt/t3/") ||
		strings.Contains(cmdline, "apps/server/dist")
}

func hasLiveChild(pid int, allProcs map[int]procInfo, children map[int][]int) bool {
	for _, cid := range children[pid] {
		if child, ok := allProcs[cid]; ok && child.state != 'Z' && child.state != 'X' && child.state != 'x' {
			return true
		}
	}
	return false
}

// isShellRunningScript 判断 shell 进程是否携带 `-c` 或脚本路径参数运行（如 `bash build.sh`），
// 交互式登录 shell（如 `bash`、`-bash`、`bash -l`、`zsh -o nopromptsp`、`bash --rcfile ...`）返回 false。
func isShellRunningScript(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "cmdline")) //nolint:gosec // /proc 下的固定文件
	if err != nil || len(raw) == 0 {
		return false
	}
	parts := bytes.Split(bytes.TrimRight(raw, "\x00"), []byte{0})
	if len(parts) <= 1 {
		return false
	}
	for i := 1; i < len(parts); i++ {
		arg := string(parts[i])
		if arg == "" {
			continue
		}
		if arg == "--" {
			return i+1 < len(parts) && len(parts[i+1]) > 0
		}
		if arg == "-o" || arg == "+o" || arg == "-O" || arg == "+O" || arg == "--rcfile" || arg == "--init-file" {
			// 带值的 shell 选项（如 T3 启动终端使用的 `zsh -o nopromptsp`），跳过选项值。
			i++
			continue
		}
		if strings.HasPrefix(arg, "--") {
			continue
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if strings.ContainsRune(arg[1:], 'c') {
				return true
			}
			continue
		}
		if strings.HasPrefix(arg, "+") && len(arg) > 1 {
			continue
		}
		return true
	}
	return false
}

func procStat(dir string, pid int) (procInfo, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "stat")) //nolint:gosec // /proc 下的固定文件
	if err != nil {
		return procInfo{}, false
	}
	s := string(raw)
	open, closing := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || closing < open {
		return procInfo{}, false
	}
	comm := s[open+1 : closing]
	// comm 之后的字段：0:state 1:ppid 2:pgrp 3:session 4:tty_nr 5:tpgid … 11:utime 12:stime
	f := strings.Fields(s[closing+1:])
	if len(f) < 6 {
		return procInfo{}, false
	}
	var state byte
	if len(f[0]) > 0 {
		state = f[0][0]
	}
	ppid, _ := strconv.Atoi(f[1])
	pgrp, _ := strconv.Atoi(f[2])
	session, _ := strconv.Atoi(f[3])
	ttyNr, _ := strconv.Atoi(f[4])
	tpgid, _ := strconv.Atoi(f[5])
	var cpuTicks uint64
	if len(f) >= 13 {
		u, _ := strconv.ParseUint(f[11], 10, 64)
		st, _ := strconv.ParseUint(f[12], 10, 64)
		cpuTicks = u + st
	}
	return procInfo{
		pid:      pid,
		dir:      dir,
		comm:     comm,
		state:    state,
		ppid:     ppid,
		pgrp:     pgrp,
		session:  session,
		ttyNr:    ttyNr,
		tpgid:    tpgid,
		cpuTicks: cpuTicks,
	}, true
}

func procUID(dir string) int {
	f, err := os.Open(filepath.Join(dir, "status")) //nolint:gosec // /proc 下的固定文件
	if err != nil {
		return -1
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "Uid:"); ok {
			if fields := strings.Fields(rest); len(fields) > 0 {
				uid, err := strconv.Atoi(fields[0])
				if err == nil {
					return uid
				}
			}
		}
	}
	return -1
}
