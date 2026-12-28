package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoadServerFromEnv(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_HTTP__ADDR", ":9999")
	t.Setenv("OPENGENT_LOG__LEVEL", "debug")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.Addr != ":9999" || cfg.Log.Level != "debug" || cfg.Database.URL == "" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.HTTP.ShutdownTimeout != 20*time.Second || !cfg.Database.MigrateOnStart {
		t.Fatalf("defaults not applied: %+v", cfg)
	}
	if cfg.ModelGateway.AttemptUnknownAfter != time.Hour {
		t.Fatalf("model gateway defaults not applied: %+v", cfg.ModelGateway)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__ATTEMPT_UNKNOWN_AFTER", "4m")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "attempt_unknown_after") {
		t.Fatalf("short attempt unknown threshold must be rejected: %v", err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__ATTEMPT_UNKNOWN_AFTER", "15m")
	cfg, err = LoadServer("")
	if err != nil || cfg.ModelGateway.AttemptUnknownAfter != 15*time.Minute {
		t.Fatalf("configured attempt unknown threshold: %+v, %v", cfg.ModelGateway, err)
	}
}

func TestSandboxSessionRestartConfig(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Sandbox
	if s.E2BSessionCap != 24*time.Hour || s.SessionRestartWindow != 30*time.Minute || s.SessionForceMargin != 5*time.Minute ||
		s.SessionIdleQuiet != 10*time.Minute || s.SessionRestartJitter != 10*time.Minute || s.SessionMaxRestarts != 5 {
		t.Fatalf("session restart defaults: %+v", s)
	}
	for _, tc := range []struct{ key, value, want string }{
		{"OPENGENT_SANDBOX__SESSION_FORCE_MARGIN", "30s", "session_force_margin"},
		{"OPENGENT_SANDBOX__SESSION_RESTART_WINDOW", "15m", "session_restart_window"},
		{"OPENGENT_SANDBOX__SESSION_IDLE_QUIET", "-1m", "session_idle_quiet"},
		{"OPENGENT_SANDBOX__SESSION_MAX_RESTARTS", "0", "session_max_restarts"},
		{"OPENGENT_SANDBOX__E2B_SESSION_CAP", "20m", "e2b_session_cap"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s=%s must be rejected: %v", tc.key, tc.value, err)
			}
		})
	}
	t.Setenv("OPENGENT_SANDBOX__E2B_SESSION_CAP", "0")
	t.Setenv("OPENGENT_SANDBOX__SESSION_RESTART_WINDOW", "1h")
	if cfg, err = LoadServer(""); err != nil || cfg.Sandbox.E2BSessionCap != 0 || cfg.Sandbox.SessionRestartWindow != time.Hour {
		t.Fatalf("no E2B cap and a longer window: %+v, %v", cfg.Sandbox, err)
	}
}

func TestGatewayValidateRequiresShutdownTimeout(t *testing.T) {
	c := Gateway{
		Mode:     ModeProduction,
		HTTP:     GatewayHTTP{ShutdownTimeout: 0},
		Database: Database{URL: "postgres://u:p@localhost/db", MaxConns: 1}, //nolint:gosec // 测试用连接串
	}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "http.shutdown_timeout") {
		t.Fatalf("expected shutdown timeout validation error, got %v", err)
	}
}

func TestLoadGatewayDefaultsMatchServerEnvironment(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	cfg, err := LoadGateway("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.EnvDomain != serverDefaults["http.env_domain"] || cfg.HTTP.PublicScheme != "https" || cfg.HTTP.ShutdownTimeout != 20*time.Second {
		t.Fatalf("gateway defaults: %+v", cfg.HTTP)
	}
}

func TestLoadServerRequiresDatabaseURL(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "")
	if _, err := LoadServer(""); err == nil {
		t.Fatal("expected validation error")
	}
}

func TestLoadServerAuthSettings(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_HTTP__TRUSTED_PROXIES", "10.0.0.0/8, 192.168.1.10")
	t.Setenv("OPENGENT_AUTH__SIGNING_KEY", "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.HTTP.TrustedProxies) != 2 || cfg.HTTP.TrustedProxies[1] != "192.168.1.10" {
		t.Fatalf("trusted proxies: %v", cfg.HTTP.TrustedProxies)
	}
	if seed, err := cfg.Auth.SigningKeySeed(); err != nil || len(seed) != 32 || seed[31] != 31 {
		t.Fatalf("seed: %v %v", seed, err)
	}
	if cfg.Auth.AccessTokenTTL != 15*time.Minute || cfg.Auth.RefreshTokenTTL != 30*24*time.Hour {
		t.Fatalf("token ttl defaults: %+v", cfg.Auth)
	}
}

