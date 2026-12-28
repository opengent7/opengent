package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	osexec "os/exec"
	"strings"
	"sync"
	"time"
)

type m1bEnv struct {
	c                          *client
	s                          *e2eState
	super, admin, member       string
	other                      string
	instanceID, instanceHost   string
	ownerCookie                opt
	proxy                      string
	memberUserID, otherProject string
}

func verifyM1b(e *m1bEnv) error {
	r := e.c.call(http.MethodGet, "/me", nil, as(e.member, ""))
	if err := expect("member profile", r, http.StatusOK, ""); err != nil {
		return err
	}
	user, _ := r.body["user"].(map[string]any)
	e.memberUserID, _ = user["id"].(string)
	out, err := osexec.Command("docker", "inspect", "--format", "{{index .HostConfig.DNS 0}}", "og-"+e.instanceID).Output() //nolint:gosec // 测试工具，固定命令与实例 ID
	if err != nil {
		return fmt.Errorf("read the instance's DNS server: %w", err)
	}
	e.proxy = strings.TrimSpace(string(out))

	for _, check := range []func(*m1bEnv) error{
		verifyAdminWeb,
		verifyProjectIsolation,
		verifySecretScopes,
		verifyTenantView,
		verifyEgressRules,
		verifyEgressRequest,
		verifyForgedNames,
		verifyHibernateWake,
	} {
		if err := check(e); err != nil {
			return err
		}
	}
	step("M1b end-to-end checks passed")
	return nil
}

func verifyAdminWeb(e *m1bEnv) error {
	step("admin web: served by the gateway under /admin/")
	r := e.c.do(http.MethodGet, "/", nil)
	if r.status != http.StatusFound || r.header.Get("Location") != "/admin/" {
		return fmt.Errorf("GET / must redirect to /admin/: HTTP %d %q", r.status, r.header.Get("Location"))
	}
	for _, p := range []string{"/admin/", "/admin/t/" + e.s.Tenant + "/projects"} {
		r := e.c.do(http.MethodGet, p, nil)
		if r.status != http.StatusOK || !strings.Contains(string(r.raw), `<div id="root">`) {
			return fmt.Errorf("GET %s: HTTP %d %s", p, r.status, truncate(string(r.raw), 120))
		}
		if !strings.Contains(r.header.Get("Content-Security-Policy"), "default-src 'self'") {
			return fmt.Errorf("GET %s: missing the platform CSP", p)
		}
	}
	if r := e.c.do(http.MethodGet, "/admin/boot.js", nil); r.status != http.StatusOK {
		return fmt.Errorf("GET /admin/boot.js: HTTP %d", r.status)
	}
	step("  ok: / → /admin/, SPA routes fall back to index.html with the platform CSP")
	return nil
}

func verifyProjectIsolation(e *m1bEnv) error {
	step("projects: a project admin cannot manage other projects")
	r := e.c.call(http.MethodPatch, "/projects/"+e.s.Project+"/members/"+e.memberUserID, map[string]any{"role": "project_admin"}, as(e.admin, e.s.Tenant))
	if err := expect("promote member to project admin", r, http.StatusNoContent, ""); err != nil {
		return err
	}
	r = e.c.call(http.MethodPost, "/projects", map[string]any{"name": "Ledger", "slug": "ledger-" + randHex(2)}, as(e.admin, e.s.Tenant))
	if err := expect("create a second project", r, http.StatusCreated, ""); err != nil {
		return err
	}
	e.otherProject = r.str("id")
	for _, ck := range []struct {
		what string
		r    response
	}{
		{"read another project", e.c.call(http.MethodGet, "/projects/"+e.otherProject, nil, as(e.member, e.s.Tenant))},
		{"update another project", e.c.call(http.MethodPatch, "/projects/"+e.otherProject, map[string]any{"name": "x"}, as(e.member, e.s.Tenant))},
		{"list another project's members", e.c.call(http.MethodGet, "/projects/"+e.otherProject+"/members", nil, as(e.member, e.s.Tenant))},
	} {
		if ck.r.status != http.StatusForbidden && ck.r.status != http.StatusNotFound {
			return fmt.Errorf("project admin could %s: HTTP %d", ck.what, ck.r.status)
		}
		step("  ok: cannot %s (HTTP %d)", ck.what, ck.r.status)
	}
	if err := expect("project admin creates a machine", e.c.call(http.MethodPost, "/targets", map[string]any{"name": "x", "type": "docker"}, as(e.member, e.s.Tenant)),
		http.StatusForbidden, "PERMISSION_DENIED"); err != nil {
		return err
	}
	step("  ok: tenant-level modules are denied (machines)")
	return nil
}

