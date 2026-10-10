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