func TestLoadServerRejectsInvalidAuthSettings(t *testing.T) {
	cases := map[string]string{
		"OPENGENT_AUTH__SIGNING_KEY":      "dG9vLXNob3J0",
		"OPENGENT_HTTP__TRUSTED_PROXIES":  "not-an-ip",
		"OPENGENT_AUTH__ACCESS_TOKEN_TTL": "0s",
	}
	for key, value := range cases {
		t.Run(key, func(t *testing.T) {
			t.Setenv("OPENGENT_MODE", "development")
			t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
			t.Setenv(key, value)
			if _, err := LoadServer(""); err == nil {
				t.Fatalf("%s=%s must be rejected", key, value)
			}
		})
	}
}

func TestLoadServerProductionMode(t *testing.T) {
	const key = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
	cases := []struct {
		name    string
		env     map[string]string
		wantErr bool
	}{
		{"default mode is production and requires signing key", map[string]string{
			"OPENGENT_BOOTSTRAP__INITIAL_PASSWORD_FILE": "/tmp/pw",
		}, true},
		{"production requires a way to deliver the initial password", map[string]string{
			"OPENGENT_AUTH__SIGNING_KEY": key,
		}, true},
		{"production with password file", map[string]string{
			"OPENGENT_AUTH__SIGNING_KEY": key, "OPENGENT_BOOTSTRAP__INITIAL_PASSWORD_FILE": "/tmp/pw",
		}, false},
		{"production with fixed admin password", map[string]string{
			"OPENGENT_AUTH__SIGNING_KEY": key, "OPENGENT_BOOTSTRAP__ADMIN_PASSWORD": "a-strong-password",
		}, false},
		{"production rejects an empty app role", map[string]string{
			"OPENGENT_AUTH__SIGNING_KEY": key, "OPENGENT_BOOTSTRAP__INITIAL_PASSWORD_FILE": "/tmp/pw", "OPENGENT_DATABASE__APP_ROLE": "",
		}, true},
		{"production rejects unsandboxed multi-tenant builds", map[string]string{
			"OPENGENT_AUTH__SIGNING_KEY": key, "OPENGENT_BOOTSTRAP__INITIAL_PASSWORD_FILE": "/tmp/pw",
			"OPENGENT_IMAGE_BUILD__ENABLED": "true", "OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS": "false",
		}, true},
		{"production allows unsandboxed single-tenant builds", map[string]string{
			"OPENGENT_AUTH__SIGNING_KEY": key, "OPENGENT_BOOTSTRAP__INITIAL_PASSWORD_FILE": "/tmp/pw",
			"OPENGENT_IMAGE_BUILD__ENABLED": "true", "OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS": "false",
			"OPENGENT_IMAGE_BUILD__ALLOW_TENANT_BUILDERS": "true",
		}, false},
		{"development allows an empty app role and unsandboxed builds", map[string]string{
			"OPENGENT_MODE": "development", "OPENGENT_DATABASE__APP_ROLE": "",
			"OPENGENT_IMAGE_BUILD__ENABLED": "true", "OPENGENT_IMAGE_BUILD__REQUIRE_SANDBOXED_BUILDERS": "false",
		}, false},
		{"development allows ephemeral key and logged password", map[string]string{
			"OPENGENT_MODE": "development",
		}, false},
		{"unknown mode", map[string]string{
			"OPENGENT_MODE": "staging", "OPENGENT_AUTH__SIGNING_KEY": key, "OPENGENT_BOOTSTRAP__INITIAL_PASSWORD_FILE": "/tmp/pw",
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := LoadServer("")
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && tc.env["OPENGENT_MODE"] == "" && cfg.Mode != ModeProduction {
				t.Fatalf("default mode = %q", cfg.Mode)
			}
		})
	}
}

func TestValidateNativeRedirectURI(t *testing.T) {
	for raw, ok := range map[string]bool{
		"opengent://auth/callback":        true,
		"http://127.0.0.1:53682/callback": true,
		"http://[::1]:53682/callback":     true,
		"https://opengent.example.com/cb": false,
		"http://example.com/cb":           false,
		"opengent://auth/callback?x=1":    false,
		"opengent://auth/callback#x":      false,
		"/relative":                       false,
	} {
		if err := validateNativeRedirectURI(raw); (err == nil) != ok {
			t.Errorf("%q: err=%v, want ok=%v", raw, err, ok)
		}
	}
}

func TestGatewayDownloadsDirFromEnv(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	t.Setenv("OPENGENT_HTTP__DOWNLOADS_DIR", "")
	cfg, err := LoadGateway("")
	if err != nil || cfg.HTTP.DownloadsDir != "" {
		t.Fatalf("disabled default: %v, %v", cfg, err)
	}
	t.Setenv("OPENGENT_HTTP__DOWNLOADS_DIR", "/srv/opengent/downloads")
	cfg, err = LoadGateway("")
	if err != nil || cfg.HTTP.DownloadsDir != "/srv/opengent/downloads" {
		t.Fatalf("downloads_dir: %v, %v", cfg, err)
	}
}