func verifySecretScopes(e *m1bEnv) error {
	step("secrets: project and member scopes")
	value := "e2e-project-" + randHex(8)
	r := e.c.call(http.MethodPost, "/secrets", map[string]any{
		"scope": "project", "project_id": e.otherProject, "name": "ledger-db", "type": "env", "env_name": "LEDGER_DB", "value": value,
	}, as(e.admin, e.s.Tenant))
	if err := expect("create a project secret in the other project", r, http.StatusCreated, ""); err != nil {
		return err
	}
	projectSecret := r.str("id")
	if strings.Contains(string(r.raw), value) {
		return errors.New("the secret value was returned by the API")
	}
	if err := expect("bind another project's secret", e.c.call(http.MethodPut, "/instances/"+e.instanceID+"/secret-bindings",
		map[string]any{"secret_ids": []string{projectSecret}}, as(e.member, e.s.Tenant)), http.StatusBadRequest, "INVALID_ARGUMENT"); err != nil {
		return err
	}
	r = e.c.call(http.MethodGet, "/secrets", nil, as(e.member, e.s.Tenant))
	if err := expect("member lists secrets", r, http.StatusOK, ""); err != nil {
		return err
	}
	if strings.Contains(string(r.raw), projectSecret) {
		return errors.New("a member sees another project's secret")
	}
	step("  ok: another project's secret is neither visible nor bindable")

	memberValue := "e2e-member-" + randHex(8)
	r = e.c.call(http.MethodPost, "/secrets", map[string]any{"scope": "user", "name": "own-token", "type": "env", "env_name": "OWN_TOKEN", "value": memberValue}, as(e.member, e.s.Tenant))
	if err := expect("create a member secret", r, http.StatusCreated, ""); err != nil {
		return err
	}
	memberSecret := r.str("id")
	if r := e.c.call(http.MethodGet, "/secrets/"+memberSecret, nil, as(e.admin, e.s.Tenant)); r.status != http.StatusNotFound {
		return fmt.Errorf("the tenant admin can read a member secret: HTTP %d", r.status)
	}
	r = e.c.call(http.MethodGet, "/secrets", nil, as(e.admin, e.s.Tenant))
	if strings.Contains(string(r.raw), memberSecret) || strings.Contains(string(r.raw), memberValue) {
		return errors.New("the tenant admin's secret list includes a member secret")
	}
	r = e.c.call(http.MethodGet, "/secrets/"+memberSecret, nil, as(e.member, e.s.Tenant))
	if err := expect("owner reads the member secret", r, http.StatusOK, ""); err != nil {
		return err
	}
	if strings.Contains(string(r.raw), memberValue) {
		return errors.New("the API returned a secret value to its owner")
	}
	step("  ok: member secrets are hidden from admins and never returned in plaintext")
	for _, ck := range []struct{ token, id string }{{e.admin, projectSecret}, {e.member, memberSecret}} {
		if err := expect("delete secret", e.c.call(http.MethodDelete, "/secrets/"+ck.id, nil, as(ck.token, e.s.Tenant)), http.StatusNoContent, ""); err != nil {
			return err
		}
	}
	return nil
}

