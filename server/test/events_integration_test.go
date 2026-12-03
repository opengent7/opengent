//go:build integration

// 实例事件流（M1b 任务 K2）：状态变化在 1 秒内推送；可见范围与实例列表一致；跨租户不可见；按 Last-Event-ID 续传。
package test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type sseEvent struct {
	id, typ string
	data    map[string]any
}

// openStream 以真实 HTTP 连接打开事件流，事件写入返回的通道。
func openStream(t *testing.T, srv *httptest.Server, token, tenant, query, lastID string) (<-chan sseEvent, int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events/stream"+query, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-OpenGent-Tenant", tenant)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, resp.StatusCode
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	out := make(chan sseEvent, 256)
	go func() {
		defer func() { _ = resp.Body.Close() }()
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		var cur sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if cur.typ != "" {
					out <- cur
				}
				cur = sseEvent{}
			case strings.HasPrefix(line, "id: "):
				cur.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				cur.typ = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &cur.data)
			}
		}
	}()
	return out, http.StatusOK
}

// nextEvent 等待满足条件的事件。
func nextEvent(t *testing.T, ch <-chan sseEvent, within time.Duration, match func(sseEvent) bool) sseEvent {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case e, ok := <-ch:
			if !ok {
				t.Fatal("event stream closed")
			}
			if match(e) {
				return e
			}
		case <-deadline:
			t.Fatalf("no matching event within %s", within)
		}
	}
}

// noEvent 断言一段时间内没有满足条件的事件。
func noEvent(t *testing.T, ch <-chan sseEvent, within time.Duration, match func(sseEvent) bool) {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case e, ok := <-ch:
			if !ok {
				return
			}
			if match(e) {
				t.Fatalf("unexpected event: %+v", e)
			}
		case <-deadline:
			return
		}
	}
}