func TestGatewayCacheValidation(t *testing.T) {
	base := func() Gateway {
		return Gateway{
			Mode: ModeProduction, HTTP: GatewayHTTP{ShutdownTimeout: time.Second},
			Database: Database{URL: "postgres://u:p@localhost/db", MaxConns: 1, AppRole: "opengent_app"}, //nolint:gosec // 测试用连接串
		}
	}
	cases := []struct {
		name    string
		mutate  func(*Gateway)
		wantErr string
	}{
		{"memory by default", func(*Gateway) {}, ""},
		{"redis with an advertised address", func(g *Gateway) {
			g.Cache = Cache{Driver: "redis", RedisURL: "redis://redis:6379/0"}
			g.Tunnel.HubListenAddr = "0.0.0.0:8444"
			g.Tunnel.ControlListenAddr, g.Tunnel.ControlAdvertiseAddr = "0.0.0.0:8445", "10.42.0.17:8445"
			g.Tunnel.CACertFile, g.Tunnel.CAKeyFile = "ca.pem", "ca.key"
		}, ""},
		{"redis without a url", func(g *Gateway) {
			g.Cache = Cache{Driver: "redis"}
			g.Tunnel.ControlListenAddr, g.Tunnel.ControlAdvertiseAddr = "0.0.0.0:8445", "10.42.0.17:8445"
			g.Tunnel.CACertFile, g.Tunnel.CAKeyFile = "ca.pem", "ca.key"
		}, "cache.redis_url"},
		{"redis without an advertised address", func(g *Gateway) {
			g.Cache = Cache{Driver: "redis", RedisURL: "redis://redis:6379/0"}
		}, "tunnel.control_advertise_addr"},
		{"bad advertised address", func(g *Gateway) { g.Tunnel.ControlAdvertiseAddr = "10.42.0.17" }, "host:port"},
		{"unknown driver", func(g *Gateway) { g.Cache.Driver = "memcached" }, "cache.driver"},
		{"production without an app role", func(g *Gateway) { g.Database.AppRole = "" }, "database.app_role"},
		{"development without an app role", func(g *Gateway) { g.Mode, g.Database.AppRole = ModeDevelopment, "" }, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := base()
			c.mutate(&g)
			err := g.Validate()
			if c.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("got %v, want an error mentioning %s", err, c.wantErr)
			}
		})
	}
}

