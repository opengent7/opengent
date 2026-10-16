package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

// NodeEntrypoint 是 Node Agent 入口的环境配置；同名命令行参数仍具有更高优先级。
type NodeEntrypoint struct {
	LogLevel     string
	StateDir     string
	SubnetPool   string
	Egress       string
	EgressImage  string
	EgressDir    string
	EgressVolume string
	HostFirewall string
	Development  bool
}

// LoadNodeEnv 读取 Node Agent 环境配置。defaultEgressImage 随构建版本变化，由入口传入。
func LoadNodeEnv(defaultEgressImage string) NodeEntrypoint {
	return NodeEntrypoint{
		LogLevel:     envValue("OPENGENT_NODE_LOG_LEVEL", "info"),
		StateDir:     "/var/lib/opengent-node",
		Egress:       envValue("OPENGENT_NODE_EGRESS", "proxy"),
		EgressImage:  envValue("OPENGENT_NODE_EGRESS_IMAGE", defaultEgressImage),
		EgressDir:    envValue("OPENGENT_NODE_EGRESS_DIR", "/var/lib/opengent-egress"),
		EgressVolume: envValue("OPENGENT_NODE_EGRESS_VOLUME", ""),
		HostFirewall: envValue("OPENGENT_NODE_HOST_FIREWALL", "nftables"),
		Development:  envValue("OPENGENT_NODE_DEV", "0") == "1",
	}
}

// EgressEntrypoint 是出站代理入口的环境配置；同名命令行参数仍具有更高优先级。
type EgressEntrypoint struct {
	LogLevel       string
	PolicyFile     string
	ListenIP       string
	ProxyIP        string
	Ports          string
	ConnectPort    uint
	DNSPort        uint
	UpstreamDNS    string
	ReloadInterval time.Duration
}

// LoadEgressEnv 读取出站代理环境配置。端口不是 0–65535 的整数时返回错误，不静默回退到默认值。
func LoadEgressEnv() (EgressEntrypoint, error) {
	connectPort, connectErr := envPort("OPENGENT_EGRESS_CONNECT_PORT", 3128)
	dnsPort, dnsErr := envPort("OPENGENT_EGRESS_DNS_PORT", 53)
	return EgressEntrypoint{
		LogLevel:       envValue("OPENGENT_EGRESS_LOG_LEVEL", "info"),
		PolicyFile:     envValue("OPENGENT_EGRESS_POLICY_FILE", "/etc/opengent-egress/policy.json"),
		ListenIP:       envValue("OPENGENT_EGRESS_LISTEN_IP", "0.0.0.0"),
		ProxyIP:        envValue("OPENGENT_EGRESS_PROXY_IP", ""),
		Ports:          envValue("OPENGENT_EGRESS_PORTS", "80,443"),
		ConnectPort:    connectPort,
		DNSPort:        dnsPort,
		UpstreamDNS:    envValue("OPENGENT_EGRESS_UPSTREAM_DNS", ""),
		ReloadInterval: 5 * time.Second,
	}, errors.Join(connectErr, dnsErr)
}

// RuntimeAgentEntrypoint 是实例内 Runtime Agent 的引导配置。
type RuntimeAgentEntrypoint struct {
	LogLevel    string
	PlatformCA  string
	ForwardAddr string
	ControlAddr string
	RuntimeAddr string
	InitSocket  string
	AgentUID    int
}

// LoadRuntimeAgentEnv 读取 Runtime Agent 环境配置。UID 不是非负整数时返回错误。
func LoadRuntimeAgentEnv() (RuntimeAgentEntrypoint, error) {
	uid, err := envUID("OPENGENT_AGENT_UID", 10001)
	return RuntimeAgentEntrypoint{
		LogLevel:    envValue("OPENGENT_LOG_LEVEL", "info"),
		PlatformCA:  envValue("OPENGENT_PLATFORM_CA", ""),
		ForwardAddr: envValue("OPENGENT_FORWARD_ADDR", ":7443"),
		ControlAddr: envValue("OPENGENT_CONTROL_ADDR", ":7444"),
		RuntimeAddr: envValue("OPENGENT_RUNTIME_ADDR", "127.0.0.1:3773"),
		InitSocket:  envValue("OPENGENT_INIT_SOCKET", "/run/opengent/init.sock"),
		AgentUID:    uid,
	}, err
}

// OGInitEntrypoint 是实例 init 进程自身的配置。传给子进程的完整环境仍由入口按白名单组装。
type OGInitEntrypoint struct {
	LogLevel        string
	T3Bin           string
	RuntimeAgentBin string
}

// LoadOGInitEnv 读取 og-init 环境配置。
func LoadOGInitEnv() OGInitEntrypoint {
	return OGInitEntrypoint{
		LogLevel:        envValue("OPENGENT_LOG_LEVEL", "info"),
		T3Bin:           envValue("OPENGENT_T3_BIN", "/usr/local/bin/t3"),
		RuntimeAgentBin: envValue("OPENGENT_RUNTIME_AGENT_BIN", "/opt/opengent/runtime/runtime-agent"),
	}
}

// OGCTLEntrypoint 是命令行客户端的环境配置。
type OGCTLEntrypoint struct {
	BaseURL string
	APIKey  string
	Tenant  string
}

// LoadOGCTLEnv 读取 ogctl 环境配置。
func LoadOGCTLEnv() OGCTLEntrypoint {
	return OGCTLEntrypoint{
		BaseURL: envValue("OPENGENT_BASE_URL", "http://localhost:8080"),
		APIKey:  envValue("OPENGENT_API_KEY", ""),
		Tenant:  envValue("OPENGENT_TENANT", ""),
	}
}

func envValue(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envPort(key string, fallback uint) (uint, error) {
	raw := envValue(key, strconv.FormatUint(uint64(fallback), 10))
	value, err := strconv.ParseUint(raw, 10, 16)
	if err != nil {
		return fallback, fmt.Errorf("%s=%q is not a port number (0-65535)", key, raw)
	}
	return uint(value), nil
}

func envUID(key string, fallback int) (int, error) {
	raw := envValue(key, strconv.Itoa(fallback))
	value, err := strconv.ParseUint(raw, 10, 31)
	if err != nil {
		return fallback, fmt.Errorf("%s=%q is not a non-negative user ID", key, raw)
	}
	return int(value), nil
}
