package config

import (
	"strings"
	"testing"
	"time"
)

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
