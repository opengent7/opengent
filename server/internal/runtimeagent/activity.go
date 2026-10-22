package runtimeagent

import (
	"bufio"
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

// Activity 是实例内的活跃度（需求文档 §5.3.1 条件 2、3、4），由控制面在判定空闲前查询。
type Activity struct {
	// Known 为 false 表示无法读取 T3 编排状态或 /proc 活跃进程；控制面按"活跃"处理，避免误休眠。
	Known bool `json:"known"`
	// ActiveRuns 是进行中的 Agent 回合数（含准备、等待中的回合）。
	ActiveRuns int `json:"active_runs"`
	// PendingApprovalSince 是最早一个待用户处理的权限确认的创建时间；没有时为空。
	PendingApprovalSince *time.Time `json:"pending_approval_since,omitempty"`
	// TerminalProcesses 是终端中运行的前台进程数（不含交互式 shell 本身）。
	TerminalProcesses int `json:"terminal_processes"`
	// IDEConnections 是经转发端口（端口预览）连到实例内 code-server 的连接数（M6 C17）；旧版 Runtime Agent 不报告。
	IDEConnections int `json:"ide_connections,omitempty"`
	// NextScheduledRunAt 是 T3 定时任务的最早下次运行时间（M6 J）；没有或读取失败时为空，不影响 Known。
	NextScheduledRunAt *time.Time `json:"next_scheduled_run_at,omitempty"`
}

// orchestrationProtocolHeader 与版本来自 T3 的 contracts（ORCHESTRATION_PROTOCOL_HEADER / _VERSION_TEXT）。
const (
	orchestrationProtocolHeader  = "x-t3-orchestration-protocol"
	orchestrationProtocolVersion = "2"
)

// shellSnapshot 是 T3 `GET /api/orchestration/shell` 响应中判定活跃度所需的字段。
type shellSnapshot struct {
	Threads []struct {
		ActiveRunID           *string `json:"activeRunId"`
		PendingRuntimeRequest *struct {
			CreatedAt time.Time `json:"createdAt"`
		} `json:"pendingRuntimeRequest"`
	} `json:"threads"`
}

// activityReader 读取 T3 编排状态与终端前台进程。读取编排状态使用只读会话（og-init 签发，失效时重新签发）。
type activityReader struct {
	init        InitClient
	runtimeAddr string
	procRoot    string
	agentUID    int
	client      *http.Client

	mu    sync.Mutex
	token string
}

// interactiveShells 是终端中视为"空闲"的前台进程：只有提示符的交互式 shell。
var interactiveShells = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true, "login": true, "tmux": true, "screen": true,
}

func (r *activityReader) read(ctx context.Context) Activity {
	out := Activity{}
	runs, pending, err := r.orchestration(ctx)
	if err == nil {
		out.Known, out.ActiveRuns, out.PendingApprovalSince = true, runs, pending
	}
	terminalProcesses, procErr := r.terminalProcesses()
	out.TerminalProcesses = terminalProcesses
	if procErr != nil {
		out.Known = false
	}
	// 定时任务由 T3 自己执行；平台只需要知道下一次时间，以便到期前唤醒休眠的实例。旧版 og-init 不认识该操作时忽略。
	if resp, err := r.init.Do(ctx, oginit.Request{Op: oginit.OpNextScheduledRun}); err == nil && resp.OK {
		out.NextScheduledRunAt = resp.NextScheduledRun
	}
	return out
}

func (r *activityReader) orchestration(ctx context.Context) (int, *time.Time, error) {
	for attempt := 0; attempt < 2; attempt++ {
		token, err := r.readerToken(ctx, attempt > 0)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+r.runtimeAddr+"/api/orchestration/shell", nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(orchestrationProtocolHeader, orchestrationProtocolVersion)
		resp, err := r.client.Do(req)
		if err != nil {
			return 0, nil, fmt.Errorf("read orchestration state: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue // 会话被吊销或过期，重新签发一次
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			return 0, nil, fmt.Errorf("read orchestration state: HTTP %d", resp.StatusCode)
		}
		var snap shellSnapshot
		if err := json.Unmarshal(body, &snap); err != nil {
			return 0, nil, fmt.Errorf("decode orchestration state: %w", err)
		}
		runs := 0
		var pending *time.Time
		for _, t := range snap.Threads {
			if t.ActiveRunID != nil && *t.ActiveRunID != "" {
				runs++
			}
			if p := t.PendingRuntimeRequest; p != nil && (pending == nil || p.CreatedAt.Before(*pending)) {
				at := p.CreatedAt.UTC()
				pending = &at
			}
		}
		return runs, pending, nil
	}
	return 0, nil, errors.New("read orchestration state: unauthorized")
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

// terminalProcesses 统计 agent 用户在伪终端上的前台进程（不含交互式 shell）：终端中正在运行的命令
// （编译、测试、服务进程）使实例保持活跃（需求文档 §5.3.1 条件 4）。
func (r *activityReader) terminalProcesses() (int, error) {
	entries, err := os.ReadDir(r.procRoot)
	if err != nil {
		return 0, fmt.Errorf("read proc: %w", err)
	}
	n, numeric, uidReadable, statAttempts, statReadable := 0, 0, 0, 0, 0
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil || !e.IsDir() {
			continue
		}
		numeric++
		dir := filepath.Join(r.procRoot, e.Name())
		if r.agentUID > 0 {
			uid := procUID(dir)
			if uid < 0 {
				continue
			}
			uidReadable++
			if uid != r.agentUID {
				continue
			}
		}
		statAttempts++
		comm, ttyNr, pgrp, tpgid, ok := procStat(dir)
		if !ok {
			continue
		}
		statReadable++
		if ttyNr == 0 || tpgid <= 0 || pgrp != tpgid || interactiveShells[comm] {
			continue
		}
		n++
	}
	if numeric > 0 && r.agentUID > 0 && uidReadable == 0 {
		return 0, errors.New("read proc: no process status was readable")
	}
	if statAttempts > 0 && statReadable == 0 {
		return 0, errors.New("read proc: no matching process stat was readable")
	}
	return n, nil
}

// procStat 解析 /proc/<pid>/stat：comm、tty_nr、pgrp 与 tpgid（前台进程组）。
func procStat(dir string) (comm string, ttyNr, pgrp, tpgid int, ok bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "stat")) //nolint:gosec // /proc 下的固定文件
	if err != nil {
		return "", 0, 0, 0, false
	}
	s := string(raw)
	open, closing := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || closing < open {
		return "", 0, 0, 0, false
	}
	comm = s[open+1 : closing]
	// comm 之后的字段：state ppid pgrp session tty_nr tpgid …
	f := strings.Fields(s[closing+1:])
	if len(f) < 6 {
		return "", 0, 0, 0, false
	}
	pgrp, _ = strconv.Atoi(f[2])
	ttyNr, _ = strconv.Atoi(f[4])
	tpgid, _ = strconv.Atoi(f[5])
	return comm, ttyNr, pgrp, tpgid, true
}

// procUID 返回进程的真实 uid；读取失败时返回 -1。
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
