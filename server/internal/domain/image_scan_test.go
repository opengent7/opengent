package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestImagePolicyDefaultsAndValidation(t *testing.T) {
	p, err := ParseImagePolicy(nil)
	if err != nil || p != DefaultImagePolicy() || p.ScanBlockSeverity != SeverityCritical || !p.AllowScanWaiver || p.ScanBlockUnfixed {
		t.Fatalf("default policy: %+v %v", p, err)
	}
	if p, err := ParseImagePolicy([]byte(`{"require_project_approval": false}`)); err != nil || p.ScanBlockSeverity != SeverityCritical {
		t.Fatalf("missing keys keep defaults: %+v %v", p, err)
	}
	if _, err := ParseImagePolicy([]byte(`{"scan_block_severity": "SEVERE"}`)); !errors.Is(err, ErrInvalidImagePolicy) {
		t.Fatalf("invalid severity: %v", err)
	}
	s, err := ParseImageBuildSettings(nil)
	if err != nil || s.ScanMinBlockSeverity != SeverityCritical || !s.AllowScanWaiver || s.ScanBlockUnfixed {
		t.Fatalf("default floor: %+v %v", s, err)
	}
	if _, err := ParseImageBuildSettings([]byte(`{"scan_min_block_severity": "x"}`)); !errors.Is(err, ErrInvalidImageBuildSettings) {
		t.Fatalf("invalid floor: %v", err)
	}
}

func TestEffectiveScanPolicyAndFloor(t *testing.T) {
	floor := DefaultImageBuildSettings()
	strict := floor
	strict.ScanMinBlockSeverity, strict.ScanBlockUnfixed, strict.AllowScanWaiver = SeverityHigh, true, false
	permissive := floor
	permissive.ScanMinBlockSeverity = SeverityNone
	cases := []struct {
		name       string
		platform   ImageBuildSettings
		tenant     ImagePolicy
		want       ScanPolicy
		violations []string
	}{
		{"defaults", floor, DefaultImagePolicy(), ScanPolicy{SeverityCritical, false, true}, nil},
		{"tenant stricter", floor, ImagePolicy{ScanBlockSeverity: SeverityMedium, ScanBlockUnfixed: true}, ScanPolicy{SeverityMedium, true, false}, nil},
		{"tenant cannot disable blocking", floor, ImagePolicy{ScanBlockSeverity: SeverityNone, AllowScanWaiver: true}, ScanPolicy{SeverityCritical, false, true}, []string{"scan_block_severity"}},
		{"platform allows disabling", permissive, ImagePolicy{ScanBlockSeverity: SeverityNone, AllowScanWaiver: true}, ScanPolicy{SeverityNone, false, true}, nil},
		{"strict floor wins", strict, DefaultImagePolicy(), ScanPolicy{SeverityHigh, true, false}, []string{"scan_block_severity", "scan_block_unfixed", "allow_scan_waiver"}},
		{"strict floor met", strict, ImagePolicy{ScanBlockSeverity: SeverityLow, ScanBlockUnfixed: true}, ScanPolicy{SeverityLow, true, false}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := EffectiveScanPolicy(c.platform, c.tenant); got != c.want {
				t.Errorf("effective = %+v, want %+v", got, c.want)
			}
			var fields []string
			for _, v := range CheckImagePolicyFloor(c.platform, c.tenant) {
				fields = append(fields, v.Field)
			}
			if len(fields) != len(c.violations) {
				t.Fatalf("violations = %v, want %v", fields, c.violations)
			}
			for i := range fields {
				if fields[i] != c.violations[i] {
					t.Fatalf("violations = %v, want %v", fields, c.violations)
				}
			}
		})
	}
}

