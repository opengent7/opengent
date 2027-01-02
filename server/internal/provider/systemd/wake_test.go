package systemd

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/docker"
)

func TestParseEnsureUnitStateAndNeedsDaemonReloadMatrix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name             string
		out              string
		changed          bool
		queryErr         error
		wantStructured   bool
		wantMalformed    bool
		wantLoad         string
		wantActive       string
		wantNeedReload   string
		wantDaemonReload bool
	}{
		{
			name:             "loaded_inactive_no_reload",
			out:              "LoadState=loaded\nActiveState=inactive\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantNeedReload:   "no",
			wantDaemonReload: false,
		},
		{
			name:             "loaded_failed_no_reload",
			out:              "LoadState=loaded\nActiveState=failed\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "failed",
			wantNeedReload:   "no",
			wantDaemonReload: false,
		},
		{
			name:             "loaded_active_no_reload",
			out:              "LoadState=loaded\nActiveState=active\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "active",
			wantNeedReload:   "no",
			wantDaemonReload: false,
		},
		{
			name:             "loaded_inactive_changed_unit",
			out:              "LoadState=loaded\nActiveState=inactive\nNeedDaemonReload=no\n",
			changed:          true,
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "loaded_inactive_query_err",
			out:              "",
			queryErr:         errors.New("dbus unavailable"),
			wantMalformed:    true,
			wantDaemonReload: true,
		},
		{
			name:             "loaded_need_daemon_reload_yes",
			out:              "ActiveState=inactive\nNeedDaemonReload=yes\nLoadState=loaded\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantNeedReload:   "yes",
			wantDaemonReload: true,
		},
		{
			name:             "loaded_active_need_daemon_reload_yes",
			out:              "LoadState=loaded\nActiveState=active\nNeedDaemonReload=yes\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "active",
			wantNeedReload:   "yes",
			wantDaemonReload: true,
		},
		{
			name:             "missing_need_daemon_reload_fails_closed",
			out:              "LoadState=loaded\nActiveState=inactive\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantDaemonReload: true,
		},
		{
			name:             "empty_need_daemon_reload_fails_closed",
			out:              "LoadState=loaded\nActiveState=inactive\nNeedDaemonReload=\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantNeedReload:   "",
			wantDaemonReload: true,
		},
		{
			name:             "unrecognized_need_daemon_reload_fails_closed",
			out:              "LoadState=loaded\nActiveState=inactive\nNeedDaemonReload=maybe\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantNeedReload:   "maybe",
			wantDaemonReload: true,
		},
		{
			name:             "missing_load_state_fails_closed",
			out:              "ActiveState=active\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantActive:       "active",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "empty_load_state_fails_closed",
			out:              "LoadState=\nActiveState=active\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantActive:       "active",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "missing_active_state_fails_closed",
			out:              "LoadState=loaded\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "empty_active_state_fails_closed",
			out:              "LoadState=loaded\nActiveState=\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "unrecognized_active_state_fails_closed",
			out:              "LoadState=loaded\nActiveState=bogus\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "loaded",
			wantActive:       "bogus",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "mixed_structured_and_garbage_fails_closed",
			out:              "LoadState=loaded\nActiveState=inactive\nNeedDaemonReload=no\ngarbage\n",
			wantStructured:   true,
			wantMalformed:    true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "leading_garbage_before_structured_fails_closed",
			out:              "garbage\nLoadState=loaded\nActiveState=inactive\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantMalformed:    true,
			wantLoad:         "loaded",
			wantActive:       "inactive",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "not_found_requires_reload",
			out:              "LoadState=not-found\nActiveState=inactive\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "not-found",
			wantActive:       "inactive",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "error_requires_reload",
			out:              "LoadState=error\nActiveState=inactive\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "error",
			wantActive:       "inactive",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "bad_setting_requires_reload",
			out:              "LoadState=bad-setting\nActiveState=inactive\nNeedDaemonReload=no\n",
			wantStructured:   true,
			wantLoad:         "bad-setting",
			wantActive:       "inactive",
			wantNeedReload:   "no",
			wantDaemonReload: true,
		},
		{
			name:             "legacy_mock_inactive_requires_reload",
			out:              "inactive\n",
			wantActive:       "inactive",
			wantDaemonReload: true,
		},
		{
			name:             "legacy_mock_active_no_reload",
			out:              "active\n",
			wantActive:       "active",
			wantDaemonReload: false,
		},
		{
			name:             "legacy_mock_activating_no_reload",
			out:              "activating\n",
			wantActive:       "activating",
			wantDaemonReload: false,
		},
		{
			name:             "empty_output_requires_reload",
			out:              "\n",
			wantMalformed:    true,
			wantDaemonReload: true,
		},
		{
			name:             "garbage_multiline_requires_reload",
			out:              "loaded\ninactive\n",
			wantMalformed:    true,
			wantDaemonReload: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseEnsureUnitState([]byte(tt.out))
			if got.structured != tt.wantStructured || got.malformed != tt.wantMalformed ||
				got.loadState != tt.wantLoad || got.activeState != tt.wantActive || got.needDaemonReload != tt.wantNeedReload {
				t.Fatalf("parseEnsureUnitState() = %+v, want structured=%v malformed=%v load=%q active=%q needReload=%q",
					got, tt.wantStructured, tt.wantMalformed, tt.wantLoad, tt.wantActive, tt.wantNeedReload)
			}
			if reload := needsDaemonReload(tt.changed, tt.queryErr, got); reload != tt.wantDaemonReload {
				t.Fatalf("needsDaemonReload() = %v, want %v", reload, tt.wantDaemonReload)
			}
		})
	}
}