func TestEventStream(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)
	srv := httptest.NewServer(c.h)
	t.Cleanup(srv.Close)

	mine, _ := openStream(t, srv, w.memberA, w.slugA, "", "")
	adminMine, _ := openStream(t, srv, w.adminA, w.slugA, "", "")
	adminAll, _ := openStream(t, srv, w.adminA, w.slugA, "?scope=tenant", "")
	other, _ := openStream(t, srv, w.memberB, w.slugB, "?scope=tenant", "")

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "evt", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	forInstance := func(state string) func(sseEvent) bool {
		return func(e sseEvent) bool {
			return e.typ == "instance.updated" && e.data["id"] == id && (state == "" || e.data["state"] == state)
		}
	}

	// 1 秒内推送创建事件；随后推送到 running 与操作完成。
	nextEvent(t, mine, time.Second, forInstance("pending"))
	nextEvent(t, mine, 30*time.Second, forInstance("running"))
	nextEvent(t, adminAll, 30*time.Second, forInstance("running"))
	noEvent(t, adminMine, 500*time.Millisecond, forInstance(""))
	noEvent(t, other, 500*time.Millisecond, func(e sseEvent) bool { return e.data["id"] == id || e.data["instance_id"] == id })

	// 另一客户端目录用对象展开合并（{...previous, ...event.data}）：设置再取消保持唤醒时，instance.updated 必须发送显式 JSON null 以清除旧的 keep_awake_until。
	clientDirectory := map[string]any{}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":keep-awake", map[string]any{"hours": 2}, bearer(w.memberA), h), http.StatusAccepted, "")
	keepSet := nextEvent(t, mine, 2*time.Second, func(e sseEvent) bool {
		return e.typ == "instance.updated" && e.data["id"] == id && e.data["keep_awake_until"] != nil
	})
	for k, v := range keepSet.data {
		clientDirectory[k] = v
	}
	if s, ok := clientDirectory["keep_awake_until"].(string); !ok || s == "" {
		t.Fatalf("expected non-empty keep_awake_until after :keep-awake hours=2, got %#v", clientDirectory["keep_awake_until"])
	}
	expect(t, c.do(http.MethodPost, "/instances/"+id+":keep-awake", map[string]any{"hours": 0}, bearer(w.memberA), h), http.StatusAccepted, "")
	keepCleared := nextEvent(t, mine, 2*time.Second, func(e sseEvent) bool {
		if e.typ != "instance.updated" || e.data["id"] != id {
			return false
		}
		v, exists := e.data["keep_awake_until"]
		return exists && v == nil
	})
	for k, v := range keepCleared.data {
		clientDirectory[k] = v
	}
	if clientDirectory["keep_awake_until"] != nil {
		t.Fatalf("object-spread merge must clear keep_awake_until to nil, got %#v", clientDirectory["keep_awake_until"])
	}

	// 续传：记下位置后断开，期间停止实例；带 Last-Event-ID 重连后补发。
	r = c.do(http.MethodPost, "/instances/"+id+":stop", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	stopOp := opOf(r)["id"].(string)
	stopping := nextEvent(t, mine, time.Second, forInstance("stopping"))
	lp.waitState(t, id, "stopped")
	resumed, _ := openStream(t, srv, w.memberA, w.slugA, "", stopping.id)
	var sawOp, sawStopped bool
	nextEvent(t, resumed, 2*time.Second, func(e sseEvent) bool {
		sawOp = sawOp || (e.typ == "operation.updated" && e.data["id"] == stopOp && e.data["status"] == "succeeded")
		sawStopped = sawStopped || forInstance("stopped")(e)
		return sawOp && sawStopped
	})

	// 续传位置不在保留期内：resync。
	gone, _ := openStream(t, srv, w.memberA, w.slugA, "?last_event_id=999999999999", "")
	nextEvent(t, gone, 2*time.Second, func(e sseEvent) bool { return e.typ == "resync" })

	// 参数错误 400；不是租户成员 404。
	if _, code := openStream(t, srv, w.memberA, w.slugA, "?last_event_id=abc", ""); code != http.StatusBadRequest {
		t.Fatalf("invalid last_event_id: %d", code)
	}
	if _, code := openStream(t, srv, w.memberB, w.slugA, "", ""); code != http.StatusNotFound {
		t.Fatalf("cross-tenant stream: %d", code)
	}

	// 已建立的流必须重新校验项目角色：项目管理员降级后，不再收到他人实例事件。
	projectAdmin, _ := openStream(t, srv, w.memberA, w.slugA, "?scope=tenant", "")
	memberID := mustUserID(t, c, w.memberA)
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p2+"/members/"+memberID,
		map[string]any{"role": "project_member"}, bearer(w.adminA), h), http.StatusNoContent, "")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "revoked-project", "project_id": w.p2}, bearer(w.adminA), h)
	expect(t, r, http.StatusAccepted, "")
	revokedProjectID := instOf(r)["id"].(string)
	noEvent(t, projectAdmin, time.Second, func(e sseEvent) bool {
		return e.data["id"] == revokedProjectID || e.data["instance_id"] == revokedProjectID
	})

	// 已建立的租户级流也不能保留旧的 tenant_admin 权限。
	tenantAdmin, _ := openStream(t, srv, w.adminA, w.slugA, "?scope=tenant", "")
	adminID := mustUserID(t, c, w.adminA)
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA+"/members/"+memberID,
		map[string]any{"role": "tenant_admin"}, bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA+"/members/"+adminID,
		map[string]any{"role": "member"}, bearer(w.memberA)), http.StatusOK, "")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "revoked-tenant", "project_id": w.p3}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	revokedTenantID := instOf(r)["id"].(string)
	noEvent(t, tenantAdmin, time.Second, func(e sseEvent) bool {
		return e.data["id"] == revokedTenantID || e.data["instance_id"] == revokedTenantID
	})

	// 所有者被移出项目后，不再收到该项目中自己实例的事件（实例访问规则要求仍是项目成员）。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "owner-removed", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	ownedID := instOf(r)["id"].(string)
	owner, _ := openStream(t, srv, w.memberA, w.slugA, "", "")
	// 创建后仍在推进（provisioning → running），移出项目后这些事件都不应再推送。
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+memberID, nil, bearer(w.memberA), h), http.StatusNoContent, "")
	nextEvent(t, owner, 2*time.Second, func(e sseEvent) bool { return e.typ == "resync" })
	noEvent(t, owner, 3*time.Second, func(e sseEvent) bool { return e.data["id"] == ownedID || e.data["instance_id"] == ownedID })
}

// A later transaction cannot publish an event ahead of an already allocated cursor.
func TestEventCursorCommitOrder(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback() }()
	second, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback() }()
	for _, tx := range []*sql.Tx{first, second} {
		if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope','on',true)`); err != nil {
			t.Fatal(err)
		}
	}
	var secondPID int
	if err := second.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&secondPID); err != nil {
		t.Fatal(err)
	}
	emit := `SELECT og_emit_event($1, $2, 'ins_cursor', 'usr_cursor', 'instance.updated', jsonb_build_object('id',$3::text))`
	if _, err := first.ExecContext(ctx, emit, w.tenantA, w.p1, "first"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		if _, err := second.ExecContext(ctx, emit, w.tenantA, w.p1, "second"); err != nil {
			done <- err
			return
		}
		done <- second.Commit()
	}()
	for {
		var waiting bool
		if err := db.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE pid=$1 AND locktype='advisory' AND NOT granted)`, secondPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("later event committed before first: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	read, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = read.Rollback() }()
	if _, err := read.ExecContext(ctx, `SELECT set_config('app.platform_scope','on',true)`); err != nil {
		t.Fatal(err)
	}
	rows, err := read.QueryContext(ctx, `SELECT data->>'id' FROM instance_events WHERE tenant_id=$1 AND instance_id='ins_cursor' ORDER BY seq`, w.tenantA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "first,second" {
		t.Fatalf("cursor order: %v", got)
	}
}