func verifyTenantView(e *m1bEnv) error {
	step("super admin: entering a tenant view is audited")
	if err := expect("enter tenant view", e.c.call(http.MethodPost, "/tenants/"+e.s.Tenant+":enter-view", nil, as(e.super, "")), http.StatusNoContent, ""); err != nil {
		return err
	}
	if err := wait("enterTenantView audit", 30*time.Second, func() (bool, string) {
		r := e.c.call(http.MethodGet, "/audit-logs?action=enterTenantView", nil, as(e.admin, e.s.Tenant))
		items, _ := r.body["items"].([]any)
		return len(items) > 0, fmt.Sprintf("HTTP %d, %d records", r.status, len(items))
	}); err != nil {
		return err
	}
	step("  ok: the tenant admin sees enterTenantView in the audit log")
	return nil
}

func (e *m1bEnv) resolvesToProxy(domain string) (bool, error) {
	outBytes, err := osexec.Command("docker", "exec", "og-"+e.instanceID, "nslookup", domain).CombinedOutput() //nolint:gosec // 测试工具
	exitCode := 0
	if err != nil {
		var exitErr *osexec.ExitError
		if !errors.As(err, &exitErr) {
			return false, fmt.Errorf("docker exec nslookup %s failed: %w", domain, err)
		}
		exitCode = exitErr.ExitCode()
	}
	return parseBusyBoxNSLookup(exitCode, string(outBytes), domain, e.proxy)
}

func parseBusyBoxNSLookup(exitCode int, output, wantHost, wantIP string) (bool, error) {
	outLower := strings.ToLower(output)
	for _, infraMarker := range []string{
		"error response from daemon",
		"oci runtime",
		"no such container",
		"is not running",
		"executable file not found",
	} {
		if strings.Contains(outLower, infraMarker) {
			return false, fmt.Errorf("nslookup %s failed with container exec error: %s", wantHost, truncate(strings.TrimSpace(output), 200))
		}
	}
	hasServerFailure := strings.Contains(outLower, "servfail") ||
		strings.Contains(outLower, "refused") ||
		strings.Contains(outLower, "connection timed out")

	wantName := strings.TrimSuffix(strings.TrimSpace(wantHost), ".")
	wantNameLower := strings.ToLower(wantName)

	if exitCode == 1 {
		if !hasServerFailure {
			for _, rawLine := range strings.Split(output, "\n") {
				lineLower := strings.ToLower(strings.TrimSpace(rawLine))
				if (strings.Contains(lineLower, "nxdomain") || strings.Contains(lineLower, "non-existent domain")) &&
					wantNameLower != "" && strings.Contains(lineLower, wantNameLower) {
					return false, nil
				}
			}
		}
		return false, fmt.Errorf("nslookup %s failed (exit 1): %s", wantHost, truncate(strings.TrimSpace(output), 200))
	}
	if exitCode != 0 {
		return false, fmt.Errorf("nslookup %s failed (exit %d): %s", wantHost, exitCode, truncate(strings.TrimSpace(output), 200))
	}
	if hasServerFailure {
		return false, fmt.Errorf("nslookup %s returned server error: %s", wantHost, truncate(strings.TrimSpace(output), 200))
	}

	wantAddr, wantAddrErr := netip.ParseAddr(strings.TrimSpace(wantIP))
	inMatchingAnswer := false
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "Server:") {
			inMatchingAnswer = false
			continue
		}
		if rest, ok := strings.CutPrefix(line, "Name:"); ok {
			gotName := strings.TrimSuffix(strings.TrimSpace(rest), ".")
			inMatchingAnswer = strings.EqualFold(gotName, wantName)
			continue
		}
		if !inMatchingAnswer {
			continue
		}
		if strings.HasPrefix(line, "Address") {
			_, afterColon, hasColon := strings.Cut(line, ":")
			if !hasColon {
				continue
			}
			fields := strings.Fields(afterColon)
			if len(fields) == 0 {
				continue
			}
			tok := fields[0]
			if wantAddrErr == nil {
				if gotAddr, err := netip.ParseAddr(tok); err == nil && gotAddr == wantAddr {
					return true, nil
				}
			} else if tok == wantIP {
				return true, nil
			}
		}
	}
	return false, nil
}