func TestReplaceFileIfChangedSecurityAndModes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "env")
	data := []byte("OPENGENT_INSTANCE_ID=\"ins_1\"\n")

	if err := replaceFileIfChanged(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	info1, err := os.Lstat(path)
	if err != nil || !info1.Mode().IsRegular() || info1.Mode().Perm() != 0o600 {
		t.Fatalf("initial file = %v, %v", info1, err)
	}

	if err := replaceFileIfChanged(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	info2, err := os.Lstat(path)
	if err != nil || !os.SameFile(info1, info2) {
		t.Fatalf("unchanged file was rewritten: err=%v", err)
	}

	if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // test permission drift detection
		t.Fatal(err)
	}
	if err := replaceFileIfChanged(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	info3, err := os.Lstat(path)
	if err != nil || os.SameFile(info2, info3) || info3.Mode().Perm() != 0o600 {
		t.Fatalf("mode drift was not replaced atomically: info=%v err=%v", info3, err)
	}

	hardlink := filepath.Join(dir, "hardlink")
	if err := os.Link(path, hardlink); err != nil {
		t.Fatal(err)
	}
	if err := replaceFileIfChanged(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	info4, err := os.Lstat(path)
	if err != nil || os.SameFile(info3, info4) {
		t.Fatalf("hard-linked file was not replaced: err=%v", err)
	}

	decoy := filepath.Join(dir, "decoy")
	if err := os.WriteFile(decoy, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, path); err != nil {
		t.Fatal(err)
	}
	if err := replaceFileIfChanged(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	info5, err := os.Lstat(path)
	if err != nil || !info5.Mode().IsRegular() || info5.Mode().Perm() != 0o600 {
		t.Fatalf("symlink was not replaced with regular 0600 file: %v %v", info5, err)
	}

	updated := []byte("OPENGENT_INSTANCE_ID=\"ins_2\"\n")
	if err := replaceFileIfChanged(path, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path) //nolint:gosec // test temp dir
	if err != nil || string(got) != string(updated) {
		t.Fatalf("updated content = %q, err=%v", got, err)
	}
}

func TestSystemdEnsureWakeFastPathAndBadConditions(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	rootfs := filepath.Join(base, "rootfs")
	unitsDir := filepath.Join(base, "units")
	dataDir := filepath.Join(base, "data")
	runDir := filepath.Join(base, "run")
	for _, dir := range []string{filepath.Join(rootfs, "etc"), unitsDir, dataDir, runDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "passwd"), []byte("agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "group"), []byte("agent:x:10001:\nog-runtime:x:10002:\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	loadState := "loaded"
	needReloadProp := "no"
	active := false
	showErr := error(nil)
	users := map[int]string{}
	var reloads, useradds, shows, starts int

	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "useradd":
			useradds++
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--uid" {
					if uid, err := strconv.Atoi(args[i+1]); err == nil {
						users[uid] = args[len(args)-1]
					}
				}
			}
			return nil, nil
		case "systemctl":
			switch args[0] {
			case "daemon-reload":
				reloads++
				loadState = "loaded"
				needReloadProp = "no"
				return nil, nil
			case "start":
				starts++
				active = true
				return nil, nil
			case "stop":
				active = false
				return nil, nil
			case "show":
				shows++
				if showErr != nil {
					err := showErr
					showErr = nil
					return nil, err
				}
				actStr := "inactive"
				if active {
					actStr = "active"
				}
				if len(args) > 1 && strings.Contains(args[1], "LoadState") {
					return []byte("LoadState=" + loadState + "\nActiveState=" + actStr + "\nNeedDaemonReload=" + needReloadProp + "\n"), nil
				}
				return []byte(actStr + "\n"), nil
			}
		}
		return nil, nil
	}

	p, err := New(Options{
		DataDir:     dataDir,
		RunDir:      runDir,
		UnitDir:     unitsDir,
		CreateUsers: true,
		Run:         run,
		Pull:        func(context.Context, string, string) (string, error) { return rootfs, nil },
		Chown:       func(string, int, int) error { return nil },
		NetNS:       &fakeNetNS{created: map[string]bool{}},
		Egress:      &fakeEgress{started: map[string]netip.Addr{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.lookupUser = func(uidStr string) (*user.User, error) {
		uid, err := strconv.Atoi(uidStr)
		if err != nil {
			return nil, user.UnknownUserIdError(0)
		}
		if uname, ok := users[uid]; ok {
			return &user.User{Uid: uidStr, Gid: uidStr, Username: uname}, nil
		}
		return nil, user.UnknownUserIdError(uid)
	}

	ctx := context.Background()
	spec := docker.Spec{
		InstanceID:  "ins_wake1",
		TenantID:    "tnt_1",
		Image:       "reg/runtime@sha256:v1",
		CPUMillis:   1000,
		MemoryBytes: 1 << 30,
		Env:         map[string]string{"OPENGENT_INSTANCE_ID": "ins_wake1"},
	}
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if reloads != 1 || useradds != 2 || starts != 1 {
		t.Fatalf("initial ensure: reloads=%d useradds=%d starts=%d", reloads, useradds, starts)
	}

	dir := p.instanceDir(spec.InstanceID)
	unitPath := filepath.Join(unitsDir, UnitName(spec.InstanceID))
	tracked := []string{
		filepath.Join(dir, "passwd"),
		filepath.Join(dir, "group"),
		filepath.Join(dir, "resolv.conf"),
		filepath.Join(dir, "hosts"),
		filepath.Join(dir, "env"),
		unitPath,
		p.stateFile,
	}
	before := snapshotFiles(t, tracked)

	if err := p.Stop(ctx, spec.InstanceID, 0); err != nil {
		t.Fatal(err)
	}
	reloads, useradds, shows, starts = 0, 0, 0, 0
	if err := p.Ensure(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if reloads != 0 || useradds != 0 || shows != 1 || starts != 1 {
		t.Fatalf("fast wake: reloads=%d useradds=%d shows=%d starts=%d, want 0/0/1/1", reloads, useradds, shows, starts)
	}
	if rewrites := countFileRewrites(t, tracked, before); rewrites != 0 {
		t.Fatalf("fast wake rewrote %d files, want 0", rewrites)
	}

	for _, badLoad := range []string{"not-found", "error"} {
		t.Run("load_state_"+badLoad, func(t *testing.T) {
			active = false
			loadState = badLoad
			reloads, starts = 0, 0
			if err := p.Ensure(ctx, spec); err != nil {
				t.Fatal(err)
			}
			if reloads != 1 || starts != 1 {
				t.Fatalf("LoadState=%s: reloads=%d starts=%d, want 1/1", badLoad, reloads, starts)
			}
		})
	}

	t.Run("need_daemon_reload_yes", func(t *testing.T) {
		active = false
		loadState = "loaded"
		needReloadProp = "yes"
		reloads, starts = 0, 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if reloads != 1 || starts != 1 {
			t.Fatalf("NeedDaemonReload=yes: reloads=%d starts=%d, want 1/1", reloads, starts)
		}
	})

	t.Run("show_error_reloads", func(t *testing.T) {
		active = false
		showErr = errors.New("systemd timeout")
		reloads, starts = 0, 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if reloads != 1 || starts != 1 {
			t.Fatalf("show error: reloads=%d starts=%d, want 1/1", reloads, starts)
		}
	})

	t.Run("corrupted_and_missing_unit_reloads", func(t *testing.T) {
		active = false
		if err := os.WriteFile(unitPath, []byte("corrupted"), 0o644); err != nil { //nolint:gosec // test temp dir
			t.Fatal(err)
		}
		reloads, starts = 0, 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if reloads != 1 || starts != 1 {
			t.Fatalf("corrupted unit: reloads=%d starts=%d, want 1/1", reloads, starts)
		}
		active = false
		if err := os.Remove(unitPath); err != nil {
			t.Fatal(err)
		}
		reloads, starts = 0, 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if reloads != 1 || starts != 1 {
			t.Fatalf("missing unit: reloads=%d starts=%d, want 1/1", reloads, starts)
		}
	})

	t.Run("changed_env_and_support_files_rewritten", func(t *testing.T) {
		active = false
		envSpec := spec
		envSpec.Env = map[string]string{"OPENGENT_INSTANCE_ID": "ins_wake1", "NEW_KEY": "new_val"}
		if err := os.WriteFile(filepath.Join(dir, "hosts"), []byte("bad"), 0o644); err != nil { //nolint:gosec // test temp dir
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "resolv.conf"), []byte("bad"), 0o644); err != nil { //nolint:gosec // test temp dir
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, "env"), 0o644); err != nil { //nolint:gosec // test temp dir
			t.Fatal(err)
		}
		reloads = 0
		if err := p.Ensure(ctx, envSpec); err != nil {
			t.Fatal(err)
		}
		if reloads != 0 {
			t.Fatalf("unchanged unit must not trigger daemon-reload when only env/hosts/resolv changed: reloads=%d", reloads)
		}
		envRaw, err := os.ReadFile(filepath.Join(dir, "env")) //nolint:gosec // test temp dir
		if err != nil || !strings.Contains(string(envRaw), `NEW_KEY="new_val"`) {
			t.Fatalf("env not updated: %q %v", envRaw, err)
		}
		envInfo, err := os.Lstat(filepath.Join(dir, "env"))
		if err != nil || envInfo.Mode().Perm() != 0o600 {
			t.Fatalf("env mode = %v, want 0600", envInfo)
		}
		hostsRaw, _ := os.ReadFile(filepath.Join(dir, "hosts")) //nolint:gosec // test temp dir
		if string(hostsRaw) != "127.0.0.1 localhost\n::1 localhost\n" {
			t.Fatalf("hosts not restored: %q", hostsRaw)
		}
		resolvRaw, _ := os.ReadFile(filepath.Join(dir, "resolv.conf")) //nolint:gosec // test temp dir
		if !strings.Contains(string(resolvRaw), "nameserver ") {
			t.Fatalf("resolv.conf not restored: %q", resolvRaw)
		}
	})

	t.Run("missing_helper_user_only_creates_missing", func(t *testing.T) {
		active = false
		r, _ := p.lookup(spec.InstanceID)
		id := p.identity(r)
		delete(users, id.RuntimeUID)
		useradds = 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if useradds != 1 {
			t.Fatalf("missing runtime UID must invoke useradd once, got %d", useradds)
		}
		users[id.AgentUID] = "wrong-name"
		active = false
		useradds = 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if useradds != 1 {
			t.Fatalf("mismatched username at UID must invoke useradd once, got %d", useradds)
		}
		origLookup := p.lookupUser
		p.lookupUser = func(uidStr string) (*user.User, error) {
			if uidStr == strconv.Itoa(id.AgentUID) {
				return &user.User{Uid: "999999", Gid: uidStr, Username: shortName(spec.InstanceID)}, nil
			}
			return origLookup(uidStr)
		}
		defer func() { p.lookupUser = origLookup }()
		active = false
		useradds = 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if useradds != 1 {
			t.Fatalf("mismatched UID with matching username must invoke useradd once, got %d", useradds)
		}
	})

	t.Run("incomplete_structured_show_output_triggers_reload", func(t *testing.T) {
		origRun := p.o.Run
		defer func() { p.o.Run = origRun }()
		p.o.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "systemctl" && len(args) > 1 && args[0] == "show" && strings.Contains(args[1], "LoadState") {
				return []byte("LoadState=loaded\nActiveState=inactive\n"), nil
			}
			return origRun(ctx, name, args...)
		}
		active = false
		reloads, starts = 0, 0
		if err := p.Ensure(ctx, spec); err != nil {
			t.Fatal(err)
		}
		if reloads != 1 || starts != 1 {
			t.Fatalf("incomplete structured show output must reload: reloads=%d starts=%d, want 1/1", reloads, starts)
		}
	})

	t.Run("changed_spec_updates_state_and_reloads", func(t *testing.T) {
		active = false
		stateBefore, err := os.Lstat(p.stateFile)
		if err != nil {
			t.Fatal(err)
		}
		upgraded := spec
		upgraded.CPUMillis = 2000
		reloads = 0
		if err := p.Ensure(ctx, upgraded); err != nil {
			t.Fatal(err)
		}
		if reloads != 1 {
			t.Fatalf("CPU quota change must trigger daemon-reload, got %d", reloads)
		}
		stateAfter, err := os.Lstat(p.stateFile)
		if err != nil || os.SameFile(stateBefore, stateAfter) {
			t.Fatalf("CPU quota change must persist updated record: err=%v", err)
		}
		r, ok := p.lookup(spec.InstanceID)
		if !ok || r.CPUMillis != 2000 {
			t.Fatalf("record CPUMillis = %+v, want 2000", r)
		}
	})
}
