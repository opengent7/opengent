package config

import (
	"testing"
	"time"
)

func TestLoadServerFromEnv(t *testing.T) {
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
}

func TestLoadServerRequiresDatabaseURL(t *testing.T) {
	t.Setenv("OPENGENT_DATABASE__URL", "")
	if _, err := LoadServer(""); err == nil {
		t.Fatal("expected validation error")
	}
}

func TestLoadServerAuthSettings(t *testing.T) {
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
			t.Setenv("OPENGENT_DATABASE__URL", "postgres://u:p@localhost/db")
			t.Setenv(key, value)
			if _, err := LoadServer(""); err == nil {
				t.Fatalf("%s=%s must be rejected", key, value)
			}
		})
	}
}