func verifyDirectBlocked(exec func(args ...string) (string, error), target, timeout string) error {
	out, err := exec("wget", "-T", timeout, "-O", "/dev/null", target)
	exitCode := 0
	if err != nil {
		var exitErr *osexec.ExitError
		if !errors.As(err, &exitErr) {
			return fmt.Errorf("direct egress probe for %s failed to execute wget: %w", target, err)
		}
		exitCode = exitErr.ExitCode()
	}
	return classifyDirectWgetFailure(target, exitCode, out)
}

func classifyDirectWgetFailure(target string, exitCode int, output string) error {
	if exitCode == 0 {
		return fmt.Errorf("direct access to %s must be blocked", target)
	}
	if exitCode != 1 {
		return fmt.Errorf("direct egress probe for %s failed with exit %d: %s", target, exitCode, truncate(strings.TrimSpace(output), 200))
	}
	outLower := strings.ToLower(output)
	for _, reachableMarker := range []string{"server returned error", "http/", "ssl", "tls", "certificate", "handshake"} {
		if strings.Contains(outLower, reachableMarker) {
			return fmt.Errorf("direct access to %s reached remote endpoint instead of being blocked: %s", target, truncate(strings.TrimSpace(output), 200))
		}
	}
	blockedMarkers := []string{
		"can't connect to remote host",
		"download timed out",
		"connection refused",
		"connection timed out",
		"network is unreachable",
		"host is unreachable",
		"operation not permitted",
	}
	for _, rawLine := range strings.Split(output, "\n") {
		lineLower := strings.ToLower(strings.TrimSpace(rawLine))
		if !strings.HasPrefix(lineLower, "wget:") {
			continue
		}
		for _, marker := range blockedMarkers {
			if strings.Contains(lineLower, marker) {
				return nil
			}
		}
	}
	return fmt.Errorf("direct egress probe for %s failed with unrecognized wget error: %s", target, truncate(strings.TrimSpace(output), 200))
}

func verifyEgressRules(e *m1bEnv) error {
	step("egress: a tenant rule takes effect within 60 seconds and is withdrawn on delete")
	domain := "rule-" + randHex(3) + ".e2e.example.net"
	if ok, err := e.resolvesToProxy(domain); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%s resolves before any rule allows it", domain)
	}
	r := e.c.call(http.MethodPost, "/egress-rules", map[string]any{"domain": domain, "action": "allow", "description": "e2e"}, as(e.admin, e.s.Tenant))
	if err := expect("create tenant rule", r, http.StatusCreated, ""); err != nil {
		return err
	}
	rule := r.str("id")
	start := time.Now()
	if err := wait("tenant rule applied", 60*time.Second, func() (bool, string) {
		ok, err := e.resolvesToProxy(domain)
		if err != nil {
			return false, err.Error()
		}
		return ok, "not resolvable yet"
	}); err != nil {
		return err
	}
	step("  ok: %s resolves to the proxy after %s", domain, time.Since(start).Round(time.Second))
	if err := expect("delete tenant rule", e.c.call(http.MethodDelete, "/egress-rules/"+rule, nil, as(e.admin, e.s.Tenant)), http.StatusNoContent, ""); err != nil {
		return err
	}
	if err := wait("tenant rule withdrawn", 60*time.Second, func() (bool, string) {
		ok, err := e.resolvesToProxy(domain)
		if err != nil {
			return false, err.Error()
		}
		return !ok, "still resolvable"
	}); err != nil {
		return err
	}
	step("  ok: the deleted rule is withdrawn")
	for _, cidr := range []string{"169.254.169.254", "169.254.0.0/16"} {
		r := e.c.call(http.MethodPost, "/egress-rules", map[string]any{"cidr": cidr, "action": "allow"}, as(e.admin, e.s.Tenant))
		if r.status == http.StatusCreated {
			return fmt.Errorf("a rule allowing the metadata address %s was accepted", cidr)
		}
	}
	step("  ok: rules allowing the cloud metadata address are rejected")
	return nil
}

