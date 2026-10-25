package domain

import (
	"errors"
	"slices"
	"testing"
)

func TestRuntimeSwitchesDefaultsAndLenientRead(t *testing.T) {
	// 旧版本保存的策略没有这些键：取默认值（与开关出现之前的行为相同）。
	p, err := ParseSecurityPolicy([]byte(`{"min_sandbox_level":"standard","allow_member_capabilities":true}`))
	if err != nil || p.RuntimeSwitches != DefaultRuntimeSwitches() {
		t.Fatalf("defaults: %+v %v", p.RuntimeSwitches, err)
	}
	if !p.IDEDefaults() || !p.SnapshotFallbackAllowed(false) || p.AllModelEnvManaged() {
		t.Fatalf("default behaviour changed: %+v", p.RuntimeSwitches)
	}
	if got := DefaultSecurityPolicy().RuntimeSwitches; got != DefaultRuntimeSwitches() {
		t.Fatalf("DefaultSecurityPolicy: %+v", got)
	}

	for _, tc := range []struct {
		name string
		raw  string
		want RuntimeSwitches
	}{
		{
			"known values", `{"ide_terminal_env":"inherit_t3","ide_extension_marketplace":"custom","ide_extension_gallery_url":"https://vsx.example.com","rebuild_snapshot_fallback":"require_confirmation","model_gateway_unrouted_keys":"block_all"}`,
			RuntimeSwitches{IDETerminalInheritT3, IDEMarketplaceCustom, "https://vsx.example.com", RebuildFallbackConfirm, UnroutedBlockAll},
		},
		// 较新版本写入的未知取值（滚动升级或回退）：不报错，取最保守的选项。
		{
			"unknown values are conservative", `{"ide_terminal_env":"x","ide_extension_marketplace":"x","rebuild_snapshot_fallback":"x","model_gateway_unrouted_keys":"x","future_key":{"a":1}}`,
			RuntimeSwitches{IDETerminalProxyOnly, IDEMarketplaceDisabled, "", RebuildFallbackConfirm, UnroutedBlockAll},
		},
		{
			"custom without a valid URL is disabled", `{"ide_extension_marketplace":"custom","ide_extension_gallery_url":"http://vsx.example.com"}`,
			RuntimeSwitches{IDETerminalProxyOnly, IDEMarketplaceDisabled, "http://vsx.example.com", RebuildFallbackAuto, UnroutedAllowMemberKeys},
		},
	} {
		p, err := ParseSecurityPolicy([]byte(tc.raw))
		if err != nil || p.RuntimeSwitches != tc.want {
			t.Errorf("%s: %+v %v", tc.name, p.RuntimeSwitches, err)
		}
	}
}