func TestEvaluateScan(t *testing.T) {
	critFixed := Vulnerability{ID: "CVE-1", Severity: SeverityCritical, Fixed: "1.2"}
	critUnfixed := Vulnerability{ID: "CVE-2", Severity: SeverityCritical}
	highFixed := Vulnerability{ID: "CVE-3", Severity: SeverityHigh, Fixed: "2"}
	baseCrit := Vulnerability{ID: "CVE-4", Severity: SeverityCritical, Fixed: "3", Base: true}
	unknown := Vulnerability{ID: "CVE-5", Severity: SeverityUnknown, Fixed: "1"}
	def := ScanPolicy{BlockSeverity: SeverityCritical, AllowWaiver: true}
	cases := []struct {
		name     string
		r        ScanResult
		p        ScanPolicy
		want     string
		blocking int
	}{
		{"scan failure blocks", ScanResult{OK: false, Error: "db"}, def, ScanFailed, 0},
		{"no vulnerabilities", ScanResult{OK: true}, def, ScanPassed, 0},
		{"critical with fix blocks", ScanResult{OK: true, Vulns: []Vulnerability{critFixed, highFixed}}, def, ScanBlocked, 1},
		{"critical without fix passes by default", ScanResult{OK: true, Vulns: []Vulnerability{critUnfixed}}, def, ScanPassed, 0},
		{"unfixed blocks when required", ScanResult{OK: true, Vulns: []Vulnerability{critUnfixed}}, ScanPolicy{BlockSeverity: SeverityCritical, BlockUnfixed: true}, ScanBlocked, 1},
		{"base layer never blocks", ScanResult{OK: true, Vulns: []Vulnerability{baseCrit}}, ScanPolicy{BlockSeverity: SeverityLow, BlockUnfixed: true}, ScanPassed, 0},
		{"high threshold", ScanResult{OK: true, Vulns: []Vulnerability{highFixed, critFixed}}, ScanPolicy{BlockSeverity: SeverityHigh}, ScanBlocked, 2},
		{"none disables blocking", ScanResult{OK: true, Vulns: []Vulnerability{critFixed}}, ScanPolicy{BlockSeverity: SeverityNone}, ScanPassed, 0},
		{"unknown severity never blocks", ScanResult{OK: true, Vulns: []Vulnerability{unknown}}, ScanPolicy{BlockSeverity: SeverityLow}, ScanPassed, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n := EvaluateScan(c.r, c.p)
			if got != c.want || n != c.blocking {
				t.Fatalf("EvaluateScan = %s %d, want %s %d", got, n, c.want, c.blocking)
			}
		})
	}
	now := time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)
	sum := ScanSummary(ScanResult{OK: true, Total: 3, DBUpdatedAt: now.Add(-8 * 24 * time.Hour), Vulns: []Vulnerability{critFixed, baseCrit, highFixed}}, def, now)
	if sum["blocking"] != 1 || sum["db_stale"] != true || sum["added"].(map[string]int)[SeverityCritical] != 1 ||
		sum["base"].(map[string]int)[SeverityCritical] != 1 || sum["added"].(map[string]int)[SeverityHigh] != 1 {
		t.Fatalf("summary: %+v", sum)
	}
	if s := ScanSummary(ScanResult{Error: "db unavailable"}, def, now); s["error"] != "db unavailable" {
		t.Fatalf("failure summary: %+v", s)
	}
}

func TestCheckScanWaiver(t *testing.T) {
	allow := ScanPolicy{BlockSeverity: SeverityCritical, AllowWaiver: true}
	deny := ScanPolicy{BlockSeverity: SeverityCritical}
	if err := CheckScanWaiver(BuildRejected, ScanBlocked, BuildErrScanBlocked, allow); err != nil {
		t.Fatalf("blocked build is waivable: %v", err)
	}
	if err := CheckScanWaiver(BuildRejected, ScanBlocked, BuildErrScanBlocked, deny); !errors.Is(err, ErrScanWaiverDisabled) {
		t.Fatalf("platform floor forbids waivers: %v", err)
	}
	for _, c := range [][3]string{
		{BuildRejected, ScanFailed, BuildErrScanFailed},
		{BuildSucceeded, ScanPassed, ""},
		{BuildRejected, ScanPassed, BuildErrQuotaExceeded},
		{BuildRejected, ScanBlocked, BuildErrQuotaExceeded},
	} {
		if err := CheckScanWaiver(c[0], c[1], c[2], allow); !errors.Is(err, ErrScanNotWaivable) {
			t.Errorf("%v should not be waivable: %v", c, err)
		}
	}
}