func verifyEgressRequest(e *m1bEnv) (retErr error) {
	step("egress: a project admin's request is not effective until approved")
	domain := "request-" + randHex(3) + ".e2e.example.net"
	if err := expect("project admin adds a rule outside the tenant allowlist",
		e.c.call(http.MethodPost, "/egress-rules", map[string]any{"project_id": e.s.Project, "domain": domain, "action": "allow"}, as(e.member, e.s.Tenant)),
		http.StatusForbidden, "EGRESS_APPROVAL_REQUIRED"); err != nil {
		return err
	}
	if err := expect("project admin requests the metadata address",
		e.c.call(http.MethodPost, "/egress-rule-requests", map[string]any{"project_id": e.s.Project, "cidr": "169.254.169.254", "reason": "e2e"}, as(e.member, e.s.Tenant)),
		http.StatusBadRequest, "INVALID_ARGUMENT"); err != nil {
		return err
	}
	r := e.c.call(http.MethodPost, "/egress-rule-requests", map[string]any{"project_id": e.s.Project, "domain": domain, "reason": "e2e partner API"}, as(e.member, e.s.Tenant))
	if err := expect("submit request", r, http.StatusCreated, ""); err != nil {
		return err
	}
	request := r.str("id")
	canary := "sync-barrier-" + randHex(3) + ".e2e.example.net"
	cr := e.c.call(http.MethodPost, "/egress-rules", map[string]any{"domain": canary, "action": "allow", "description": "e2e sync barrier"}, as(e.admin, e.s.Tenant))
	if err := expect("create sync-barrier rule", cr, http.StatusCreated, ""); err != nil {
		return err
	}
	canaryID := cr.str("id")
	canaryDeleted := false
	defer func() {
		if !canaryDeleted {
			if derr := expect("delete sync-barrier rule", e.c.call(http.MethodDelete, "/egress-rules/"+canaryID, nil, as(e.admin, e.s.Tenant)), http.StatusNoContent, ""); derr != nil {
				retErr = errors.Join(retErr, derr)
			}
		}
	}()
	if err := wait("sync-barrier rule applied", 60*time.Second, func() (bool, string) {
		ok, err := e.resolvesToProxy(canary)
		if err != nil {
			return false, err.Error()
		}
		return ok, "not resolvable yet"
	}); err != nil {
		return err
	}
	if ok, err := e.resolvesToProxy(domain); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%s is allowed before the request was approved", domain)
	}
	step("  ok: the pending request is not in effect after a completed egress sync")
	if err := expect("project admin cannot approve", e.c.call(http.MethodPost, "/egress-rule-requests/"+request+":approve", nil, as(e.member, e.s.Tenant)),
		http.StatusForbidden, "PERMISSION_DENIED"); err != nil {
		return err
	}
	if err := expect("tenant admin approves", e.c.call(http.MethodPost, "/egress-rule-requests/"+request+":approve", map[string]any{}, as(e.admin, e.s.Tenant)), http.StatusOK, ""); err != nil {
		return err
	}
	start := time.Now()
	if err := wait("approved rule applied", 60*time.Second, func() (bool, string) {
		ok, err := e.resolvesToProxy(domain)
		if err != nil {
			return false, err.Error()
		}
		return ok, "not resolvable yet"
	}); err != nil {
		return err
	}
	if err := expect("delete sync-barrier rule", e.c.call(http.MethodDelete, "/egress-rules/"+canaryID, nil, as(e.admin, e.s.Tenant)), http.StatusNoContent, ""); err != nil {
		return err
	}
	canaryDeleted = true
	if err := wait("sync-barrier rule withdrawn", 60*time.Second, func() (bool, string) {
		ok, err := e.resolvesToProxy(canary)
		if err != nil {
			return false, err.Error()
		}
		return !ok, "still resolvable"
	}); err != nil {
		return err
	}
	step("  ok: approved; %s resolves to the proxy after %s (sync-barrier rule withdrawn)", domain, time.Since(start).Round(time.Second))
	return nil
}