func TestServerCacheAndAuthRateLimitValidation(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.LoginEmailRateLimit != 20 || cfg.Registry.TokenRateLimit != 300 || cfg.Registry.TokenAuthFailureLimit != 20 {
		t.Fatalf("unexpected defaults: auth=%+v registry=%+v", cfg.Auth, cfg.Registry)
	}
	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"redis driver valid", map[string]string{"OPENGENT_CACHE__DRIVER": "redis", "OPENGENT_CACHE__REDIS_URL": "redis://redis:6379/0"}, ""},
		{"redis missing url", map[string]string{"OPENGENT_CACHE__DRIVER": "redis"}, "cache.redis_url"},
		{"unknown cache driver", map[string]string{"OPENGENT_CACHE__DRIVER": "memcached"}, "cache.driver"},
		{"negative login email rate limit", map[string]string{"OPENGENT_AUTH__LOGIN_EMAIL_RATE_LIMIT": "-1"}, "auth: lockout and rate limit"},
		{"negative registry token rate limit", map[string]string{"OPENGENT_REGISTRY__TOKEN_RATE_LIMIT": "-1"}, "registry.token_rate_limit"},
		{"negative registry fail limit", map[string]string{"OPENGENT_REGISTRY__TOKEN_AUTH_FAILURE_LIMIT": "-1"}, "registry.token_auth_failure_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := LoadServer("")
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("got %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestGatewayModelGatewaySwitch(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	cfg, err := LoadGateway("")
	if err != nil || cfg.ModelGateway.Enabled || cfg.ModelGateway.MaxRequestBytes != 128<<20 || cfg.ModelGateway.RequestReadTimeout != time.Minute {
		t.Fatalf("defaults: %+v, %v", cfg.ModelGateway, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__ENABLED", "true")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "tunnel.credential_listen_addr") {
		t.Fatalf("enabled without the credential listener: %v", err)
	}
	t.Setenv("OPENGENT_TUNNEL__CREDENTIAL_LISTEN_ADDR", ":8446")
	t.Setenv("OPENGENT_MODEL_GATEWAY__MAX_REQUEST_BYTES", "1048576")
	cfg, err = LoadGateway("")
	if err != nil || !cfg.ModelGateway.Enabled || cfg.ModelGateway.MaxRequestBytes != 1<<20 {
		t.Fatalf("enabled: %+v, %v", cfg.ModelGateway, err)
	}
	if cfg.ModelGateway.MaxAttempts != 3 || cfg.ModelGateway.AffinityTTL != time.Hour || cfg.ModelGateway.AccountMaxConcurrency != 0 ||
		cfg.ModelGateway.ContinuationTTL != 7*24*time.Hour {
		t.Fatalf("routing defaults: %+v", cfg.ModelGateway)
	}
	for _, bad := range []string{"30m", "721h"} {
		t.Setenv("OPENGENT_MODEL_GATEWAY__CONTINUATION_TTL", bad)
		if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "model_gateway.continuation_ttl") {
			t.Fatalf("continuation_ttl %s: %v", bad, err)
		}
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__CONTINUATION_TTL", "720h")
	if cfg, err := LoadGateway(""); err != nil || cfg.ModelGateway.ContinuationTTL != 720*time.Hour {
		t.Fatalf("continuation_ttl 720h: %v", err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__MAX_ATTEMPTS", "0")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "model_gateway.max_attempts") {
		t.Fatalf("zero attempts: %v", err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__MAX_ATTEMPTS", "2")
	t.Setenv("OPENGENT_MODEL_GATEWAY__REQUEST_READ_TIMEOUT", "0s")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "model_gateway.max_request_bytes") {
		t.Fatalf("zero read timeout: %v", err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__REQUEST_READ_TIMEOUT", "60s")
	if cfg.ModelGateway.MetricsListenAddr != "" {
		t.Fatalf("metrics listener is off by default: %q", cfg.ModelGateway.MetricsListenAddr)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__METRICS_LISTEN_ADDR", "9464")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "model_gateway.metrics_listen_addr") {
		t.Fatalf("metrics address without a port: %v", err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__METRICS_LISTEN_ADDR", "0.0.0.0:9464")
	if cfg, err := LoadGateway(""); err != nil || cfg.ModelGateway.MetricsListenAddr != "0.0.0.0:9464" {
		t.Fatalf("metrics address: %+v, %v", cfg.ModelGateway, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__ENABLED", "false")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "metrics_listen_addr requires model_gateway.enabled") {
		t.Fatalf("metrics address with the model gateway off: %v", err)
	}
}

func TestGatewayHTTPTrustedProxies(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	t.Setenv("OPENGENT_HTTP__TRUSTED_PROXIES", "163.61.30.153, 10.0.0.0/8")
	cfg, err := LoadGateway("")
	if err != nil {
		t.Fatalf("valid http.trusted_proxies: %v", err)
	}
	if len(cfg.HTTP.TrustedProxies) != 2 || cfg.HTTP.TrustedProxies[0] != "163.61.30.153" || cfg.HTTP.TrustedProxies[1] != "10.0.0.0/8" {
		t.Fatalf("unexpected http.trusted_proxies: %v", cfg.HTTP.TrustedProxies)
	}
	t.Setenv("OPENGENT_HTTP__TRUSTED_PROXIES", "163.61.30.153,not-an-ip")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "http.trusted_proxies") {
		t.Fatalf("invalid http.trusted_proxies must be rejected: %v", err)
	}
}

func TestLoadServerRelayEntry(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	cfg, err := LoadServer("")
	if err != nil || cfg.Tunnel.RelayEntry.Enabled() {
		t.Fatalf("the relay entry is off by default: %+v, %v", cfg.Tunnel.RelayEntry, err)
	}
	t.Setenv("OPENGENT_TUNNEL__RELAY_ENTRY__ENROLL_ADDR", "relay.example.com:8443")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "must both be set") {
		t.Fatalf("enroll without hub must be rejected: %v", err)
	}
	t.Setenv("OPENGENT_TUNNEL__RELAY_ENTRY__HUB_ADDR", "relay.example.com:8444")
	cfg, err = LoadServer("")
	if err != nil || cfg.Tunnel.RelayEntry.HubAddr != "relay.example.com:8444" {
		t.Fatalf("relay entry from env: %+v, %v", cfg.Tunnel.RelayEntry, err)
	}
	t.Setenv("OPENGENT_TUNNEL__RELAY_ENTRY__CREDENTIAL_ADDR", "relay.example.com:8446")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "requires tunnel.credential_public_addr") {
		t.Fatalf("a relay credential address without the credential endpoint must be rejected: %v", err)
	}
	t.Setenv("OPENGENT_TUNNEL__CREDENTIAL_PUBLIC_ADDR", "tunnel.example.com:8446")
	if _, err := LoadServer(""); err != nil {
		t.Fatalf("complete relay entry: %v", err)
	}
	t.Setenv("OPENGENT_TUNNEL__RELAY_ENTRY__CREDENTIAL_ADDR", "")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "credential_addr is required") {
		t.Fatalf("missing relay credential address must be rejected: %v", err)
	}
	t.Setenv("OPENGENT_TUNNEL__RELAY_ENTRY__CREDENTIAL_ADDR", "relay.example.com")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "must be host:port") {
		t.Fatalf("relay address without port must be rejected: %v", err)
	}
}

func TestLoadServerRegistry(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://x")
	t.Setenv("OPENGENT_REGISTRY__ENABLED", "true")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "registry.host") {
		t.Fatalf("missing host: %v", err)
	}
	t.Setenv("OPENGENT_REGISTRY__HOST", "registry.example.com")
	t.Setenv("OPENGENT_REGISTRY__TOKEN_KEY_FILE", "/k")
	t.Setenv("OPENGENT_REGISTRY__TOKEN_CERT_FILE", "/c")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Registry
	if r.Namespace != "opengent" || r.Service != "opengent-registry" || r.PullTokenTTL != 10*time.Minute || r.RobotTTL != 60*24*time.Hour {
		t.Fatalf("defaults: %+v", r)
	}
	t.Setenv("OPENGENT_REGISTRY__NAMESPACE", "Bad")
	if _, err := LoadServer(""); err == nil {
		t.Fatal("bad namespace accepted")
	}
}

func TestValidateModelPublicURL(t *testing.T) {
	reserved := []string{"https://opengent.example.com", "t3code://app"}
	for raw, ok := range map[string]bool{
		"https://models.example.com":             true,
		"https://models.example.com/":            true,
		"https://models.example.com:8443":        true,
		"http://models.example.com":              false,
		"https://models.example.com/v1":          false,
		"https://u:p@models.example.com":         false,
		"https://models.example.com?x=1":         false,
		"ftp://models.example.com":               false,
		"https://opengent.example.com":           false,
		"https://OPENGENT.example.com:443":       false,
		"https://ins_x.env.example.com":          false,
		"https://env.example.com":                false,
		"https://8080-ins_x.preview.example.com": false,
	} {
		err := validateModelPublicURL(raw, false, "env.example.com", "preview.example.com", reserved)
		if (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if err := validateModelPublicURL("http://models.localhost:8080", true, "env.localhost", "", nil); err != nil {
		t.Fatalf("http is allowed in development mode: %v", err)
	}
}

func TestGatewayModelKeyEntryConfig(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	t.Setenv("OPENGENT_HTTP__ADDR", ":8080")
	t.Setenv("OPENGENT_HTTP__CONTROL_PLANE_URL", "http://server:8081")
	t.Setenv("OPENGENT_HTTP__ENV_DOMAIN", "")
	t.Setenv("OPENGENT_MODEL_GATEWAY__ENABLED", "true")
	t.Setenv("OPENGENT_TUNNEL__CREDENTIAL_LISTEN_ADDR", ":8446")
	t.Setenv("OPENGENT_MODEL_GATEWAY__PUBLIC_URL", "https://models.example.com")
	cfg, err := LoadGateway("")
	if err != nil || cfg.ModelGateway.PublicIPRateLimit != 1200 || cfg.ModelGateway.PublicAuthFailureLimit != 30 {
		t.Fatalf("defaults: %+v, %v", cfg.ModelGateway, err)
	}
	t.Setenv("OPENGENT_HTTP__ALLOWED_ORIGINS", "https://models.example.com")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "own host") {
		t.Fatalf("model host equal to a console origin: %v", err)
	}
	t.Setenv("OPENGENT_HTTP__ALLOWED_ORIGINS", "")
	t.Setenv("OPENGENT_MODEL_GATEWAY__PUBLIC_URL", "http://models.example.com")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http outside development mode: %v", err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__PUBLIC_URL", "https://models.example.com")
	t.Setenv("OPENGENT_MODEL_GATEWAY__TRUSTED_PROXIES", "10.0.0.0/8, 192.168.1.1")
	if cfg, err := LoadGateway(""); err != nil || len(cfg.ModelGateway.TrustedProxies) != 2 {
		t.Fatalf("trusted proxies list: %v %v", cfg, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__TRUSTED_PROXIES", "10.0.0.0/8,not-an-ip")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "trusted_proxies") {
		t.Fatalf("bad trusted proxy: %v", err)
	}
}

func TestPluginDigestMismatchPolicy(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	srv, err := LoadServer("")
	if err != nil || srv.ModelGateway.PluginDigestMismatch != PluginDigestMismatchFail {
		t.Fatalf("server default: %q, %v", srv.ModelGateway.PluginDigestMismatch, err)
	}
	gw, err := LoadGateway("")
	if err != nil || gw.ModelGateway.PluginDigestMismatch != PluginDigestMismatchFail {
		t.Fatalf("gateway default: %q, %v", gw.ModelGateway.PluginDigestMismatch, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH", "disable_plugin")
	if srv, err = LoadServer(""); err != nil || srv.ModelGateway.PluginDigestMismatch != PluginDigestMismatchDisable {
		t.Fatalf("server disable_plugin: %q, %v", srv.ModelGateway.PluginDigestMismatch, err)
	}
	if gw, err = LoadGateway(""); err != nil || gw.ModelGateway.PluginDigestMismatch != PluginDigestMismatchDisable {
		t.Fatalf("gateway disable_plugin: %q, %v", gw.ModelGateway.PluginDigestMismatch, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__PLUGIN_DIGEST_MISMATCH", "skip")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "plugin_digest_mismatch") {
		t.Fatalf("server invalid value: %v", err)
	}
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "plugin_digest_mismatch") {
		t.Fatalf("gateway invalid value: %v", err)
	}
}

func TestManagementLockoutRecovery(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	gw, err := LoadGateway("")
	if err != nil || gw.ModelGateway.ManagementLockoutRecovery != ManagementLockoutRestart || gw.ModelGateway.ManagementLockoutCooldownDuration() != 0 {
		t.Fatalf("default: %q, %v", gw.ModelGateway.ManagementLockoutRecovery, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__MANAGEMENT_LOCKOUT_RECOVERY", "cooldown")
	if gw, err = LoadGateway(""); err != nil || gw.ModelGateway.ManagementLockoutCooldownDuration() != 30*time.Minute {
		t.Fatalf("cooldown: %q, %v", gw.ModelGateway.ManagementLockoutRecovery, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__MANAGEMENT_LOCKOUT_RECOVERY", "never")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "management_lockout_recovery") {
		t.Fatalf("invalid value: %v", err)
	}
}

func TestBackendCostSyncInterval(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "ca.pem")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "ca.key")
	srv, err := LoadServer("")
	if err != nil || srv.ModelGateway.BackendCostSyncInterval != 0 {
		t.Fatalf("server default: %v, %v", srv.ModelGateway.BackendCostSyncInterval, err)
	}
	t.Setenv("OPENGENT_MODEL_GATEWAY__BACKEND_COST_SYNC_INTERVAL", "6h")
	if srv, err = LoadServer(""); err != nil || srv.ModelGateway.BackendCostSyncInterval != 6*time.Hour {
		t.Fatalf("server 6h: %v, %v", srv.ModelGateway.BackendCostSyncInterval, err)
	}
	if _, err := LoadGateway(""); err != nil {
		t.Fatalf("the gateway must ignore the setting: %v", err)
	}
	for _, bad := range []string{"30m", "48h"} {
		t.Setenv("OPENGENT_MODEL_GATEWAY__BACKEND_COST_SYNC_INTERVAL", bad)
		if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "backend_cost_sync_interval") {
			t.Fatalf("server %s: %v", bad, err)
		}
	}
}

func TestLoadServerAgentArtifactSettings(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://x")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.ArtifactPresignTTL != 0 || len(cfg.Agents.NPMTarballHosts) != 0 || cfg.Agents.AntigravityManifestBase != "" {
		t.Fatalf("defaults: %+v", cfg.Agents)
	}
	t.Setenv("OPENGENT_AGENTS__ARTIFACT_PRESIGN_TTL", "5m")
	t.Setenv("OPENGENT_AGENTS__NPM_TARBALL_HOSTS", "cdn.npmmirror.com, mirror.internal:8443")
	t.Setenv("OPENGENT_AGENTS__ANTIGRAVITY_MANIFEST_BASE", "https://mirror.internal/antigravity/manifests")
	cfg, err = LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.ArtifactPresignTTL != 5*time.Minute ||
		strings.Join(cfg.Agents.NPMTarballHosts, ",") != "cdn.npmmirror.com,mirror.internal:8443" ||
		cfg.Agents.AntigravityManifestBase != "https://mirror.internal/antigravity/manifests" {
		t.Fatalf("configured: %+v", cfg.Agents)
	}
	for k, v := range map[string]string{
		"OPENGENT_AGENTS__ARTIFACT_PRESIGN_TTL":      "30s",
		"OPENGENT_AGENTS__NPM_TARBALL_HOSTS":         "https://cdn.example/path",
		"OPENGENT_AGENTS__ANTIGRAVITY_MANIFEST_BASE": "http://insecure.example/manifests",
	} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := LoadServer(""); err == nil {
				t.Fatalf("%s=%s accepted", k, v)
			}
		})
	}
}

func TestLoadServerRuntimeConfig(t *testing.T) {
	t.Setenv("OPENGENT_MODE", "development")
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://x")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Runtime.BootstrapImageRef != "" || cfg.Runtime.BootstrapManifestFile != "" || len(cfg.Runtime.InsecureRegistries) != 0 {
		t.Fatalf("defaults: %+v", cfg.Runtime)
	}

	const validDigest = "registry.internal:5000/opengent/runtime@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF", validDigest)
	t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE", "/etc/opengent/runtime.json")
	t.Setenv("OPENGENT_RUNTIME__INSECURE_REGISTRIES", "registry.internal:5000, localhost:5001")
	t.Setenv("OPENGENT_RUNTIME__PRIVATE_REGISTRIES", "harbor.corp.internal, 10.0.0.5:5000")
	cfg, err = LoadServer("")
	if err != nil {
		t.Fatalf("valid runtime config: %v", err)
	}
	if cfg.Runtime.BootstrapImageRef != validDigest || cfg.Runtime.BootstrapManifestFile != "/etc/opengent/runtime.json" ||
		strings.Join(cfg.Runtime.InsecureRegistries, ",") != "registry.internal:5000,localhost:5001" ||
		strings.Join(cfg.Runtime.PrivateRegistries, ",") != "harbor.corp.internal,10.0.0.5:5000" {
		t.Fatalf("configured: %+v", cfg.Runtime)
	}

	t.Run("manifest file requires image ref", func(t *testing.T) {
		t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF", "")
		t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE", "/etc/opengent/runtime.json")
		if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "bootstrap_manifest_file") {
			t.Fatalf("expected error for manifest file without image ref, got %v", err)
		}
	})
	t.Run("rejects tag-only bootstrap image ref", func(t *testing.T) {
		t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF", "registry.internal:5000/opengent/runtime:v1.0.0")
		t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE", "")
		if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "bootstrap_image_ref") {
			t.Fatalf("expected error for non-digest image ref, got %v", err)
		}
	})
	t.Run("rejects malformed insecure registry host", func(t *testing.T) {
		t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF", "")
		t.Setenv("OPENGENT_RUNTIME__BOOTSTRAP_MANIFEST_FILE", "")
		t.Setenv("OPENGENT_RUNTIME__INSECURE_REGISTRIES", "http://registry.internal:5000/path")
		if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "insecure_registries") {
			t.Fatalf("expected error for malformed insecure registry, got %v", err)
		}
	})
}

