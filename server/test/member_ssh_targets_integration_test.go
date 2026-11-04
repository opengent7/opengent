//go:build integration

// 成员自助接入 SSH 机器（plan-member-ssh-targets.md，D-091）：租户开关 allow_member_ssh_targets 默认开启；成员机器只对所有者
// 可见可用、只服务所有者自己的实例，管理员只读；开关关闭只冻结新接入、注册令牌与新放置，已放置的实例照常启停。
package test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestMemberSSHTargets(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	// 规格开关 allow_member_ssh_targets（第 382 项）：开启的规格可以用成员机器，不受 allowed_target_types 限制。
	setClassMemberSSH := func(allow bool, level string) response {
		t.Helper()
		r := c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h)
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			cls := it.(map[string]any)
			if cls["key"] != "standard-2c4g" {
				continue
			}
			return c.do(http.MethodPut, "/instance-classes/"+cls["id"].(string), map[string]any{
				"key": cls["key"], "name": cls["name"], "cpu_millis": cls["cpu_millis"], "memory_bytes": cls["memory_bytes"],
				"disk_bytes": cls["disk_bytes"], "sandbox_level": level, "allowed_target_types": cls["allowed_target_types"],
				"allow_member_ssh_targets": allow,
			}, bearer(w.adminA), h)
		}
		t.Fatal("standard-2c4g not found")
		return response{}
	}

	var memberID string
	if err := db.DB().QueryRowContext(ctx, `SELECT id FROM users WHERE email = $1`, "member-"+w.slugA+"@example.com").Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	// peer 是租户 A 的另一名成员，与 memberA 同在 p1。
	const pw = "authz-password-1"
	peerEmail := "peer-" + w.slugA + "@example.com"
	peerID := createUser(t, peerEmail, pw)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: peerID, Role: "member"}); err != nil {
			return err
		}
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: peerID, Role: "project_member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := c.login(peerEmail, pw)
	expect(t, r, http.StatusOK, "")
	peer := r.str("access_token")

	reason := func(r response) any {
		t.Helper()
		e, _ := r.body["error"].(map[string]any)
		d, _ := e["details"].(map[string]any)
		return d["reason"]
	}
	createInstance := func(token, name, target string) response {
		body := map[string]any{"name": name, "project_id": w.p1}
		if target != "" {
			body["target_id"] = target
		}
		return c.do(http.MethodPost, "/instances", body, bearer(token), h)
	}
	listed := func(token, query, target string) bool {
		t.Helper()
		r := c.do(http.MethodGet, "/targets"+query, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			if it.(map[string]any)["id"] == target {
				return true
			}
		}
		return false
	}
	setPolicy := func(allow bool) {
		t.Helper()
		r := c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
			"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_member_ssh_targets": allow,
		}, bearer(w.adminA))
		expect(t, r, http.StatusOK, "")
		if r.body["security_policy"].(map[string]any)["allow_member_ssh_targets"] != allow {
			t.Fatalf("policy: %v", r.body["security_policy"])
		}
	}

	// 分配给 p2 的管理员机器：memberA 同时是 p2 的项目管理员，但 p1 的实例不能用它——成员机器的所有者分支不能放宽项目分配。
	_, p2Host, _ := lp.setupFakeNode(t)
	expect(t, c.do(http.MethodPut, "/targets/"+p2Host+"/visibility", map[string]any{"mode": "projects", "project_ids": []string{w.p2}}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, createInstance(w.memberA, "p2-host", p2Host), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/lifecycle-policies:effective?project_id="+w.p1+"&target_id="+p2Host, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	if listed(w.memberA, "?project_id="+w.p1, p2Host) {
		t.Fatal("a target assigned to p2 must not be listed for p1")
	}
	r = createInstance(w.memberA, "auto-before", "")
	expect(t, r, http.StatusAccepted, "")
	unplaced := instOf(r)["id"].(string)
	if got := lp.waitState(t, unplaced, "failed"); got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("a p1 instance must not be scheduled onto a p2 target: %v", got.body)
	}

	// 默认开启：成员只能自助接入 SSH 机器，服务端固定所有者可见范围与标准隔离。
	if r = c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.adminA)); r.body["security_policy"].(map[string]any)["allow_member_ssh_targets"] != true {
		t.Fatalf("default policy: %v", r.body["security_policy"])
	}
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "my-docker", "type": "docker"}, bearer(w.memberA), h)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if reason(r) != "member_ssh_target_owner_only" {
		t.Fatalf("non-SSH self-serve: %s", r.raw())
	}
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "my-ssh", "type": "ssh"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	mine := r.str("id")
	if r.str("visibility") != "owner" || r.str("owner_id") != memberID || r.str("owner_name") == "" || r.str("min_sandbox_level") != "standard" {
		t.Fatalf("member target: %v", r.body)
	}
	if auditParamsContaining(t, `"self_served": true`)+auditParamsContaining(t, `"self_served":true`) < 1 {
		t.Fatal("self-served targets must be audited as such")
	}

	// 可见范围：所有者可见；同租户其他成员与其他租户 404；管理员只读可见。
	if !listed(w.memberA, "", mine) || !listed(w.memberA, "?project_id="+w.p1, mine) {
		t.Fatal("the owner must see their target")
	}
	if listed(peer, "", mine) || listed(peer, "?project_id="+w.p1, mine) {
		t.Fatal("another member must not see the target")
	}
	expect(t, c.do(http.MethodGet, "/targets/"+mine, nil, bearer(peer), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/targets/"+mine, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, createInstance(peer, "peer-on-mine", mine), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/targets/"+mine, map[string]any{"name": "peer-rename"}, bearer(peer), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/targets/"+mine+"/registration-tokens", nil, bearer(peer), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/targets/"+p2Host, nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	if !listed(w.adminA, "", mine) {
		t.Fatal("the tenant admin sees member targets")
	}
	for _, req := range []struct {
		method, path string
		body         map[string]any
	}{
		{http.MethodPatch, "/targets/" + mine, map[string]any{"name": "renamed-by-admin"}},
		{http.MethodPut, "/targets/" + mine + "/visibility", map[string]any{"mode": "tenant"}},
		{http.MethodPost, "/targets/" + mine + "/registration-tokens", nil},
		{http.MethodPost, "/targets/" + mine + "/ssh-installs", map[string]any{"host": "203.0.113.10", "port": 22, "username": "root", "password": "pw"}},
		{http.MethodDelete, "/targets/" + mine, nil},
	} {
		expect(t, c.do(req.method, req.path, req.body, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	}

	// 所有者只能改名称与标签；SSH 代装不能保留凭据。
	r = c.do(http.MethodPatch, "/targets/"+mine, map[string]any{"name": "my-ssh-2"}, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("name") != "my-ssh-2" {
		t.Fatalf("rename: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, "/targets/"+mine, map[string]any{"min_sandbox_level": "gvisor"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/targets/"+mine+"/visibility", map[string]any{"mode": "tenant"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/targets/"+mine+"/ssh-installs", map[string]any{
		"host": "203.0.113.10", "port": 22, "username": "root", "password": "pw", "keep_credential": true,
	}, bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// SSH 代装（第 380 项）：连接信息只在成员客户端本地，安装记录不保存主机、端口、用户名与凭据；首次连接的指纹写入记录供客户端固定。
	srv := startFakeSSH(t)
	sshHost, sshPort, _ := net.SplitHostPort(srv.addr)
	r = c.do(http.MethodPost, "/targets/"+mine+"/ssh-installs", map[string]any{
		"host": sshHost, "port": json.Number(sshPort), "username": "ubuntu", "password": "pw",
	}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	installID := r.str("id")
	var install response
	eventually(t, "member ssh install finished", func() bool {
		install = c.do(http.MethodGet, "/targets/"+mine+"/ssh-installs/"+installID, nil, bearer(w.memberA), h)
		return install.str("status") == "succeeded" || install.str("status") == "failed"
	})
	if install.str("status") != "succeeded" || install.str("host_key_fingerprint") != srv.fingerprint || install.str("host") != "" || install.str("username") != "" {
		t.Fatalf("member ssh install: %v", install.body)
	}
	var stored struct {
		host, username string
		port           int
		credential     bool
	}
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT host, port, username, credential_enc IS NOT NULL FROM target_ssh_installs WHERE id = $1`, installID).
			Scan(&stored.host, &stored.port, &stored.username, &stored.credential)
	}); err != nil {
		t.Fatal(err)
	}
	if stored.host != "" || stored.port != 0 || stored.username != "" || stored.credential {
		t.Fatalf("the platform must not keep member SSH connection info: %+v", stored)
	}
	if n := auditParamsContaining(t, "ubuntu"); n != 0 {
		t.Fatalf("the SSH username must not be audited (%d entries)", n)
	}

	// 所有者签发注册令牌接入节点；自动调度把所有者的实例放到这台机器上，其他成员的实例不会被放过来。
	r = c.do(http.MethodPost, "/targets/"+mine+"/registration-tokens", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	f := &fakeNode{}
	f.runtime, f.rt = startFakeRuntimeAgent(t, lp.nodePlatform)
	nodeID := lp.runFakeNode(r.str("token"), f)
	eventually(t, "member node ready", func() bool {
		items, _ := c.do(http.MethodGet, "/targets/"+mine+"/nodes", nil, bearer(w.memberA), h).body["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["status"] == "ready"
	})
	// 规格没有开启开关时不能用成员机器（allowed_target_types 只有 docker）；成员机器只有标准隔离，更高等级的规格不能开启。
	r = createInstance(w.memberA, "class-off", mine)
	expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, setClassMemberSSH(true, "gvisor"), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = setClassMemberSSH(true, "standard")
	expect(t, r, http.StatusOK, "")
	if r.body["allow_member_ssh_targets"] != true || len(r.body["allowed_target_types"].([]any)) != 1 {
		t.Fatalf("class: %v", r.body)
	}
	r = createInstance(w.memberA, "auto-mine", "")
	expect(t, r, http.StatusAccepted, "")
	placed := instOf(r)["id"].(string)
	if got := lp.waitState(t, placed, "running"); got.str("node_id") != nodeID || got.str("target_id") != mine {
		t.Fatalf("the owner's instance must be scheduled onto their machine: %v", got.body)
	}
	r = createInstance(peer, "auto-peer", "")
	expect(t, r, http.StatusAccepted, "")
	if got := lp.waitState(t, instOf(r)["id"].(string), "failed"); got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("another member's instance must not use the machine: %v", got.body)
	}
	// 管理员不能运维成员机器的节点。
	expect(t, c.do(http.MethodPost, "/targets/"+mine+"/nodes/"+nodeID+":cordon", nil, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/targets/"+mine+"/nodes/"+nodeID, nil, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")

	// 关闭开关：冻结新接入、令牌与新放置；已放置的实例照常停止、启动并回到原节点；改名与移除不受影响。
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_member_ssh_targets": false,
	}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	setPolicy(false)
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "frozen", "type": "ssh"}, bearer(w.memberA), h)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if reason(r) != "member_ssh_targets_disabled" {
		t.Fatalf("frozen create: %s", r.raw())
	}
	r = c.do(http.MethodPost, "/targets/"+mine+"/registration-tokens", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if reason(r) != "member_ssh_targets_disabled" {
		t.Fatalf("frozen token: %s", r.raw())
	}
	r = createInstance(w.memberA, "explicit-frozen", mine)
	expect(t, r, http.StatusConflict, "INVALID_STATE")
	if reason(r) != "member_ssh_targets_disabled" {
		t.Fatalf("frozen explicit placement: %s", r.raw())
	}
	r = createInstance(w.memberA, "auto-frozen", "")
	expect(t, r, http.StatusAccepted, "")
	frozen := instOf(r)["id"].(string)
	if got := lp.waitState(t, frozen, "failed"); got.str("status_reason") != "NO_CAPACITY" {
		t.Fatalf("a frozen machine must not take new placements: %v", got.body)
	}
	expect(t, c.do(http.MethodPost, "/instances/"+placed+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, placed, "stopped")
	expect(t, c.do(http.MethodPost, "/instances/"+placed+":start", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, placed, "running"); got.str("node_id") != nodeID {
		t.Fatalf("a placed instance must return to its node while frozen: %v", got.body)
	}
	expect(t, c.do(http.MethodPatch, "/targets/"+mine, map[string]any{"name": "my-ssh-3"}, bearer(w.memberA), h), http.StatusOK, "")
	// 节点上还有实例时不能移除。
	expect(t, c.do(http.MethodDelete, "/targets/"+mine+"/nodes/"+nodeID, nil, bearer(w.memberA), h), http.StatusConflict, "INVALID_STATE")

	// 重新开启立即恢复。
	setPolicy(true)
	expect(t, c.do(http.MethodPost, "/instances/"+frozen+":retry", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, frozen, "running"); got.str("node_id") != nodeID {
		t.Fatalf("re-enabling must restore new placements: %v", got.body)
	}
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "spare", "type": "ssh"}, bearer(w.memberA), h)
	expect(t, r, http.StatusCreated, "")
	spare := r.str("id")
	expect(t, c.do(http.MethodDelete, "/targets/"+spare, nil, bearer(peer), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/targets/"+spare, nil, bearer(w.memberA), h), http.StatusNoContent, "")

	// 停用所有者（第 380 项）：成员的实例按现有逻辑停止，机器冻结——不再接纳新放置（这里由管理员重试一个未放置的实例）；
	// 恢复后照常使用。
	expect(t, c.do(http.MethodDelete, "/tenants/"+w.slugA+"/members/"+memberID, nil, bearer(w.adminA)), http.StatusNoContent, "")
	lp.waitState(t, placed, "stopped")
	expect(t, c.do(http.MethodPost, "/instances/"+unplaced+":retry", nil, bearer(w.adminA), h), http.StatusAccepted, "")
	if got := lp.waitState(t, unplaced, "failed"); got.str("status_reason") != "NO_CAPACITY" || got.str("node_id") != "" {
		t.Fatalf("a disabled owner's machine must take no new placements: %v", got.body)
	}
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA+"/members/"+memberID, map[string]any{"status": "active"}, bearer(w.adminA)), http.StatusOK, "")
	r = c.login("member-"+w.slugA+"@example.com", pw)
	expect(t, r, http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/instances/"+unplaced+":retry", nil, bearer(r.str("access_token")), h), http.StatusAccepted, "")
	if got := lp.waitState(t, unplaced, "running"); got.str("node_id") != nodeID {
		t.Fatalf("re-enabling the owner must unfreeze the machine: %v", got.body)
	}

	// 删除账号即清理其机器与节点记录（第 380 项）。
	leaverEmail := "leaver-" + w.slugA + "@example.com"
	leaverID := createUser(t, leaverEmail, pw)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: leaverID, Role: "member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r = c.login(leaverEmail, pw)
	expect(t, r, http.StatusOK, "")
	r = c.do(http.MethodPost, "/targets", map[string]any{"name": "leaver-ssh", "type": "ssh"}, bearer(r.str("access_token")), h)
	expect(t, r, http.StatusCreated, "")
	leaverTarget := r.str("id")
	if _, err := db.DB().ExecContext(ctx, `DELETE FROM users WHERE id = $1`, leaverID); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodGet, "/targets/"+leaverTarget, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
}