func TestRuntimeSwitchesValidate(t *testing.T) {
	ok := []RuntimeSwitches{
		{},
		DefaultRuntimeSwitches(),
		{IDETerminalEnv: IDETerminalInheritT3, IDEExtensionMarketplace: IDEMarketplaceDisabled},
		{IDEExtensionMarketplace: IDEMarketplaceCustom, IDEExtensionGalleryURL: "https://vsx.example.com/registry/"},
		{IDEExtensionMarketplace: IDEMarketplaceDefault, IDEExtensionGalleryURL: "https://10.0.0.5:8443"},
		{RebuildSnapshotFallback: RebuildFallbackConfirm, ModelGatewayUnroutedKeys: UnroutedBlockAll},
	}
	for _, r := range ok {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := map[string]RuntimeSwitches{
		"ide_terminal_env":            {IDETerminalEnv: "all"},
		"ide_extension_marketplace":   {IDEExtensionMarketplace: "vs"},
		"rebuild_snapshot_fallback":   {RebuildSnapshotFallback: "never"},
		"model_gateway_unrouted_keys": {ModelGatewayUnroutedKeys: "deny"},
	}
	for field, r := range bad {
		err := r.Validate()
		if !errors.Is(err, ErrInvalidRuntimeSwitch) || RuntimeSwitchField(err) != field {
			t.Errorf("%s: %v (field %q)", field, err, RuntimeSwitchField(err))
		}
	}
	for _, u := range []string{
		"", "http://vsx.example.com", "https://user:pw@vsx.example.com", "https://vsx.example.com/?a=1", "https://vsx.example.com/#x",
		"https://localhost/x", "https://127.0.0.1", "https://169.254.169.254/latest", "https://[::1]/", "https://0.0.0.0",
		"https://metadata.google.internal/x", "https://2852039166/", "https://[::ffff:169.254.169.254]/",
		"ftp://vsx.example.com", "https://", "https://vsx.example.com/{publisher}", "javascript:alert(1)",
	} {
		err := RuntimeSwitches{IDEExtensionMarketplace: IDEMarketplaceCustom, IDEExtensionGalleryURL: u}.Validate()
		if !errors.Is(err, ErrInvalidGalleryURL) || RuntimeSwitchField(err) != "ide_extension_gallery_url" {
			t.Errorf("gallery %q: %v", u, err)
		}
	}
	if got, err := NormalizeGalleryURL(" https://vsx.example.com/registry/ "); err != nil || got != "https://vsx.example.com/registry" {
		t.Fatalf("normalize: %q %v", got, err)
	}
}

func TestRuntimeSwitchesDecisions(t *testing.T) {
	for _, tc := range []struct {
		r                    RuntimeSwitches
		confirmed, allowed   bool
		ideDefaults, blocked bool
		gateway              bool
	}{
		{DefaultRuntimeSwitches(), false, true, true, false, true},
		{RuntimeSwitches{RebuildSnapshotFallback: RebuildFallbackConfirm}, false, false, true, false, true},
		{RuntimeSwitches{RebuildSnapshotFallback: RebuildFallbackConfirm}, true, true, true, false, true},
		{RuntimeSwitches{IDETerminalEnv: IDETerminalInheritT3}, false, true, false, false, true},
		{RuntimeSwitches{IDEExtensionMarketplace: IDEMarketplaceDisabled}, false, true, false, false, true},
		{RuntimeSwitches{ModelGatewayUnroutedKeys: UnroutedBlockAll}, false, true, true, true, true},
		// 只走模型网关关闭时 block_all 不生效。
		{RuntimeSwitches{ModelGatewayUnroutedKeys: UnroutedBlockAll}, false, true, true, false, false},
	} {
		p := SecurityPolicy{InstanceModelGateway: tc.gateway, RuntimeSwitches: tc.r}
		if p.SnapshotFallbackAllowed(tc.confirmed) != tc.allowed || p.IDEDefaults() != tc.ideDefaults || p.AllModelEnvManaged() != tc.blocked {
			t.Errorf("%+v confirmed=%v gateway=%v", tc.r, tc.confirmed, tc.gateway)
		}
	}
}

func TestSecretEnvSettings(t *testing.T) {
	s, err := ParseSecretEnvSettings(nil)
	if err != nil || s.BindableT3CodeEnvNames == nil || len(s.BindableT3CodeEnvNames) != 0 {
		t.Fatalf("default: %+v %v", s, err)
	}
	// 已保存的设置：忽略未知键与不在候选列表中的名字（不放行不认识的变量）。
	s, err = ParseSecretEnvSettings([]byte(`{"bindable_t3code_env_names":["T3CODE_DEV_AUTH_TOKEN","T3CODE_CODEX_LAUNCH_ARGS","T3CODE_CODEX_LAUNCH_ARGS"],"future":1}`))
	if err != nil || !slices.Equal(s.BindableT3CodeEnvNames, []string{"T3CODE_CODEX_LAUNCH_ARGS"}) {
		t.Fatalf("lenient: %+v %v", s, err)
	}
	if _, err := ParseSecretEnvSettings([]byte(`{"bindable_t3code_env_names":"x"}`)); err == nil {
		t.Fatal("malformed JSON must fail")
	}
	for _, bad := range [][]string{{"T3CODE_HOME"}, {"T3CODE_OPENGENT_PLATFORM"}, {"T3CODE_DEV_AUTH_TOKEN"}, {"GH_TOKEN"}} {
		if _, err := (SecretEnvSettings{BindableT3CodeEnvNames: bad}).Normalize(); !errors.Is(err, ErrInvalidSecretEnvSettings) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	n, err := SecretEnvSettings{BindableT3CodeEnvNames: []string{"T3CODE_CODEX_LAUNCH_ARGS", "T3CODE_CODEX_LAUNCH_ARGS"}}.Normalize()
	if err != nil || !slices.Equal(n.BindableT3CodeEnvNames, []string{"T3CODE_CODEX_LAUNCH_ARGS"}) {
		t.Fatalf("normalize: %+v %v", n, err)
	}
	if n, _ := (SecretEnvSettings{}).Normalize(); n.BindableT3CodeEnvNames == nil || string(n.JSON()) != `{"bindable_t3code_env_names":[]}` {
		t.Fatalf("empty: %s", n.JSON())
	}
}

func TestValidEnvNameAllowingT3(t *testing.T) {
	allowed := []string{"T3CODE_CODEX_LAUNCH_ARGS"}
	// 默认（未放行）：T3CODE_ 前缀一律保留。
	if err := ValidEnvName("T3CODE_CODEX_LAUNCH_ARGS"); err == nil {
		t.Fatal("T3CODE_ names are reserved by default")
	}
	if err := ValidEnvNameAllowing("T3CODE_CODEX_LAUNCH_ARGS", allowed); err != nil {
		t.Fatalf("allowed name: %v", err)
	}
	// 放行列表之外、或候选列表之外（即使出现在放行列表里）的名字仍然保留；其他保留规则不受影响。
	for _, name := range []string{"T3CODE_HOME", "T3CODE_DEV_AUTH_TOKEN", "OPENGENT_X", "OG_X", "PATH"} {
		if err := ValidEnvNameAllowing(name, append(slices.Clone(allowed), name)); err == nil {
			t.Errorf("%s must stay reserved", name)
		}
	}
	spec, err := SecretSpec{Scope: SecretScopeUser, Type: SecretTypeEnv, Name: "codex-args", EnvName: "T3CODE_CODEX_LAUNCH_ARGS"}.NormalizeAllowing(allowed)
	if err != nil || spec.FileName != "codex-args" {
		t.Fatalf("spec: %+v %v", spec, err)
	}
	if _, err := (SecretSpec{Scope: SecretScopeUser, Type: SecretTypeEnv, Name: "codex-args", EnvName: "T3CODE_CODEX_LAUNCH_ARGS"}).Normalize(); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("default normalize: %v", err)
	}
	if !ReservedT3EnvName("T3CODE_CODEX_LAUNCH_ARGS", nil) || ReservedT3EnvName("T3CODE_CODEX_LAUNCH_ARGS", allowed) || ReservedT3EnvName("GH_TOKEN", nil) {
		t.Fatal("ReservedT3EnvName")
	}
}
