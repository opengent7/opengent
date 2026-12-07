package domain

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestMCPConfigValidate(t *testing.T) {
	stdio := func(f func(*MCPStdio)) MCPConfig {
		s := &MCPStdio{
			Command: "npx", Args: []string{"-y", "@acme/mcp"}, Env: []MCPValue{{Name: "ACME_KEY", SecretID: "sec_1"}},
			Install: &MCPInstall{Type: "npm", Package: "@acme/mcp", Version: "1.2.3"},
		}
		if f != nil {
			f(s)
		}
		return MCPConfig{Stdio: s}
	}
	remote := func(f func(*MCPRemote)) MCPConfig {
		r := &MCPRemote{
			URL: "https://mcp.example.com/x", Transport: "streamable_http",
			Headers: []MCPValue{{Name: "Authorization", SecretID: "sec_2", Prefix: "Bearer "}, {Name: "X-Team", Value: "core"}},
		}
		if f != nil {
			f(r)
		}
		return MCPConfig{Remote: r}
	}
	cases := []struct {
		name string
		kind string
		c    MCPConfig
		ok   bool
	}{
		{"stdio ok", "stdio", stdio(nil), true},
		{"remote ok", "remote", remote(nil), true},
		{"kind mismatch", "remote", stdio(nil), false},
		{"both", "stdio", MCPConfig{Stdio: stdio(nil).Stdio, Remote: remote(nil).Remote}, false},
		{"empty command", "stdio", stdio(func(s *MCPStdio) { s.Command = "" }), false},
		{"newline in arg", "stdio", stdio(func(s *MCPStdio) { s.Args = []string{"a\nb"} }), false},
		{"reserved env", "stdio", stdio(func(s *MCPStdio) { s.Env = []MCPValue{{Name: "PATH", Value: "/x"}} }), false},
		{"secret and value", "stdio", stdio(func(s *MCPStdio) { s.Env = []MCPValue{{Name: "A", SecretID: "s", Value: "v"}} }), false},
		{"version range", "stdio", stdio(func(s *MCPStdio) { s.Install.Version = "^1.2.0" }), false},
		{"latest", "stdio", stdio(func(s *MCPStdio) { s.Install.Version = "latest" }), false},
		{"pypi ok", "stdio", stdio(func(s *MCPStdio) { s.Install = &MCPInstall{Type: "pypi", Package: "mcp-server-git", Version: "0.6.2"} }), true},
		{"http url", "remote", remote(func(r *MCPRemote) { r.URL = "http://mcp.example.com" }), false},
		{"metadata url", "remote", remote(func(r *MCPRemote) { r.URL = "https://169.254.169.254/x" }), false},
		{"private url", "remote", remote(func(r *MCPRemote) { r.URL = "https://10.0.0.5/x" }), false},
		{"legacy decimal loopback url", "remote", remote(func(r *MCPRemote) { r.URL = "https://2130706433/x" }), false},
		{"legacy hex private url", "remote", remote(func(r *MCPRemote) { r.URL = "https://0x0a000001/x" }), false},
		{"nat64 private url", "remote", remote(func(r *MCPRemote) { r.URL = "https://[64:ff9b::0a00:0001]/x" }), false},
		{"public legacy decimal url ok", "remote", remote(func(r *MCPRemote) { r.URL = "https://134744072/x" }), true},
		{"url fragment", "remote", remote(func(r *MCPRemote) { r.URL = "https://example.org/mcp#docs" }), false},
		{"url trailing hash", "remote", remote(func(r *MCPRemote) { r.URL = "https://example.org/mcp#" }), false},
		{"bad transport", "remote", remote(func(r *MCPRemote) { r.Transport = "ws" }), false},
		{"delivery direct ok", "remote", remote(func(r *MCPRemote) { r.DeliveryMode = MCPDeliveryDirect }), true},
		{"delivery gateway ok", "remote", remote(func(r *MCPRemote) { r.DeliveryMode = MCPDeliveryGateway }), true},
		{"delivery invalid", "remote", remote(func(r *MCPRemote) { r.DeliveryMode = "tunnel" }), false},
		{"prefix without secret", "remote", remote(func(r *MCPRemote) { r.Headers = []MCPValue{{Name: "A", Value: "v", Prefix: "x"}} }), false},
		{"duplicate header", "remote", remote(func(r *MCPRemote) { r.Headers = []MCPValue{{Name: "A", Value: "1"}, {Name: "a", Value: "2"}} }), false},
	}
	for _, c := range cases {
		err := c.c.Validate(c.kind)
		if c.ok != (err == nil) {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if err != nil && !errors.Is(err, ErrInvalidCapability) {
			t.Errorf("%s: error must wrap ErrInvalidCapability", c.name)
		}
	}
	if ids := remote(nil).SecretIDs(); !slices.Equal(ids, []string{"sec_2"}) {
		t.Fatalf("secret ids: %v", ids)
	}
	if (&MCPRemote{}).EffectiveDeliveryMode() != MCPDeliveryDirect {
		t.Fatalf("empty delivery mode should default to direct")
	}
	if (&MCPRemote{}).IsGatewayProxied() {
		t.Fatalf("empty delivery mode should not be gateway proxied")
	}
	if !(&MCPRemote{DeliveryMode: MCPDeliveryGateway}).IsGatewayProxied() {
		t.Fatalf("gateway delivery mode must be gateway proxied")
	}
}

func TestMCPProxyHelpers(t *testing.T) {
	if MCPProxyMethod("post") != "POST" || MCPProxyMethod("GET") != "GET" || MCPProxyMethod("DELETE") != "DELETE" || MCPProxyMethod("PATCH") != "OTHER" {
		t.Fatalf("unexpected MCPProxyMethod normalization")
	}
	for _, s := range []string{MCPProxyStatusOK, MCPProxyStatusDenied, MCPProxyStatusUpstreamError, MCPProxyStatusFailed, MCPProxyStatusAborted} {
		if !ValidMCPProxyStatus(s) {
			t.Fatalf("expected valid status %s", s)
		}
	}
	if ValidMCPProxyStatus("unknown") {
		t.Fatalf("expected unknown status to be invalid")
	}
	cases := []struct {
		code                     int
		failed, panicked, gone   bool
		wantStatus, wantErrClass string
	}{
		{200, false, false, false, MCPProxyStatusOK, ""},
		{204, false, false, false, MCPProxyStatusOK, ""},
		{401, false, false, false, MCPProxyStatusUpstreamError, MCPProxyErrorAuth},
		{403, false, false, false, MCPProxyStatusUpstreamError, MCPProxyErrorAuth},
		{429, false, false, false, MCPProxyStatusUpstreamError, MCPProxyErrorRateLimited},
		{500, false, false, false, MCPProxyStatusUpstreamError, MCPProxyErrorUpstreamHTTP},
		{502, true, false, false, MCPProxyStatusFailed, MCPProxyErrorUpstreamUnreachable},
		{200, false, true, false, MCPProxyStatusAborted, MCPProxyErrorClientAborted},
		{200, false, false, true, MCPProxyStatusAborted, MCPProxyErrorClientAborted},
	}
	for _, tc := range cases {
		st, ec := MCPProxyOutcome(tc.code, tc.failed, false, tc.panicked, tc.gone)
		if st != tc.wantStatus || ec != tc.wantErrClass {
			t.Fatalf("outcome(%d,%v,%v,%v) = (%s,%s), want (%s,%s)", tc.code, tc.failed, tc.panicked, tc.gone, st, ec, tc.wantStatus, tc.wantErrClass)
		}
	}
}

func TestMCPConfigGatewayWireFormatFailsClosedOnLegacyDecoder(t *testing.T) {
	// 复刻升级前（f9d5b303）控制面使用的旧版解码器结构（不含 delivery_mode 字段）。
	type legacyMCPRemote struct {
		URL       string     `json:"url"`
		Transport string     `json:"transport"`
		Headers   []MCPValue `json:"headers,omitempty"`
	}
	type legacyMCPConfig struct {
		Stdio  *MCPStdio        `json:"stdio,omitempty"`
		Remote *legacyMCPRemote `json:"remote,omitempty"`
	}

	gwCfg := MCPConfig{
		Remote: &MCPRemote{
			URL:          "https://mcp.example.com/mcp",
			Transport:    "streamable_http",
			DeliveryMode: MCPDeliveryGateway,
			Headers:      []MCPValue{{Name: "Authorization", SecretID: "sec_01h00000000000000000000001", Prefix: "Bearer "}},
		},
	}
	rawGW, err := json.Marshal(gwCfg)
	if err != nil {
		t.Fatalf("marshal gateway MCPConfig: %v", err)
	}
	var legacy legacyMCPConfig
	if err := json.Unmarshal(rawGW, &legacy); err == nil {
		t.Fatalf("legacy control-plane decoder MUST fail closed on gateway MCP config, decoded: %+v (raw=%s)", legacy, rawGW)
	}
	var decoded MCPConfig
	if err := json.Unmarshal(rawGW, &decoded); err != nil {
		t.Fatalf("new decoder must unmarshal gateway MCPConfig: %v", err)
	}
	if decoded.Remote == nil || !decoded.Remote.IsGatewayProxied() || decoded.Remote.URL != gwCfg.Remote.URL || len(decoded.Remote.Headers) != 1 {
		t.Fatalf("gateway MCPConfig round-trip mismatch: %+v", decoded.Remote)
	}

	// 直连远程 MCP 必须保持旧版 wire 兼容，滚动升级期间不受影响。
	directCfg := MCPConfig{
		Remote: &MCPRemote{
			URL:          "https://direct.example.com/mcp",
			Transport:    "streamable_http",
			DeliveryMode: MCPDeliveryDirect,
			Headers:      []MCPValue{{Name: "Authorization", SecretID: "sec_01h00000000000000000000001", Prefix: "Bearer "}},
		},
	}
	rawDirect, err := json.Marshal(directCfg)
	if err != nil {
		t.Fatalf("marshal direct MCPConfig: %v", err)
	}
	var legacyDirect legacyMCPRemote
	var legacyWrap struct {
		Stdio  *MCPStdio        `json:"stdio,omitempty"`
		Remote *legacyMCPRemote `json:"remote,omitempty"`
	}
	if err := json.Unmarshal(rawDirect, &legacyWrap); err != nil || legacyWrap.Remote == nil || legacyWrap.Remote.URL != directCfg.Remote.URL {
		t.Fatalf("direct MCPConfig must stay legacy-compatible: err=%v got=%+v", err, legacyWrap)
	}
	_ = legacyDirect
}

func TestMCPProxyMethodAllowedAndOutcome(t *testing.T) {
	methodCases := []struct {
		transport string
		isSSEEP   bool
		method    string
		wantOK    bool
		wantAllow string
	}{
		{"streamable_http", false, "GET", true, "GET, POST, DELETE"},
		{"streamable_http", false, "POST", true, "GET, POST, DELETE"},
		{"streamable_http", false, "DELETE", true, "GET, POST, DELETE"},
		{"streamable_http", false, "PUT", false, "GET, POST, DELETE"},
		{"streamable_http", false, "PATCH", false, "GET, POST, DELETE"},
		{"sse", false, "GET", true, "GET"},
		{"sse", false, "POST", false, "GET"},
		{"sse", false, "DELETE", false, "GET"},
		{"sse", false, "PUT", false, "GET"},
		{"sse", true, "POST", true, "POST"},
		{"sse", true, "GET", false, "POST"},
		{"sse", true, "DELETE", false, "POST"},
		{"sse", true, "PUT", false, "POST"},
	}
	for _, tc := range methodCases {
		ok, allow := MCPProxyMethodAllowed(tc.transport, tc.isSSEEP, tc.method)
		if ok != tc.wantOK || allow != tc.wantAllow {
			t.Fatalf("MCPProxyMethodAllowed(%q, %v, %q) = (%v, %q), want (%v, %q)",
				tc.transport, tc.isSSEEP, tc.method, ok, allow, tc.wantOK, tc.wantAllow)
		}
	}

	outcomeCases := []struct {
		name                                string
		code                                int
		proxyFail, upStream, panicked, gone bool
		wantSt, wantErr                     string
	}{
		{"ok 200", 200, false, false, false, false, MCPProxyStatusOK, ""},
		{"redirect 307", 307, false, false, false, false, MCPProxyStatusUpstreamError, MCPProxyErrorUpstreamHTTP},
		{"upstream mid-stream eof", 200, false, true, true, false, MCPProxyStatusUpstreamError, MCPProxyErrorUpstreamUnreachable},
		{"client canceled", 200, false, true, true, true, MCPProxyStatusAborted, MCPProxyErrorClientAborted},
		{"downstream write abort", 200, false, false, true, false, MCPProxyStatusAborted, MCPProxyErrorClientAborted},
		{"proxy failed", 502, true, false, false, false, MCPProxyStatusFailed, MCPProxyErrorUpstreamUnreachable},
	}
	for _, tc := range outcomeCases {
		st, ec := MCPProxyOutcome(tc.code, tc.proxyFail, tc.upStream, tc.panicked, tc.gone)
		if st != tc.wantSt || ec != tc.wantErr {
			t.Fatalf("%s: got (%q, %q), want (%q, %q)", tc.name, st, ec, tc.wantSt, tc.wantErr)
		}
	}
}