func TestEnvDomainSharesSiteAndRequireDistinct(t *testing.T) {
	cases := []struct {
		origin string
		env    string
		want   bool
	}{
		{"https://opengent.example.com", "opengent-env.example.net", false},
		{"https://opengent.example.com", "env.example.com", true},
		{"https://opengent.example.com", "env.opengent.example.com", true},
		{"https://opengent.example.com", "example.com", true},
		{"https://app.company.co.uk", "env.company.co.uk", true},
		{"https://app.alpha.co.uk", "env.beta.co.uk", false},
		{"http://localhost:8080", "env.localhost", true},
		{"opengent://auth/callback", "env.example.com", false},
		{"https://127.0.0.1:8080", "env.example.com", false},
	}
	for _, tc := range cases {
		if got := EnvDomainSharesSite(tc.origin, tc.env); got != tc.want {
			t.Errorf("EnvDomainSharesSite(%q, %q) = %v, want %v", tc.origin, tc.env, got, tc.want)
		}
	}

	t.Setenv("OPENGENT_MODE", ModeDevelopment)
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://user:pass@localhost/db")
	t.Setenv("OPENGENT_HTTP__PUBLIC_URL", "https://opengent.example.com")
	t.Setenv("OPENGENT_HTTP__ENV_DOMAIN", "env.example.com")
	t.Setenv("OPENGENT_HTTP__REQUIRE_DISTINCT_ENV_DOMAIN", "false")
	if _, err := LoadServer(""); err != nil {
		t.Fatalf("self-hosted same-site env_domain should remain allowed when require_distinct_env_domain=false: %v", err)
	}

	t.Setenv("OPENGENT_HTTP__REQUIRE_DISTINCT_ENV_DOMAIN", "true")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "require_distinct_env_domain") {
		t.Fatalf("expected error when require_distinct_env_domain=true on same-site env_domain, got %v", err)
	}

	t.Setenv("OPENGENT_HTTP__ENV_DOMAIN", "env.opengent-env.example.net")
	if _, err := LoadServer(""); err != nil {
		t.Fatalf("distinct registrable env_domain should pass: %v", err)
	}

	t.Setenv("OPENGENT_HTTP__ALLOWED_ORIGINS", "opengent://app,https://opengent.example.com")
	t.Setenv("OPENGENT_HTTP__ENV_DOMAIN", "env.example.com")
	t.Setenv("OPENGENT_HTTP__ADDR", ":8080")
	t.Setenv("OPENGENT_HTTP__CONTROL_PLANE_URL", "http://127.0.0.1:8081")
	t.Setenv("OPENGENT_AUTH__SIGNING_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "/tmp/ca.crt")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "/tmp/ca.key")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "require_distinct_env_domain") {
		t.Fatalf("gateway expected error when require_distinct_env_domain=true on same-site allowed_origins, got %v", err)
	}
	t.Setenv("OPENGENT_HTTP__ENV_DOMAIN", "env.opengent-env.example.net")
	if _, err := LoadGateway(""); err != nil {
		t.Fatalf("gateway distinct registrable env_domain should pass: %v", err)
	}

	t.Setenv("OPENGENT_HTTP__ALLOWED_ORIGINS", "opengent://app")
	if _, err := LoadGateway(""); err == nil || !strings.Contains(err.Error(), "allowed_origins") {
		t.Fatalf("gateway expected error when require_distinct_env_domain=true without any http(s) origin, got %v", err)
	}
}

