package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadNodeEnv(t *testing.T) {
	t.Setenv("OPENGENT_NODE_LOG_LEVEL", "debug")
	t.Setenv("OPENGENT_NODE_EGRESS", "open")
	t.Setenv("OPENGENT_NODE_EGRESS_IMAGE", "registry.test/egress:v1")
	t.Setenv("OPENGENT_NODE_EGRESS_DIR", "/tmp/egress")
	t.Setenv("OPENGENT_NODE_EGRESS_VOLUME", "egress-data")
	t.Setenv("OPENGENT_NODE_HOST_FIREWALL", "off")
	t.Setenv("OPENGENT_NODE_DEV", "1")

	cfg, err := LoadNodeEnv("registry.test/egress:default")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentPackageConnectTimeout != DefaultAgentPackageConnectTimeout || cfg.AgentPackageHeaderTimeout != DefaultAgentPackageHeaderTimeout {
		t.Fatalf("default package timeouts: %+v", cfg)
	}
	if cfg.AgentPackageReverify {
		t.Fatal("re-verification must default to off (item 266)")
	}
	if cfg.LogLevel != "debug" || cfg.StateDir != "/var/lib/opengent-node" || cfg.Egress != "open" ||
		cfg.EgressImage != "registry.test/egress:v1" || cfg.EgressDir != "/tmp/egress" ||
		cfg.EgressVolume != "egress-data" || cfg.HostFirewall != "off" || !cfg.Development {
		t.Fatalf("node config: %+v", cfg)
	}
}

func TestLoadNodeEnvPackageTimeouts(t *testing.T) {
	t.Setenv("OPENGENT_NODE_AGENT_PACKAGE_CONNECT_TIMEOUT", "5s")
	t.Setenv("OPENGENT_NODE_AGENT_PACKAGE_HEADER_TIMEOUT", "1m")
	cfg, err := LoadNodeEnv("")
	if err != nil || cfg.AgentPackageConnectTimeout != 5*time.Second || cfg.AgentPackageHeaderTimeout != time.Minute {
		t.Fatalf("package timeouts: %+v, err %v", cfg, err)
	}
	for _, v := range []string{"10", "-1s", "0s", "soon"} {
		t.Setenv("OPENGENT_NODE_AGENT_PACKAGE_HEADER_TIMEOUT", v)
		if _, err := LoadNodeEnv(""); err == nil || !strings.Contains(err.Error(), "OPENGENT_NODE_AGENT_PACKAGE_HEADER_TIMEOUT") {
			t.Fatalf("LoadNodeEnv(%q) error = %v", v, err)
		}
	}
}

func TestLoadNodeEnvPackageReverify(t *testing.T) {
	t.Setenv("OPENGENT_NODE_AGENT_PACKAGE_REVERIFY", "1")
	cfg, err := LoadNodeEnv("")
	if err != nil || !cfg.AgentPackageReverify {
		t.Fatalf("reverify: %+v, err %v", cfg, err)
	}
}

func TestLoadEgressEnv(t *testing.T) {
	t.Setenv("OPENGENT_EGRESS_POLICY_FILE", "/tmp/policy.json")
	t.Setenv("OPENGENT_EGRESS_LISTEN_IP", "127.0.0.1")
	t.Setenv("OPENGENT_EGRESS_PROXY_IP", "auto")
	t.Setenv("OPENGENT_EGRESS_PORTS", "443,8443")
	t.Setenv("OPENGENT_EGRESS_CONNECT_PORT", "8080")
	t.Setenv("OPENGENT_EGRESS_UPSTREAM_DNS", "1.1.1.1:53")

	cfg, err := LoadEgressEnv()
	if err != nil || cfg.PolicyFile != "/tmp/policy.json" || cfg.ListenIP != "127.0.0.1" || cfg.ProxyIP != "auto" ||
		cfg.Ports != "443,8443" || cfg.ConnectPort != 8080 || cfg.DNSPort != 53 ||
		cfg.UpstreamDNS != "1.1.1.1:53" || cfg.ReloadInterval != DefaultEgressReloadInterval {
		t.Fatalf("egress config: %+v, err %v", cfg, err)
	}
	t.Setenv("OPENGENT_EGRESS_RELOAD_INTERVAL", "500ms")
	if cfg, err = LoadEgressEnv(); err != nil || cfg.ReloadInterval != 500*time.Millisecond {
		t.Fatalf("egress custom reload interval: %+v, err %v", cfg, err)
	}
}

func TestLoadEntrypointEnvRejectsInvalidNumbers(t *testing.T) {
	for _, tt := range []struct{ key, value string }{
		{"OPENGENT_EGRESS_DNS_PORT", "invalid"},
		{"OPENGENT_EGRESS_DNS_PORT", "70000"},
		{"OPENGENT_EGRESS_CONNECT_PORT", "-1"},
	} {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			t.Setenv(tt.key, tt.value)
			if _, err := LoadEgressEnv(); err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("LoadEgressEnv() error = %v, want error naming %s", err, tt.key)
			}
		})
	}
	for _, value := range []string{"invalid", "-1", "4294967296"} {
		t.Run("OPENGENT_AGENT_UID="+value, func(t *testing.T) {
			t.Setenv("OPENGENT_AGENT_UID", value)
			if _, err := LoadRuntimeAgentEnv(); err == nil || !strings.Contains(err.Error(), "OPENGENT_AGENT_UID") {
				t.Fatalf("LoadRuntimeAgentEnv() error = %v", err)
			}
		})
	}
}

