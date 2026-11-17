package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/pki"
)

// RelayEnvPrefix 是中继的环境变量前缀，例如 OPENGENT_RELAY_LISTEN__HUB 对应 listen.hub。
const RelayEnvPrefix = "OPENGENT_RELAY_"

// Relay 是公网中继 opengent-relay 的配置（D-080；plan-e2b-public-relay.md 第五、六节）。中继运行在平台集群之外，
// 不读取平台的任何其他配置。
type Relay struct {
	Listen RelayListen `koanf:"listen"`
	// ServerName 是期望的 SNI，必须等于平台的 tunnel.server_name。
	ServerName string `koanf:"server_name"`
	// PlatformCAFile 是平台 CA 证书（公开），只用于校验连接器的客户端证书与本中继的证书链。
	PlatformCAFile string `koanf:"platform_ca_file"`
	// PlatformCAFingerprint 是平台 CA 证书 DER 的 SHA-256（与安装命令中的指纹相同），启动时比对 PlatformCAFile。
	PlatformCAFingerprint string `koanf:"platform_ca_fingerprint"`
	// CertFile / KeyFile 是中继证书与私钥（opengent-relay init 生成私钥与 CSR，控制面签发证书）。续期时证书原地替换。
	CertFile string `koanf:"cert_file"`
	KeyFile  string `koanf:"key_file"`
	// AllowCIDRs 非空时只接受这些来源地址段（例如沙箱平台公布的出口地址段）。
	AllowCIDRs []string    `koanf:"allow_cidrs"`
	Limits     RelayLimits `koanf:"limits"`
	Log        Log         `koanf:"log"`
}

// RelayListen 是中继的监听地址：三个服务端口按端口区分上游，connector 只给平台连接器使用，metrics 不对公网开放。
type RelayListen struct {
	// Enroll / Hub / Credential 是沙箱访问注册服务、Tunnel Hub 与凭据代换端点的公网监听地址。
	Enroll     string `koanf:"enroll"`
	Hub        string `koanf:"hub"`
	Credential string `koanf:"credential"`
	// Connector 是平台连接器（Gateway）连入的监听地址。
	Connector string `koanf:"connector"`
	// Metrics 是 Prometheus 指标与健康检查的监听地址，不要对公网开放。
	Metrics string `koanf:"metrics"`
}

// RelayLimits 是中继的限额与超时。沙箱平台常常共用少量出口地址，每个来源 IP 的限额默认偏宽。
type RelayLimits struct {
	// HelloTimeout 是读完 ClientHello 的上限。
	HelloTimeout time.Duration `koanf:"hello_timeout"`
	// MaxHelloBytes 是 ClientHello 检查阶段最多读取的字节数，超过即拒绝。
	MaxHelloBytes int `koanf:"max_hello_bytes"`
	// PerIPRate / PerIPBurst 是每个来源 IP 新建连接的令牌桶（每秒速率与突发量）。
	PerIPRate  float64 `koanf:"per_ip_rate"`
	PerIPBurst int     `koanf:"per_ip_burst"`
	// PerIPConcurrent / MaxConcurrent 是每个来源 IP 与全局的并发连接上限（包括检查中的连接）。
	PerIPConcurrent int `koanf:"per_ip_concurrent"`
	MaxConcurrent   int `koanf:"max_concurrent"`
	// OpenTimeout 是下发 Open 之后等待连接器回连 OpenData 的上限。
	OpenTimeout time.Duration `koanf:"open_timeout"`
	// IdleTimeout 是转发中的连接两个方向都没有数据时的关闭时限；0 表示不限。Hub 连接有 gRPC keepalive（30 秒），不受影响。
	IdleTimeout time.Duration `koanf:"idle_timeout"`
	// DefaultMaxStreams 是连接器未声明 max_streams 时每条会话的数据流上限。
	DefaultMaxStreams int `koanf:"default_max_streams"`
}

var relayDefaults = map[string]any{
	"listen.enroll":              ":8443",
	"listen.hub":                 ":8444",
	"listen.credential":          ":8446",
	"listen.connector":           ":7443",
	"listen.metrics":             "127.0.0.1:9464",
	"cert_file":                  "/var/lib/opengent-relay/relay.pem",
	"key_file":                   "/var/lib/opengent-relay/relay-key.pem",
	"limits.hello_timeout":       "5s",
	"limits.max_hello_bytes":     16 * 1024,
	"limits.per_ip_rate":         50.0,
	"limits.per_ip_burst":        200,
	"limits.per_ip_concurrent":   2000,
	"limits.max_concurrent":      20000,
	"limits.open_timeout":        "10s",
	"limits.idle_timeout":        "10m",
	"limits.default_max_streams": 2048,
	"log.level":                  "info",
	"log.format":                 "json",
}