func verifyForgedNames(e *m1bEnv) error {
	step("egress: forged SNI and Host headers are blocked")
	sni := "sni-" + randHex(3) + ".e2e.example.org"
	hostName := "host-" + randHex(3) + ".e2e.example.org"
	send := func(port string, payload []byte) string {
		cmd := osexec.Command("docker", "exec", "-i", "-u", "10001", "og-"+e.instanceID, "nc", "-w", "5", e.proxy, port) //nolint:gosec // 测试工具，固定命令与实例 ID
		cmd.Stdin = bytes.NewReader(payload)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	hello, err := clientHello(sni)
	if err != nil {
		return err
	}
	if out := send("443", hello); len(out) > 0 && out[0] == 0x16 {
		return errors.New("the proxy answered a TLS handshake with an SNI outside the allowlist")
	}
	out := send("80", []byte("GET / HTTP/1.1\r\nHost: "+hostName+"\r\nConnection: close\r\n\r\n"))
	if out != "" && !strings.HasPrefix(out, "HTTP/1.1 403") {
		return fmt.Errorf("HTTP with a Host outside the allowlist was forwarded: %s", truncate(out, 200))
	}
	for _, blocked := range []string{sni, hostName} {
		if err := wait("block record for "+blocked, 90*time.Second, func() (bool, string) {
			r := e.c.call(http.MethodGet, "/egress-blocks?instance_id="+e.instanceID+"&host="+blocked, nil, as(e.member, e.s.Tenant))
			items, _ := r.body["items"].([]any)
			return len(items) > 0, fmt.Sprintf("HTTP %d, %d records", r.status, len(items))
		}); err != nil {
			return err
		}
	}
	step("  ok: SNI %s and Host %s sent straight to the proxy are blocked and recorded", sni, hostName)
	return nil
}

func clientHello(serverName string) ([]byte, error) {
	client, server := net.Pipe()
	defer func() { _ = server.Close() }()
	go func() {
		_ = tls.Client(client, &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}).Handshake()
		_ = client.Close()
	}()
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	header := make([]byte, 5)
	if _, err := io.ReadFull(server, header); err != nil {
		return nil, fmt.Errorf("capture ClientHello: %w", err)
	}
	body := make([]byte, int(header[3])<<8|int(header[4]))
	if _, err := io.ReadFull(server, body); err != nil {
		return nil, fmt.Errorf("capture ClientHello: %w", err)
	}
	return append(header, body...), nil
}

