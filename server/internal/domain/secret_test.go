package domain

import (
	"errors"
	"testing"
)

func TestSecretSpecNormalize(t *testing.T) {
	cases := []struct {
		name    string
		in      SecretSpec
		ok      bool
		wantEnv string
		file    string
	}{
		{"env", SecretSpec{Scope: "project", Type: "env", Name: "gh-token", EnvName: "GH_TOKEN"}, true, "GH_TOKEN", "gh-token"},
		{"file default name", SecretSpec{Scope: "user", Type: "file", Name: "id_ed25519", EnvName: "IGNORED"}, true, "", "id_ed25519"},
		{"file explicit name", SecretSpec{Scope: "tenant", Type: "file", Name: "kube", FileName: "kubeconfig"}, true, "", "kubeconfig"},
		{"api key tenant", SecretSpec{Scope: "tenant", Type: "api_key", Name: "anthropic", EnvName: "X", FileName: "y"}, true, "", ""},
		{"api key project", SecretSpec{Scope: "project", Type: "api_key", Name: "anthropic"}, false, "", ""},
		{"env missing name", SecretSpec{Scope: "tenant", Type: "env", Name: "a"}, false, "", ""},
		{"env lower case", SecretSpec{Scope: "tenant", Type: "env", Name: "a", EnvName: "gh_token"}, false, "", ""},
		{"env reserved", SecretSpec{Scope: "tenant", Type: "env", Name: "a", EnvName: "PATH"}, false, "", ""},
		{"env reserved prefix", SecretSpec{Scope: "tenant", Type: "env", Name: "a", EnvName: "OPENGENT_TOKEN"}, false, "", ""},
		{"env reserved claude config dir", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "CLAUDE_CONFIG_DIR"}, false, "", ""},
		{"env reserved codex home", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "CODEX_HOME"}, false, "", ""},
		{"env reserved codex sqlite home", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "CODEX_SQLITE_HOME"}, false, "", ""},
		{"env reserved pi agent dir", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "PI_CODING_AGENT_DIR"}, false, "", ""},
		{"env reserved opencode config", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "OPENCODE_CONFIG"}, false, "", ""},
		{"env reserved opencode config dir", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "OPENCODE_CONFIG_DIR"}, false, "", ""},
		{"env reserved opencode config content", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "OPENCODE_CONFIG_CONTENT"}, false, "", ""},
		{"env reserved qwen auth type", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "QWEN_DEFAULT_AUTH_TYPE"}, false, "", ""},
		{"env reserved qwen system settings", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "QWEN_CODE_SYSTEM_SETTINGS_PATH"}, false, "", ""},
		{"env reserved node path", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "NODE_PATH"}, false, "", ""},
		{"env reserved pythonpath", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "PYTHONPATH"}, false, "", ""},
		{"env reserved pythonstartup", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "PYTHONSTARTUP"}, false, "", ""},
		{"env reserved bash env", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "BASH_ENV"}, false, "", ""},
		{"env reserved posix env", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "ENV"}, false, "", ""},
		{"env reserved ld prefix", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "LD_AUDIT"}, false, "", ""},
		{"env reserved dyld prefix", SecretSpec{Scope: "user", Type: "env", Name: "a", EnvName: "DYLD_INSERT_LIBRARIES"}, false, "", ""},
		{"bad scope", SecretSpec{Scope: "global", Type: "env", Name: "a", EnvName: "A"}, false, "", ""},
		{"bad type", SecretSpec{Scope: "tenant", Type: "ssh", Name: "a"}, false, "", ""},
		{"bad name", SecretSpec{Scope: "tenant", Type: "file", Name: "../etc"}, false, "", ""},
		{"bad file name", SecretSpec{Scope: "tenant", Type: "file", Name: "a", FileName: "x/y"}, false, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.in.Normalize()
			if c.ok != (err == nil) {
				t.Fatalf("err = %v, want ok=%v", err, c.ok)
			}
			if err != nil {
				if !errors.Is(err, ErrInvalidSecret) {
					t.Fatalf("error must wrap ErrInvalidSecret: %v", err)
				}
				return
			}
			if got.EnvName != c.wantEnv || got.FileName != c.file {
				t.Fatalf("got env %q file %q", got.EnvName, got.FileName)
			}
		})
	}
}