// LoadRelay 读取中继配置：默认值 < 配置文件 < 环境变量（前缀 OPENGENT_RELAY_）。
func LoadRelay(configFile string) (*Relay, error) {
	var cfg Relay
	err := loadPrefixed(relayDefaults, configFile, RelayEnvPrefix, func(key, value string) (string, any) {
		if key == "allow_cidrs" {
			return key, splitList(value)
		}
		return key, value
	}, &cfg)
	if err != nil {
		return nil, err
	}
	return &cfg, cfg.Validate()
}

// Validate 校验中继配置。证书与 CA 文件的内容在启动时由 relay 包校验。
func (c *Relay) Validate() error {
	var errs []error
	if c.ServerName == "" || strings.ContainsAny(c.ServerName, " /:") {
		errs = append(errs, errors.New("server_name is required and must be the platform's tunnel.server_name (OPENGENT_RELAY_SERVER_NAME)"))
	}
	if c.PlatformCAFile == "" {
		errs = append(errs, errors.New("platform_ca_file is required (OPENGENT_RELAY_PLATFORM_CA_FILE)"))
	}
	if fp := strings.ReplaceAll(c.PlatformCAFingerprint, ":", ""); len(fp) != 64 {
		errs = append(errs, errors.New("platform_ca_fingerprint must be the 64-hex-digit SHA-256 of the platform CA certificate (OPENGENT_RELAY_PLATFORM_CA_FINGERPRINT)"))
	}
	if c.CertFile == "" || c.KeyFile == "" {
		errs = append(errs, errors.New("cert_file and key_file are required"))
	}
	ports := map[string]string{}
	for name, addr := range map[string]string{
		"listen.enroll": c.Listen.Enroll, "listen.hub": c.Listen.Hub, "listen.credential": c.Listen.Credential,
		"listen.connector": c.Listen.Connector, "listen.metrics": c.Listen.Metrics,
	} {
		if addr == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
			continue
		}
		if _, _, err := net.SplitHostPort(addr); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if other, dup := ports[addr]; dup {
			errs = append(errs, fmt.Errorf("%s and %s use the same address %s", name, other, addr))
		}
		ports[addr] = name
	}
	for _, s := range c.AllowCIDRs {
		if _, err := netip.ParsePrefix(s); err != nil {
			errs = append(errs, fmt.Errorf("allow_cidrs: %w", err))
		}
	}
	l := c.Limits
	if l.HelloTimeout <= 0 || l.OpenTimeout <= 0 || l.IdleTimeout < 0 {
		errs = append(errs, errors.New("limits.hello_timeout and limits.open_timeout must be positive, limits.idle_timeout must not be negative"))
	}
	if l.MaxHelloBytes < 1024 || l.MaxHelloBytes > 64*1024 {
		errs = append(errs, errors.New("limits.max_hello_bytes must be between 1024 and 65536"))
	}
	if l.PerIPRate <= 0 || l.PerIPBurst <= 0 || l.PerIPConcurrent <= 0 || l.MaxConcurrent <= 0 || l.DefaultMaxStreams <= 0 {
		errs = append(errs, errors.New("limits.per_ip_rate, per_ip_burst, per_ip_concurrent, max_concurrent and default_max_streams must be positive"))
	}
	return errors.Join(errs...)
}