func verifyHibernateWake(e *m1bEnv) error {
	step("lifecycle: hibernate, wake on access (once), :wake")
	state := func() string {
		return e.c.call(http.MethodGet, "/instances/"+e.instanceID, nil, as(e.member, e.s.Tenant)).str("state")
	}
	until := func(want string) error {
		return wait("state "+want, 3*time.Minute, func() (bool, string) { s := state(); return s == want, s })
	}
	hibernate := func() error {
		if err := expect("hibernate", e.c.call(http.MethodPost, "/instances/"+e.instanceID+":hibernate", nil, as(e.member, e.s.Tenant)), http.StatusAccepted, ""); err != nil {
			return err
		}
		return until("hibernated")
	}
	wakes := func() int {
		r := e.c.call(http.MethodGet, "/audit-logs?action=wakeInstance&resource_id="+e.instanceID, nil, as(e.admin, e.s.Tenant))
		items, _ := r.body["items"].([]any)
		return len(items)
	}
	if err := hibernate(); err != nil {
		return err
	}
	before := wakes()
	if r := e.c.do(http.MethodGet, "/", nil, host(e.instanceHost)); r.status != http.StatusUnauthorized {
		return fmt.Errorf("anonymous access to a hibernated instance: HTTP %d", r.status)
	}
	if r := e.c.do(http.MethodGet, "/", nil, host(e.instanceHost), header("X-OpenGent-Authorization", "Bearer "+e.admin)); r.status != http.StatusNotFound {
		return fmt.Errorf("non-owner access to a hibernated instance: HTTP %d", r.status)
	}
	if s := state(); s != "hibernated" || wakes() != before {
		return fmt.Errorf("unauthorized access must not wake the instance (state %s)", s)
	}
	step("  ok: anonymous and non-owner access do not wake the instance")

	if r := e.c.do(http.MethodGet, "/api/ping", nil, host(e.instanceHost), e.ownerCookie); r.status != http.StatusConflict || r.code() != "INSTANCE_UNAVAILABLE" {
		return fmt.Errorf("passive owner gateway access to a hibernated instance: HTTP %d %s", r.status, r.code())
	}
	if err := expect("passive :connect?wake=false", e.c.call(http.MethodPost, "/instances/"+e.instanceID+":connect?wake=false", nil, as(e.member, e.s.Tenant)), http.StatusConflict, "INSTANCE_UNAVAILABLE"); err != nil {
		return err
	}
	if s := state(); s != "hibernated" || wakes() != before {
		return fmt.Errorf("passive owner access must not wake the instance (state %s, wakes %d)", s, wakes()-before)
	}
	step("  ok: passive owner gateway access and :connect?wake=false do not wake the instance")

	codes := make([]string, 6)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			r := e.c.call(http.MethodPost, "/instances/"+e.instanceID+":connect", nil, as(e.member, e.s.Tenant))
			codes[i] = fmt.Sprintf("%d %s", r.status, r.code())
		})
	}
	wg.Wait()
	for _, code := range codes {
		if code != "503 INSTANCE_WAKING" {
			return fmt.Errorf("concurrent owner :connect to a hibernated instance: %v", codes)
		}
	}
	if err := until("running"); err != nil {
		return err
	}
	if n := wakes() - before; n != 1 {
		return fmt.Errorf("concurrent :connect must wake the instance once, got %d wakes", n)
	}
	stale := e.c.do(http.MethodGet, "/api/ping", nil, host(e.instanceHost), e.ownerCookie)
	if err := expect("pre-hibernation cookie rejected after wake", stale, http.StatusUnauthorized, "UNAUTHENTICATED"); err != nil {
		return err
	}
	_, cookie, err := ownerGatewaySession(e.c, e.member, e.s.Tenant, e.instanceID, e.instanceHost)
	if err != nil {
		return err
	}
	if err := wait("runtime reachable after wake", time.Minute, func() (bool, string) {
		r := e.c.do(http.MethodGet, "/api/ping", nil, host(e.instanceHost), cookie)
		return r.status == http.StatusOK, fmt.Sprintf("HTTP %d %s", r.status, r.code())
	}); err != nil {
		return err
	}
	step("  ok: concurrent owner :connect returns INSTANCE_WAKING and wakes the instance once")

	if err := hibernate(); err != nil {
		return err
	}
	if err := expect(":wake", e.c.call(http.MethodPost, "/instances/"+e.instanceID+":wake", nil, as(e.member, e.s.Tenant)), http.StatusAccepted, ""); err != nil {
		return err
	}
	if err := until("running"); err != nil {
		return err
	}
	step("  ok: :wake brings the instance back to running")
	return nil
}