func TestLoadRuntimeEntrypointEnv(t *testing.T) {
	t.Setenv("OPENGENT_LOG_LEVEL", "warn")
	t.Setenv("OPENGENT_PLATFORM_CA", "pem")
	t.Setenv("OPENGENT_FORWARD_ADDR", ":17443")
	t.Setenv("OPENGENT_CONTROL_ADDR", ":17444")
	t.Setenv("OPENGENT_RUNTIME_ADDR", "127.0.0.1:13773")
	t.Setenv("OPENGENT_INIT_SOCKET", "/tmp/init.sock")
	t.Setenv("OPENGENT_AGENT_UID", "20002")
	t.Setenv("OPENGENT_T3_BIN", "/opt/t3")
	t.Setenv("OPENGENT_RUNTIME_AGENT_BIN", "/opt/runtime-agent")

	runtime, err := LoadRuntimeAgentEnv()
	if err != nil || runtime.LogLevel != "warn" || runtime.PlatformCA != "pem" || runtime.ForwardAddr != ":17443" ||
		runtime.ControlAddr != ":17444" || runtime.RuntimeAddr != "127.0.0.1:13773" ||
		runtime.InitSocket != "/tmp/init.sock" || runtime.AgentUID != 20002 {
		t.Fatalf("runtime-agent config: %+v, err %v", runtime, err)
	}
	init, err := LoadOGInitEnv()
	if err != nil || init.LogLevel != "warn" || init.T3Bin != "/opt/t3" || init.RuntimeAgentBin != "/opt/runtime-agent" ||
		init.AgentUID != 20002 || init.AgentGID != 20002 || init.RuntimeUID != 10002 || init.T3Port != 3773 {
		t.Fatalf("og-init config: %+v, err %v", init, err)
	}
}

func TestLoadOGInitEnvPerInstanceIdentity(t *testing.T) {
	t.Setenv("OPENGENT_AGENT_UID", "200010")
	t.Setenv("OPENGENT_RUNTIME_UID", "200011")
	t.Setenv("OPENGENT_T3_PORT", "40002")
	c, err := LoadOGInitEnv()
	if err != nil || c.AgentUID != 200010 || c.AgentGID != 200010 || c.RuntimeUID != 200011 || c.RuntimeGID != 200011 || c.T3Port != 40002 {
		t.Fatalf("og-init config: %+v, err %v", c, err)
	}
	t.Setenv("OPENGENT_RUNTIME_UID", "200010")
	if _, err := LoadOGInitEnv(); err == nil {
		t.Fatal("agent and og-runtime must differ")
	}
	t.Setenv("OPENGENT_RUNTIME_UID", "200011")
	t.Setenv("OPENGENT_T3_PORT", "70000")
	if _, err := LoadOGInitEnv(); err == nil {
		t.Fatal("the T3 port must be a TCP port")
	}
}

func TestLoadOGCTLEnv(t *testing.T) {
	t.Setenv("OPENGENT_BASE_URL", "https://platform.test/")
	t.Setenv("OPENGENT_API_KEY", "token")
	t.Setenv("OPENGENT_PLATFORM_TOKEN", "ogt_platform")
	t.Setenv("OPENGENT_TENANT_TOKEN", "ogsa_tenant")
	t.Setenv("OPENGENT_TENANT", "tenant")
	cfg := LoadOGCTLEnv()
	if cfg.BaseURL != "https://platform.test/" || cfg.APIKey != "token" ||
		cfg.PlatformToken != "ogt_platform" || cfg.TenantToken != "ogsa_tenant" || cfg.Tenant != "tenant" {
		t.Fatalf("ogctl config: %+v", cfg)
	}
}

func TestLoadOperatorEnvBuilds(t *testing.T) {
	for env, want := range map[string]OperatorBuilds{
		"": OperatorBuildsAuto, "1": OperatorBuildsOn, "true": OperatorBuildsOn, "0": OperatorBuildsOff, "false": OperatorBuildsOff, "maybe": OperatorBuildsAuto,
	} {
		t.Setenv("OPENGENT_OPERATOR_BUILDS_ENABLED", env)
		cfg, err := LoadOperatorEnv()
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Builds; got != want {
			t.Errorf("OPENGENT_OPERATOR_BUILDS_ENABLED=%q: got %q, want %q", env, got, want)
		}
	}
}

func TestLoadOperatorEnvScheduleTimeout(t *testing.T) {
	cfg, err := LoadOperatorEnv()
	if err != nil || cfg.ScheduleTimeout != 10*time.Minute {
		t.Fatalf("default: %v %v", cfg.ScheduleTimeout, err)
	}
	t.Setenv("OPENGENT_OPERATOR_SCHEDULE_TIMEOUT", "3m")
	if cfg, err = LoadOperatorEnv(); err != nil || cfg.ScheduleTimeout != 3*time.Minute {
		t.Fatalf("3m: %v %v", cfg.ScheduleTimeout, err)
	}
	t.Setenv("OPENGENT_OPERATOR_SCHEDULE_TIMEOUT", "soon")
	if _, err = LoadOperatorEnv(); err == nil {
		t.Fatal("an invalid duration must be rejected")
	}
}

func TestLoadOperatorEnvL1UserNamespaces(t *testing.T) {
	cfg, err := LoadOperatorEnv()
	if err != nil || cfg.L1UserNamespaces {
		t.Fatalf("default L1UserNamespaces = (%v, %v), want false", cfg.L1UserNamespaces, err)
	}
	t.Setenv("OPENGENT_OPERATOR_L1_USER_NAMESPACES", "1")
	cfg, err = LoadOperatorEnv()
	if err != nil || !cfg.L1UserNamespaces {
		t.Fatalf("OPENGENT_OPERATOR_L1_USER_NAMESPACES=1 = (%v, %v), want true", cfg.L1UserNamespaces, err)
	}
}
