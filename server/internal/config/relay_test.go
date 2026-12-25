package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testFingerprint = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestLoadRelayDefaultsFileAndEnv(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "relay.yaml")
	if err := os.WriteFile(file, []byte(`
server_name: tunnel.example.com
platform_ca_file: /etc/opengent-relay/platform-ca.pem
platform_ca_fingerprint: `+testFingerprint+`
listen:
  hub: ":9444"
limits:
  per_ip_rate: 5
`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENGENT_RELAY_LISTEN__CREDENTIAL", ":9446")
	t.Setenv("OPENGENT_RELAY_ALLOW_CIDRS", "203.0.113.0/24, 2001:db8::/32")
	t.Setenv("OPENGENT_RELAY_LIMITS__OPEN_TIMEOUT", "3s")
	t.Setenv("OPENGENT_SERVER_NAME", "other.example.com")
	cfg, err := LoadRelay(file)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ServerName != "tunnel.example.com" || cfg.Listen.Hub != ":9444" || cfg.Listen.Credential != ":9446" || cfg.Listen.Enroll != ":8443" {
		t.Fatalf("listen / server name: %+v %q", cfg.Listen, cfg.ServerName)
	}
	if cfg.Limits.PerIPRate != 5 || cfg.Limits.PerIPBurst != 200 || cfg.Limits.OpenTimeout != 3*time.Second || cfg.Limits.HelloTimeout != 5*time.Second {
		t.Fatalf("limits: %+v", cfg.Limits)
	}
	if p := cfg.AllowedPrefixes(); len(p) != 2 || p[0].String() != "203.0.113.0/24" {
		t.Fatalf("allow_cidrs: %v", p)
	}
}

func TestRelayValidate(t *testing.T) {
	base := func() *Relay {
		return &Relay{
			Listen:     RelayListen{Enroll: ":8443", Hub: ":8444", Credential: ":8446", Connector: ":7443", Metrics: "127.0.0.1:9464"},
			ServerName: "tunnel.example.com", PlatformCAFile: "ca.pem", PlatformCAFingerprint: testFingerprint,
			CertFile: "c.pem", KeyFile: "k.pem",
			Limits: RelayLimits{
				HelloTimeout: time.Second, MaxHelloBytes: 16384, PerIPRate: 1, PerIPBurst: 1, PerIPConcurrent: 1,
				MaxConcurrent: 1, OpenTimeout: time.Second, DefaultMaxStreams: 1,
			},
		}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*Relay){
		"server_name":         func(c *Relay) { c.ServerName = "" },
		"fingerprint":         func(c *Relay) { c.PlatformCAFingerprint = "abc" },
		"non_hex_fingerprint": func(c *Relay) { c.PlatformCAFingerprint = strings.Repeat("z", 64) },
		"ca_file":             func(c *Relay) { c.PlatformCAFile = "" },
		"duplicate_port":      func(c *Relay) { c.Listen.Hub = ":8443" },
		"bad_listen":          func(c *Relay) { c.Listen.Connector = "7443" },
		"cidr":                func(c *Relay) { c.AllowCIDRs = []string{"10.0.0.0"} },
		"hello_bytes":         func(c *Relay) { c.Limits.MaxHelloBytes = 10 },
		"open_timeout":        func(c *Relay) { c.Limits.OpenTimeout = 0 },
		"negative_idle":       func(c *Relay) { c.Limits.IdleTimeout = -time.Second },
		"zero_concurrent":     func(c *Relay) { c.Limits.MaxConcurrent = 0 },
	}
	for name, mutate := range cases {
		c := base()
		mutate(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: expected a validation error", name)
		} else if strings.TrimSpace(err.Error()) == "" {
			t.Errorf("%s: empty error", name)
		}
	}
}

func TestLoadGatewayRelayPeers(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")

	cfg, err := LoadGateway("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Relay.Enabled() || cfg.Relay.ConnectionsPerPeer != 2 || cfg.Relay.MaxStreams != 2048 || cfg.Relay.CertTTL != 90*24*time.Hour {
		t.Fatalf("relay defaults: %+v", cfg.Relay)
	}

	t.Setenv("OPENGENT_RELAY__PEERS", "")
	if cfg, err = LoadGateway(""); err != nil || cfg.Relay.Enabled() {
		t.Fatalf("empty peers: %+v %v", cfg, err)
	}

	upper := strings.ToUpper(testFingerprint)
	t.Setenv("OPENGENT_RELAY__PEERS", "hk-1@relay.example.com:7443#"+testFingerprint+", sg-1@[2001:db8::1]:7443#"+upper)
	t.Setenv("OPENGENT_RELAY__ENROLL_UPSTREAM", "server:8443")
	t.Setenv("OPENGENT_RELAY__CONNECTIONS_PER_PEER", "3")
	cfg, err = LoadGateway("")
	if err != nil {
		t.Fatal(err)
	}
	want := []RelayPeer{
		{Name: "hk-1", Addr: "relay.example.com:7443", SPKISHA256: testFingerprint},
		{Name: "sg-1", Addr: "[2001:db8::1]:7443", SPKISHA256: upper},
	}
	if len(cfg.Relay.Peers) != 2 || cfg.Relay.Peers[0] != want[0] || cfg.Relay.Peers[1] != want[1] || cfg.Relay.ConnectionsPerPeer != 3 {
		t.Fatalf("relay peers: %+v", cfg.Relay)
	}
}

func TestLoadGatewayRelayPeersFromFile(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	file := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(file, []byte(`
relay:
  enroll_upstream: server:8443
  peers:
    - name: hk-2
      addr: relay2.example.com:7443
      spki_sha256: `+testFingerprint+`
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadGateway(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Relay.Peers) != 1 || cfg.Relay.Peers[0].Name != "hk-2" {
		t.Fatalf("relay peers from file: %+v", cfg.Relay.Peers)
	}
}

func TestGatewayRelayValidation(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	good := "hk-1@relay.example.com:7443#" + testFingerprint
	for name, env := range map[string]map[string]string{
		"bad name":          {"OPENGENT_RELAY__PEERS": "HK_1@relay.example.com:7443#" + testFingerprint},
		"missing port":      {"OPENGENT_RELAY__PEERS": "hk-1@relay.example.com#" + testFingerprint},
		"short fingerprint": {"OPENGENT_RELAY__PEERS": "hk-1@relay.example.com:7443#abcd"},
		"duplicate name":    {"OPENGENT_RELAY__PEERS": good + "," + good},
		"no enroll":         {"OPENGENT_RELAY__PEERS": good, "OPENGENT_RELAY__ENROLL_UPSTREAM": ""},
		"too many conns":    {"OPENGENT_RELAY__PEERS": good, "OPENGENT_RELAY__CONNECTIONS_PER_PEER": "17"},
		"no hub":            {"OPENGENT_RELAY__PEERS": good, "OPENGENT_TUNNEL__HUB_LISTEN_ADDR": ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OPENGENT_RELAY__ENROLL_UPSTREAM", "server:8443")
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "relay") {
				t.Fatalf("expected a relay validation error, got %v", err)
			}
		})
	}
}