func TestRescanAndVerificationRules(t *testing.T) {
	ref := "r/x@sha256:" + "a"
	for _, c := range []struct {
		status, scan, ref string
		want              bool
	}{
		{BuildSucceeded, ScanPassed, ref, true},
		{BuildBuilt, ScanPending, ref, true},
		{BuildRejected, ScanFailed, ref, true},
		{BuildRejected, ScanBlocked, ref, true},
		{BuildRejected, ScanPassed, ref, false},
		{BuildRejected, ScanPending, "", false},
		{BuildPruned, ScanPassed, ref, false},
		{BuildQueued, ScanPending, "", false},
	} {
		if got := RescanSourceAllowed(c.status, c.scan, c.ref); got != c.want {
			t.Errorf("RescanSourceAllowed(%s, %s, %q) = %v", c.status, c.scan, c.ref, got)
		}
	}
	for _, c := range []struct {
		mode     string
		trigger  string
		verified bool
		want     bool
	}{
		{VerificationModeFirstBuild, BuildTriggerManual, false, true},
		{VerificationModeFirstBuild, BuildTriggerRevision, false, true},
		{VerificationModeFirstBuild, BuildTriggerRescan, false, true},
		{VerificationModeFirstBuild, BuildTriggerManual, true, false},
		{VerificationModeFirstBuild, BuildTriggerRuntimePublished, false, false},
		{VerificationModeFirstBuild, BuildTriggerRuntimeBlocked, false, false},
		{VerificationModeEveryBuild, BuildTriggerManual, true, true},
		{VerificationModeEveryBuild, BuildTriggerRuntimePublished, true, true},
		{VerificationModeEveryBuild, BuildTriggerRuntimeBlocked, false, true},
		{VerificationModeEveryBuild, BuildTriggerRescan, true, true},
		{VerificationModeNever, BuildTriggerManual, false, false},
		{VerificationModeNever, BuildTriggerRescan, false, false},
		{VerificationModeNever, BuildTriggerRuntimePublished, false, false},
	} {
		if got := VerificationRequired(c.mode, c.trigger, c.verified); got != c.want {
			t.Errorf("VerificationRequired(%s, %s, %v) = %v", c.mode, c.trigger, c.verified, got)
		}
	}
	if v, ok := ResolveImageVerifier(ImageVerifier{ProjectID: "prj_a", OwnerID: "usr_a", InstanceClass: "c"}, "prj_b", "usr_b"); !ok || v.ProjectID != "prj_a" {
		t.Fatalf("configured verifier: %+v", v)
	}
	if v, ok := ResolveImageVerifier(ImageVerifier{}, "prj_b", "usr_b"); !ok || v.ProjectID != "prj_b" || v.OwnerID != "usr_b" {
		t.Fatalf("project image defaults to its project and the submitter: %+v", v)
	}
	if _, ok := ResolveImageVerifier(ImageVerifier{}, "", "usr_b"); ok {
		t.Fatal("tenant-wide image without settings is not verified online")
	}
	if got := ImageTag(2, "1.4.0+build/7", PlatformAMD64); got != "r2-1.4.0-build-7-amd64" {
		t.Fatalf("ImageTag = %s", got)
	}
}

func TestCheckImageLayerEntry(t *testing.T) {
	dir := func(mode int64) ImageFileInfo { return ImageFileInfo{Type: ImageFileDir, Mode: mode} }
	file := ImageFileInfo{Type: ImageFileRegular, Mode: 0o755}
	base := ImageBaseIndex{Files: map[string]ImageFileInfo{
		"/opt": dir(0o755), "/opt/opengent": dir(0o755), "/opt/opengent/runtime": dir(0o755), "/opt/opengent/runtime/og-init": file,
		"/usr": dir(0o755), "/usr/local": dir(0o755), "/usr/local/bin": dir(0o755),
		"/usr/local/bin/t3": {Type: ImageFileSymlink, Mode: 0o777, Linkname: "/opt/t3/t3"}, "/etc": dir(0o755),
		"/etc/t3code":             dir(0o755),
		"/etc/t3code/policy.json": {Type: ImageFileSymlink, Mode: 0o777, Linkname: "/run/opengent/t3code-policy.json"},
	}}
	cases := []struct {
		name string
		e    ImageLayerEntry
		bad  bool
	}{
		{"modify og-init", ImageLayerEntry{Path: "/opt/opengent/runtime/og-init", Info: file}, true},
		{"delete t3", ImageLayerEntry{Path: "/usr/local/bin/t3", Whiteout: true}, true},
		{"hide platform dir", ImageLayerEntry{Path: "/opt/opengent", Opaque: true}, true},
		{"replace /opt with a symlink", ImageLayerEntry{Path: "/opt", Info: ImageFileInfo{Type: ImageFileSymlink, Linkname: "/tmp"}}, true},
		{"delete /usr/local", ImageLayerEntry{Path: "/usr/local", Whiteout: true}, true},
		{"chmod platform dir", ImageLayerEntry{Path: "/usr/local/bin", Info: dir(0o777)}, true},
		{"chown ancestor", ImageLayerEntry{Path: "/opt", Info: ImageFileInfo{Type: ImageFileDir, Mode: 0o755, UID: 1000}}, true},
		{"ld.so.preload", ImageLayerEntry{Path: "/etc/ld.so.preload", Info: file}, true},
		{"chmod /etc/t3code", ImageLayerEntry{Path: "/etc/t3code", Info: dir(0o777)}, true},
		{"chown /etc/t3code", ImageLayerEntry{Path: "/etc/t3code", Info: ImageFileInfo{Type: ImageFileDir, Mode: 0o755, UID: 10001}}, true},
		{"replace /etc/t3code/policy.json symlink with regular file", ImageLayerEntry{Path: "/etc/t3code/policy.json", Info: ImageFileInfo{Type: ImageFileRegular, Mode: 0o644}}, true},
		{"delete /etc/t3code/policy.json", ImageLayerEntry{Path: "/etc/t3code/policy.json", Whiteout: true}, true},
		{"new npm binary", ImageLayerEntry{Path: "/usr/local/bin/pnpm", Info: ImageFileInfo{Type: ImageFileSymlink}}, false},
		{"unchanged dir entry", ImageLayerEntry{Path: "/usr/local/bin", Info: dir(0o755)}, false},
		{"unchanged ancestor", ImageLayerEntry{Path: "/etc", Info: dir(0o755)}, false},
		{"apt file in /usr/bin", ImageLayerEntry{Path: "/usr/bin/psql", Info: file}, false},
		{"opaque unrelated dir", ImageLayerEntry{Path: "/var/cache/apt", Opaque: true}, false},
		{"whiteout new file", ImageLayerEntry{Path: "/opt/opengent/runtime/tmp.txt", Whiteout: true}, false},
	}
	for _, c := range cases {
		if v := CheckImageLayerEntry(c.e, base); (v != nil) != c.bad {
			t.Errorf("%s: violation %+v, want bad=%v", c.name, v, c.bad)
		} else if v != nil && v.Code != BuildErrProtectedPath {
			t.Errorf("%s: code %s", c.name, v.Code)
		}
	}
}

