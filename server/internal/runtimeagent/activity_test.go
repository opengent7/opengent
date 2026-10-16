package runtimeagent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeT3 模拟 T3 的 /api/orchestration/shell：校验只读会话与协议头；第一个令牌被视为已吊销。
func fakeT3(t *testing.T, snapshot string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/orchestration/shell" || r.Header.Get(orchestrationProtocolHeader) != orchestrationProtocolVersion {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer reader-2" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, snapshot)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestActivityFromOrchestrationState(t *testing.T) {
	snapshot := `{"schemaVersion":1,"snapshotSequence":4,"projects":[],"archivedThreads":[],"threads":[
		{"id":"t1","activeRunId":"run-1","pendingRuntimeRequest":null},
		{"id":"t2","activeRunId":null,"pendingRuntimeRequest":{"id":"rq","kind":"approval","createdAt":"2026-10-12T08:05:00Z"}},
		{"id":"t3","activeRunId":null,"pendingRuntimeRequest":{"id":"rq2","kind":"approval","createdAt":"2026-10-12T08:01:00Z"}},
		{"id":"t4","activeRunId":null,"pendingRuntimeRequest":null}]}`
	srv, calls := fakeT3(t, snapshot)
	init := &fakeInit{}
	r := &activityReader{init: init, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	a := r.read(context.Background())
	want := time.Date(2026, 10, 12, 8, 1, 0, 0, time.UTC)
	if !a.Known || a.ActiveRuns != 1 || a.PendingApprovalSince == nil || !a.PendingApprovalSince.Equal(want) {
		t.Fatalf("activity: %+v", a)
	}
	// 第一个令牌被拒绝后重新签发一次；之后复用令牌。
	if init.tokens != 2 || calls.Load() != 2 {
		t.Fatalf("token renewal: tokens %d, calls %d", init.tokens, calls.Load())
	}
	r.read(context.Background())
	if init.tokens != 2 {
		t.Fatalf("the reader token must be reused: %d", init.tokens)
	}
}

func TestActivityUnknownWhenRuntimeUnreadable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	r := &activityReader{init: &fakeInit{}, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"), procRoot: t.TempDir(), client: srv.Client()}
	if a := r.read(context.Background()); a.Known {
		t.Fatalf("unreadable runtime must be unknown: %+v", a)
	}
}

// writeProc 写入一个假的 /proc/<pid>：stat 与 status。
func writeProc(t *testing.T, root string, pid, comm string, uid, pgrp, tty, tpgid int) {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	stat := pid + " (" + comm + ") S 1 " + itoa(pgrp) + " 1 " + itoa(tty) + " " + itoa(tpgid) + " 4194304 0 0 0"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
		t.Fatal(err)
	}
	status := "Name:\t" + comm + "\nUid:\t" + itoa(uid) + "\t" + itoa(uid) + "\t" + itoa(uid) + "\t" + itoa(uid) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o600); err != nil {
		t.Fatal(err)
	}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func TestTerminalForegroundProcesses(t *testing.T) {
	root := t.TempDir()
	const pts = 34816                                                       // /dev/pts/0
	writeProc(t, root, "100", "bash", 10001, 100, pts, 100)                 // 空闲的交互式 shell：不计
	writeProc(t, root, "200", "bash", 10001, 200, pts+1, 210)               // 前台不是它
	writeProc(t, root, "210", "npm test", 10001, 210, pts+1, 210)           // 前台命令：计入
	writeProc(t, root, "211", "node", 10001, 210, pts+1, 210)               // 同一前台进程组：计入
	writeProc(t, root, "300", "sleep", 10001, 300, pts+2, 310)              // 后台作业：不计
	writeProc(t, root, "400", "t3", 10001, 400, 0, -1)                      // 没有终端：不计
	writeProc(t, root, "500", "make", 0, 500, pts+3, 500)                   // 其他用户：不计
	writeProc(t, root, "600", "python (x) y", 10001, 600, pts+4, 600)       // comm 含括号
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o750); err != nil { // 非数字目录忽略
		t.Fatal(err)
	}
	r := &activityReader{procRoot: root, agentUID: 10001}
	if n, err := r.terminalProcesses(); err != nil || n != 3 {
		t.Fatalf("terminal processes: %d", n)
	}
	r.agentUID = -1
	if n, err := r.terminalProcesses(); err != nil || n != 4 {
		t.Fatalf("without uid filter: %d", n)
	}
}

func TestActivityUnknownWhenProcUnreadable(t *testing.T) {
	srv, _ := fakeT3(t, `{"threads":[]}`)
	r := &activityReader{
		init: &fakeInit{}, runtimeAddr: strings.TrimPrefix(srv.URL, "http://"),
		procRoot: filepath.Join(t.TempDir(), "missing"), client: srv.Client(),
	}
	if a := r.read(context.Background()); a.Known {
		t.Fatalf("unreadable proc must keep the instance active: %+v", a)
	}

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "100"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.procRoot = root
	if a := r.read(context.Background()); a.Known {
		t.Fatalf("systematically unreadable process files must keep the instance active: %+v", a)
	}
}

func TestActivityEndpointIsPlatformOnly(t *testing.T) {
	h := start(t)
	pc, nc := h.platformCert(t), h.nodeCert(t)
	resp, err := h.http(&pc).Get("https://" + h.ctl + "/v1/activity")
	if err != nil {
		t.Fatal(err)
	}
	var a Activity
	_ = json.NewDecoder(resp.Body).Decode(&a)
	_ = resp.Body.Close()
	// 测试中的 T3 替身不是 HTTP 服务，编排状态读不到：返回 known=false，由控制面按活跃处理。
	if resp.StatusCode != http.StatusOK || a.Known {
		t.Fatalf("activity: %d %+v", resp.StatusCode, a)
	}
	resp, err = h.http(&nc).Get("https://" + h.ctl + "/v1/activity")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("node certificate must be rejected: %d", resp.StatusCode)
	}
}