func TestSecretUsable(t *testing.T) {
	base := SecretUse{Type: "env", InstanceProject: "p1", InstanceOwner: "u1", OwnerIsProjectMember: true}
	with := func(f func(*SecretUse)) SecretUse {
		u := base
		f(&u)
		return u
	}
	cases := []struct {
		name string
		u    SecretUse
		want bool
	}{
		{"tenant all projects", with(func(u *SecretUse) { u.Scope = "tenant" }), true},
		{"tenant allowed project", with(func(u *SecretUse) { u.Scope = "tenant"; u.AllowedProjectIDs = []string{"p2", "p1"} }), true},
		{"tenant other projects", with(func(u *SecretUse) { u.Scope = "tenant"; u.AllowedProjectIDs = []string{"p2"} }), false},
		{"project same", with(func(u *SecretUse) { u.Scope = "project"; u.ProjectID = "p1" }), true},
		{"project other", with(func(u *SecretUse) { u.Scope = "project"; u.ProjectID = "p2" }), false},
		{"user owner", with(func(u *SecretUse) { u.Scope = "user"; u.OwnerID = "u1" }), true},
		{"user other member", with(func(u *SecretUse) { u.Scope = "user"; u.OwnerID = "u2" }), false},
		{"owner left the project", with(func(u *SecretUse) { u.Scope = "user"; u.OwnerID = "u1"; u.OwnerIsProjectMember = false }), false},
		{"api key never bound", with(func(u *SecretUse) { u.Scope = "tenant"; u.Type = "api_key" }), false},
		{"unknown scope", with(func(u *SecretUse) { u.Scope = "global" }), false},
	}
	for _, c := range cases {
		if got := SecretUsable(c.u); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if !ProjectAllowed(nil, "p") || ProjectAllowed([]string{"a"}, "p") || !ProjectAllowed([]string{"p"}, "p") {
		t.Fatal("ProjectAllowed")
	}
}

func TestValidBindingEnvName(t *testing.T) {
	cases := []struct {
		name    string
		env     string
		managed []string
		ok      bool
	}{
		{"unmanaged project", "ANTHROPIC_API_KEY", nil, true},
		{"anthropic managed", "ANTHROPIC_BASE_URL", []string{"anthropic"}, false},
		{"anthropic token managed", "ANTHROPIC_AUTH_TOKEN", []string{"anthropic"}, false},
		{"anthropic model managed", "ANTHROPIC_MODEL", []string{"anthropic", "openai"}, false},
		{"openai not managed", "OPENAI_API_KEY", []string{"anthropic"}, true},
		{"openai managed", "OPENAI_BASE_URL", []string{"openai"}, false},
		{"openai key managed", "OPENAI_API_KEY", []string{"openai"}, false},
		{"openai model managed", "OPENAI_MODEL", []string{"openai"}, false},
		{"openai model unmanaged", "OPENAI_MODEL", []string{"anthropic"}, true},
		{"other variable", "GH_TOKEN", []string{"anthropic", "openai"}, true},
		{"similar name", "OPENAI_ORG_ID", []string{"openai"}, true},
	}
	for _, tc := range cases {
		err := ValidBindingEnvName(tc.env, tc.managed)
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrManagedModelEnv)) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if ModelEnvType("ANTHROPIC_MODEL") != "anthropic" || ModelEnvType("OPENAI_API_KEY") != "openai" || ModelEnvType("OPENAI_MODEL") != "openai" || ModelEnvType("PATH") != "" {
		t.Fatal("model env types")
	}
}