// AllowedPrefixes 返回解析后的 allow_cidrs（Validate 已保证合法）。
func (c *Relay) AllowedPrefixes() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(c.AllowCIDRs))
	for _, s := range c.AllowCIDRs {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

// GatewayRelay 是 Gateway 内中继连接器的配置（D-080；plan-e2b-public-relay.md 5.2）。peers 为空时不启用。
type GatewayRelay struct {
	// Peers 是要连接的中继。环境变量 OPENGENT_RELAY__PEERS 用逗号分隔多项，每项写作 名称@host:port#SPKI指纹，
	// 例如 hk-1@relay.example.com:7443#3f…；配置文件中写成列表。
	Peers []RelayPeer `koanf:"peers"`
	// ConnectionsPerPeer 是每个副本到每个中继的连接数，默认 2。
	ConnectionsPerPeer int `koanf:"connections_per_peer"`
	// MaxStreams 是每条连接同时承载的数据流上限，默认 2048；超出时拒绝新的沙箱连接。
	MaxStreams int `koanf:"max_streams"`
	// EnrollUpstream 是控制面注册服务的地址（host:port，例如 server:8443），注册流量原样透传（TLS 由注册服务终止）。
	EnrollUpstream string `koanf:"enroll_upstream"`
	// CertTTL 是续期时签发的中继证书有效期，默认 90 天。
	CertTTL time.Duration `koanf:"cert_ttl"`
	// Replica 是本副本在中继日志与指标中的名称，为空时取主机名（Pod 名）。
	Replica string `koanf:"replica"`
	// MetricsListenAddr 非空时在该地址提供连接器的 /metrics（Prometheus），不要对外开放。
	MetricsListenAddr string `koanf:"metrics_listen_addr"`
}

// RelayPeer 是一个中继：名称与 SPKI 指纹必须与中继证书一致（opengent-server relay sign 的输出）。
type RelayPeer struct {
	Name       string `koanf:"name"`
	Addr       string `koanf:"addr"`
	SPKISHA256 string `koanf:"spki_sha256"`
}

// Enabled 表示配置了至少一个中继。
func (r GatewayRelay) Enabled() bool { return len(r.Peers) > 0 }

// parseRelayPeers 解析环境变量中的中继列表（名称@host:port#指纹，逗号分隔）。格式不对的项保留原样交给 validate 报错。
func parseRelayPeers(s string) []map[string]any {
	var out []map[string]any
	for _, item := range splitList(s) {
		name, rest, _ := strings.Cut(item, "@")
		addr, fp, _ := strings.Cut(rest, "#")
		out = append(out, map[string]any{"name": name, "addr": addr, "spki_sha256": fp})
	}
	return out
}

// validate 校验中继连接器配置（只在启用时）。
func (r GatewayRelay) validate(t Tunnel) error {
	if !r.Enabled() {
		return nil
	}
	var errs []error
	names := map[string]bool{}
	for i, p := range r.Peers {
		if !pki.ValidRelayName(p.Name) {
			errs = append(errs, fmt.Errorf("relay.peers[%d].name %q must be lowercase letters, digits and '-' (at most 63)", i, p.Name))
		}
		if names[p.Name] {
			errs = append(errs, fmt.Errorf("relay.peers[%d].name %q is duplicated", i, p.Name))
		}
		names[p.Name] = true
		if _, _, err := net.SplitHostPort(p.Addr); err != nil {
			errs = append(errs, fmt.Errorf("relay.peers[%d].addr must be host:port: %w", i, err))
		}
		if !isHex64(strings.ReplaceAll(p.SPKISHA256, ":", "")) {
			errs = append(errs, fmt.Errorf("relay.peers[%d].spki_sha256 must be the 64-hex-digit SPKI fingerprint printed by opengent-server relay sign", i))
		}
	}
	if r.ConnectionsPerPeer < 1 || r.ConnectionsPerPeer > 16 {
		errs = append(errs, errors.New("relay.connections_per_peer must be between 1 and 16"))
	}
	if r.MaxStreams < 1 || r.MaxStreams > 65535 {
		errs = append(errs, errors.New("relay.max_streams must be between 1 and 65535"))
	}
	if _, _, err := net.SplitHostPort(r.EnrollUpstream); err != nil {
		errs = append(errs, errors.New("relay.enroll_upstream (the control plane's enrollment listener, host:port) is required when relay.peers is set"))
	}
	if r.CertTTL < 24*time.Hour || r.CertTTL > 366*24*time.Hour {
		errs = append(errs, errors.New("relay.cert_ttl must be between 24h and 8784h"))
	}
	if r.MetricsListenAddr != "" {
		if _, _, err := net.SplitHostPort(r.MetricsListenAddr); err != nil {
			errs = append(errs, fmt.Errorf("relay.metrics_listen_addr must be host:port: %w", err))
		}
	}
	if t.HubListenAddr == "" || t.CACertFile == "" || t.CAKeyFile == "" {
		errs = append(errs, errors.New("relay.peers requires tunnel.hub_listen_addr and the platform CA (tunnel.ca_cert_file / tunnel.ca_key_file)"))
	}
	return errors.Join(errs...)
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}