func TestCheckImageConfigAndAccounts(t *testing.T) {
	seal := []string{"tini", "--", "/opt/opengent/runtime/og-init"}
	base := ImageConfigView{Entrypoint: seal, Env: []string{"PATH=/usr/bin", "LANG=C.UTF-8"}}
	if v := CheckImageConfig(base, ImageConfigView{Entrypoint: seal, User: "root", Env: []string{"LANG=C.UTF-8", "PATH=/usr/bin"}}); len(v) != 0 {
		t.Fatalf("same config: %+v", v)
	}
	for name, built := range map[string]ImageConfigView{
		"entrypoint": {Entrypoint: []string{"/bin/sh"}, Env: base.Env},
		"user":       {Entrypoint: seal, User: "agent", Env: base.Env},
		"env":        {Entrypoint: seal, Env: append([]string{"LD_PRELOAD=/x.so"}, base.Env...)},
		"cmd":        {Entrypoint: seal, Cmd: []string{"sleep"}, Env: base.Env},
		"workdir":    {Entrypoint: seal, WorkingDir: "/srv", Env: base.Env},
		"volumes":    {Entrypoint: seal, Volumes: []string{"/data"}, Env: base.Env},
	} {
		if v := CheckImageConfig(base, built); len(v) == 0 || v[0].Code != BuildErrConfigModified {
			t.Errorf("%s change must be rejected: %+v", name, v)
		}
	}
	passwd := "root:x:0:0:" + //nolint:gosec // /etc/passwd 测试夹具，不是凭据
		"root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/var/lib/opengent-runtime:/usr/sbin/nologin\n"
	if v := CheckImageAccounts("passwd", passwd, passwd+"postgres:x:105:110::/var/lib/postgresql:/bin/bash\n"); len(v) != 0 {
		t.Fatalf("apt system user allowed: %+v", v)
	}
	for name, built := range map[string]string{
		"agent uid changed":  strings.Replace(passwd, "agent:x:10001", "agent:x:0", 1),
		"root shell changed": strings.Replace(passwd, "/root:/bin/bash", "/root:/bin/sh", 1),
		"agent removed":      strings.Replace(passwd, "agent:x:10001:10001::/home/agent:/bin/bash\n", "", 1),
		"uid 0 reused":       passwd + "toor:x:0:0::/root:/bin/bash\n",
		"agent uid reused":   passwd + "evil:x:10001:10001::/home/evil:/bin/bash\n",
	} {
		if v := CheckImageAccounts("passwd", passwd, built); len(v) == 0 || v[0].Code != BuildErrUsersModified {
			t.Errorf("%s must be rejected: %+v", name, v)
		}
	}
	if m, ok := NormalizeImageMode(0o4755); !ok || m != 0o755 {
		t.Fatalf("setuid not stripped: %o", m)
	}
	if m, ok := NormalizeImageMode(0o2775); !ok || m != 0o775 {
		t.Fatalf("setgid not stripped: %o", m)
	}
	if _, ok := NormalizeImageMode(0o1777); ok {
		t.Fatal("sticky bit is kept")
	}
	if CleanImagePath("./usr/bin/x") != "/usr/bin/x" || CleanImagePath("../etc/passwd") != "/etc/passwd" {
		t.Fatalf("clean paths: %q %q", CleanImagePath("./usr/bin/x"), CleanImagePath("../etc/passwd"))
	}
}