func TestPrivateAllowlistEnvSplitAndLegacyAADWrite(t *testing.T) {
	t.Setenv("OPENGENT_MODE", ModeDevelopment)
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://user:pass@localhost/db")
	t.Setenv("OPENGENT_TARGETS__BLOCK_PRIVATE_TARGETS", "true")
	t.Setenv("OPENGENT_TARGETS__ALLOWED_PRIVATE_TARGETS", "10.0.0.0/24, https://sandbox.internal:8443 , 192.168.10.5")
	t.Setenv("OPENGENT_SECRETS__LEGACY_AAD_WRITE", "true")
	srvCfg, err := LoadServer("")
	if err != nil {
		t.Fatalf("LoadServer with comma-separated targets allowlist: %v", err)
	}
	if !srvCfg.Targets.BlockPrivateTargets || !srvCfg.Secrets.LegacyAADWrite {
		t.Fatalf("unexpected flags: targets=%+v secrets=%+v", srvCfg.Targets, srvCfg.Secrets)
	}
	wantTargets := []string{"10.0.0.0/24", "https://sandbox.internal:8443", "192.168.10.5"}
	if !slices.Equal(srvCfg.Targets.AllowedPrivateTargets, wantTargets) {
		t.Fatalf("AllowedPrivateTargets = %#v, want %#v", srvCfg.Targets.AllowedPrivateTargets, wantTargets)
	}

	t.Setenv("OPENGENT_HTTP__ADDR", ":8080")
	t.Setenv("OPENGENT_HTTP__CONTROL_PLANE_URL", "http://127.0.0.1:8081")
	t.Setenv("OPENGENT_AUTH__SIGNING_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("OPENGENT_TUNNEL__CA_CERT_FILE", "/tmp/ca.crt")
	t.Setenv("OPENGENT_TUNNEL__CA_KEY_FILE", "/tmp/ca.key")
	t.Setenv("OPENGENT_MODEL_GATEWAY__BLOCK_PRIVATE_UPSTREAMS", "true")
	t.Setenv("OPENGENT_MODEL_GATEWAY__ALLOWED_PRIVATE_UPSTREAMS", "10.10.0.0/16, llm.internal")
	gwCfg, err := LoadGateway("")
	if err != nil {
		t.Fatalf("LoadGateway with comma-separated upstream allowlist: %v", err)
	}
	wantUpstreams := []string{"10.10.0.0/16", "llm.internal"}
	if !gwCfg.ModelGateway.BlockPrivateUpstreams || !slices.Equal(gwCfg.ModelGateway.AllowedPrivateUpstreams, wantUpstreams) || !gwCfg.Secrets.LegacyAADWrite {
		t.Fatalf("unexpected gateway config: mg=%+v secrets=%+v", gwCfg.ModelGateway, gwCfg.Secrets)
	}
}

func TestLifecycleMetricsAndSandboxPrewarmConfig(t *testing.T) {
	t.Setenv("OPENGENT_MODE", ModeDevelopment)
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://user:pass@localhost/db")
	cfg, err := LoadServer("")
	if err != nil {
		t.Fatalf("LoadServer defaults: %v", err)
	}
	if cfg.Lifecycle.MetricsListenAddr != "" {
		t.Fatalf("lifecycle metrics must be off by default: %q", cfg.Lifecycle.MetricsListenAddr)
	}
	if cfg.Lifecycle.PrewarmSandboxTemplates {
		t.Fatal("lifecycle.prewarm_sandbox_templates must be off by default")
	}
	t.Setenv("OPENGENT_LIFECYCLE__METRICS_LISTEN_ADDR", "9465")
	if _, err := LoadServer(""); err == nil || !strings.Contains(err.Error(), "lifecycle.metrics_listen_addr") {
		t.Fatalf("invalid metrics listen addr must fail validation: %v", err)
	}
	t.Setenv("OPENGENT_LIFECYCLE__METRICS_LISTEN_ADDR", "127.0.0.1:9465")
	t.Setenv("OPENGENT_LIFECYCLE__PREWARM_SANDBOX_TEMPLATES", "true")
	cfg, err = LoadServer("")
	if err != nil {
		t.Fatalf("LoadServer with valid lifecycle flags: %v", err)
	}
	if cfg.Lifecycle.MetricsListenAddr != "127.0.0.1:9465" || !cfg.Lifecycle.PrewarmSandboxTemplates {
		t.Fatalf("unexpected lifecycle flags: %+v", cfg.Lifecycle)
	}
}

func TestLifecycleTestOnlyPollFieldsIgnoredByLoadServer(t *testing.T) {
	t.Setenv("OPENGENT_MODE", ModeDevelopment)
	t.Setenv("OPENGENT_DATABASE__URL", "postgres://user:pass@localhost/db")
	t.Setenv("OPENGENT_LIFECYCLE__-", "25ms")

	cfgFile := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(cfgFile, []byte("lifecycle:\n  \"-\": \"25ms\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadServer(cfgFile)
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if cfg.Lifecycle.PollInterval != 0 || cfg.Lifecycle.FetchPollInterval != 0 {
		t.Fatalf("test-only lifecycle poll fields must never be populated by LoadServer: PollInterval=%v FetchPollInterval=%v",
			cfg.Lifecycle.PollInterval, cfg.Lifecycle.FetchPollInterval)
	}
}
