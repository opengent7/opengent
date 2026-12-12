package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func validSpec() CustomImageSpec {
	return CustomImageSpec{
		Version:     1,
		Apt:         []string{"postgresql-client", "openjdk-21-jdk-headless", "git=1:2.47.2-0.1"},
		Npm:         []string{"pnpm@9.15.0", "@anthropic-ai/sdk@0.30.1", "typescript@latest"},
		Pip:         []string{"poetry==1.8.3", "uvicorn[standard]==0.30.0", "requests"},
		Env:         map[string]string{"JAVA_HOME": "/usr/lib/jvm/java-21-openjdk-amd64", "GREETING": "it's ok"},
		PathPrepend: []string{"/opt/tools/bin"},
		Files: []CustomImageFile{
			{Path: "/etc/pip.conf", Mode: "644", Content: "[global]\nindex-url = https://mirrors.example.com/pypi/simple\n"},
			{Path: "/opt/tools/bin/hello", Mode: "0755", Content: "#!/bin/sh\necho hello\n"},
		},
		Run: []string{"curl -fsSL https://example.com/tool-1.2.3.tar.gz | tar -xz -C /opt/tools", "echo \"done\" > /opt/tools/VERSION"},
	}
}

func TestCustomImageSpecValidate(t *testing.T) {
	if v := validSpec().Validate(); len(v) != 0 {
		t.Fatalf("valid spec reported violations: %v", v)
	}
	long := strings.Repeat("a", maxRunBytes+1)
	many := func(n int, f func(i int) string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	cases := []struct {
		name   string
		mutate func(s *CustomImageSpec)
		field  string
	}{
		{"version", func(s *CustomImageSpec) { s.Version = 3 }, "version"},
		{"apt uppercase", func(s *CustomImageSpec) { s.Apt = []string{"Postgres"} }, "apt[0]"},
		{"apt option", func(s *CustomImageSpec) { s.Apt = []string{"--allow-unauthenticated"} }, "apt[0]"},
		{"apt shell", func(s *CustomImageSpec) { s.Apt = []string{"git;rm -rf /"} }, "apt[0]"},
		{"apt duplicate", func(s *CustomImageSpec) { s.Apt = []string{"git", "git"} }, "apt[1]"},
		{"apt too many", func(s *CustomImageSpec) {
			s.Apt = many(maxAptPackages+1, func(i int) string { return fmt.Sprintf("p%d", i) })
		}, "apt"},
		{"npm without version", func(s *CustomImageSpec) { s.Npm = []string{"pnpm"} }, "npm[0]"},
		{"npm git", func(s *CustomImageSpec) { s.Npm = []string{"git+https://github.com/a/b.git"} }, "npm[0]"},
		{"npm url", func(s *CustomImageSpec) { s.Npm = []string{"pkg@https://example.com/p.tgz"} }, "npm[0]"},
		{"npm path", func(s *CustomImageSpec) { s.Npm = []string{"./local"} }, "npm[0]"},
		{"npm range", func(s *CustomImageSpec) { s.Npm = []string{"pnpm@^9.0.0"} }, "npm[0]"},
		{"npm too many", func(s *CustomImageSpec) {
			s.Npm = many(maxNpmPackages+1, func(i int) string { return fmt.Sprintf("p%d@1", i) })
		}, "npm"},
		{"pip url", func(s *CustomImageSpec) { s.Pip = []string{"https://example.com/p.whl"} }, "pip[0]"},
		{"pip option", func(s *CustomImageSpec) { s.Pip = []string{"--index-url=https://x"} }, "pip[0]"},
		{"pip range", func(s *CustomImageSpec) { s.Pip = []string{"poetry>=1.0"} }, "pip[0]"},
		{"pip too many", func(s *CustomImageSpec) {
			s.Pip = many(maxPipPackages+1, func(i int) string { return fmt.Sprintf("p%d", i) })
		}, "pip"},
		{"env lowercase", func(s *CustomImageSpec) { s.Env = map[string]string{"java_home": "x"} }, "env.java_home"},
		{"env PATH", func(s *CustomImageSpec) { s.Env = map[string]string{"PATH": "/x"} }, "env.PATH"},
		{"env LD_PRELOAD", func(s *CustomImageSpec) { s.Env = map[string]string{"LD_PRELOAD": "/x.so"} }, "env.LD_PRELOAD"},
		{"env OPENGENT", func(s *CustomImageSpec) { s.Env = map[string]string{"OPENGENT_X": "1"} }, "env.OPENGENT_X"},
		{"env T3", func(s *CustomImageSpec) { s.Env = map[string]string{"T3CODE_HOME": "/x"} }, "env.T3CODE_HOME"},
		{"env proxy", func(s *CustomImageSpec) { s.Env = map[string]string{"HTTPS_PROXY": "http://x"} }, "env.HTTPS_PROXY"},
		{"env node options", func(s *CustomImageSpec) { s.Env = map[string]string{"NODE_OPTIONS": "--require x"} }, "env.NODE_OPTIONS"},
		{"env denied og-init", func(s *CustomImageSpec) { s.Env = map[string]string{"BASH_ENV": "/x"} }, "env.BASH_ENV"},
		{"env anthropic", func(s *CustomImageSpec) { s.Env = map[string]string{"ANTHROPIC_BASE_URL": "https://x"} }, "env.ANTHROPIC_BASE_URL"},
		{"env openai", func(s *CustomImageSpec) { s.Env = map[string]string{"OPENAI_API_KEY": "x"} }, "env.OPENAI_API_KEY"},
		{"env value too long", func(s *CustomImageSpec) { s.Env = map[string]string{"X": strings.Repeat("a", maxEnvValueBytes+1)} }, "env.X"},
		{"env value NUL", func(s *CustomImageSpec) { s.Env = map[string]string{"X": "a\x00b"} }, "env.X"},
		{"env secret", func(s *CustomImageSpec) { s.Env = map[string]string{"TOKEN": "ghp_" + strings.Repeat("a", 36)} }, "env.TOKEN"},
		{"env too many", func(s *CustomImageSpec) {
			s.Env = map[string]string{}
			for i := 0; i <= maxEnvVars; i++ {
				s.Env[fmt.Sprintf("V%d", i)] = "x"
			}
		}, "env"},
		{"path relative", func(s *CustomImageSpec) { s.PathPrepend = []string{"opt/bin"} }, "path_prepend[0]"},
		{"path unclean", func(s *CustomImageSpec) { s.PathPrepend = []string{"/opt/../bin"} }, "path_prepend[0]"},
		{"path colon", func(s *CustomImageSpec) { s.PathPrepend = []string{"/opt/a:/opt/b"} }, "path_prepend[0]"},
		{"path dollar", func(s *CustomImageSpec) { s.PathPrepend = []string{"/opt/$HOME"} }, "path_prepend[0]"},
		{"path home", func(s *CustomImageSpec) { s.PathPrepend = []string{"/home/agent/bin"} }, "path_prepend[0]"},
		{"path workspace", func(s *CustomImageSpec) { s.PathPrepend = []string{"/workspace/bin"} }, "path_prepend[0]"},
		{"path tmp", func(s *CustomImageSpec) { s.PathPrepend = []string{"/tmp"} }, "path_prepend[0]"},
		{"path run", func(s *CustomImageSpec) { s.PathPrepend = []string{"/run/x"} }, "path_prepend[0]"},
		{"path duplicate", func(s *CustomImageSpec) { s.PathPrepend = []string{"/opt/a", "/opt/a"} }, "path_prepend[1]"},
		{"file relative", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "etc/x", Content: "x"}} }, "files[0].path"},
		{"file traversal", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/etc/../opt/opengent/x", Content: "x"}} }, "files[0].path"},
		{"file og-init", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/opt/opengent/runtime/og-init", Content: "x"}}
		}, "files[0].path"},
		{"file t3", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/usr/local/bin/t3", Content: "x"}} }, "files[0].path"},
		{"file ld preload", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/etc/ld.so.preload", Content: "x"}} }, "files[0].path"},
		{"file passwd", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/etc/passwd", Content: "x"}} }, "files[0].path"},
		{"file profile", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: ImageProfilePath, Content: "x"}} }, "files[0].path"},
		{"file home mount", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/home/agent/.bashrc", Content: "x"}} }, "files[0].path"},
		{"file workspace mount", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/workspace/a", Content: "x"}} }, "files[0].path"},
		{"file secrets mount", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/run/opengent/secrets/x", Content: "x"}}
		}, "files[0].path"},
		{"file runtime state", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/var/lib/opengent-runtime/x", Content: "x"}}
		}, "files[0].path"},
		{"file duplicate", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/etc/a", Content: "x"}, {Path: "/etc/a", Content: "y"}}
		}, "files[1].path"},
		{"file setuid", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/etc/a", Mode: "4755", Content: "x"}} }, "files[0].mode"},
		{"file setgid", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/etc/a", Mode: "2755", Content: "x"}} }, "files[0].mode"},
		{"file bad mode", func(s *CustomImageSpec) { s.Files = []CustomImageFile{{Path: "/etc/a", Mode: "rwx", Content: "x"}} }, "files[0].mode"},
		{"file private key", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/etc/a", Content: "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n"}}
		}, "files[0].content"},
		{"file npm token", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/usr/local/etc/npmrc", Content: "//registry.example.com/:_authToken=abc123\n"}}
		}, "files[0].content"},
		{"file url password", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/etc/pip.conf", Content: "index-url = https://user:" + "pass@mirror.example.com/simple\n"}}
		}, "files[0].content"},
		{"file aws key", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/etc/a", Content: "AKIAABCDEFGHIJKLMNOP"}}
		}, "files[0].content"},
		{"files too many", func(s *CustomImageSpec) {
			s.Files = nil
			for i := 0; i <= maxFiles; i++ {
				s.Files = append(s.Files, CustomImageFile{Path: fmt.Sprintf("/etc/f%d", i), Content: "x"})
			}
		}, "files"},
		{"files too large", func(s *CustomImageSpec) {
			s.Files = []CustomImageFile{{Path: "/etc/a", Content: strings.Repeat("a", maxFilesBytes)}, {Path: "/etc/b", Content: "b"}}
		}, "files"},
		{"run empty", func(s *CustomImageSpec) { s.Run = []string{"  "} }, "run[0]"},
		{"run too long", func(s *CustomImageSpec) { s.Run = []string{long} }, "run[0]"},
		{"run NUL", func(s *CustomImageSpec) { s.Run = []string{"echo \x00"} }, "run[0]"},
		{"run secret", func(s *CustomImageSpec) {
			s.Run = []string{"curl -H 'Authorization: token ghp_" + strings.Repeat("b", 36) + "' https://x"}
		}, "run[0]"},
		{"run too many", func(s *CustomImageSpec) { s.Run = many(maxRunCommands+1, func(int) string { return "true" }) }, "run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := validSpec()
			c.mutate(&s)
			v := s.Validate()
			found := false
			for _, x := range v {
				if x.Field == c.field {
					found = true
				}
			}
			if !found {
				t.Fatalf("want violation at %s, got %v", c.field, v)
			}
		})
	}
}

func TestCustomImageSpecAllowedEdgeCases(t *testing.T) {
	s := CustomImageSpec{
		Version: 1,
		Env:     map[string]string{"LANG": "en_US.UTF-8", "MAVEN_OPTS": "-Xmx1g"},
		Files: []CustomImageFile{
			{Path: "/etc/apt/sources.list.d/mirror.list", Content: "deb https://mirrors.example.com/debian trixie main\n"},
			{Path: "/usr/local/etc/npmrc", Content: "registry=https://registry.npmmirror.com/\n"},
			{Path: "/root/.config/x", Mode: "0600", Content: ""},
		},
		PathPrepend: []string{"/usr/lib/jvm/java-21/bin", "/opt/opengent-tools/bin"},
	}
	if v := s.Validate(); len(v) != 0 {
		t.Fatalf("unexpected violations: %v", v)
	}
	if (CustomImageSpec{Version: 1}).Validate() != nil {
		t.Fatal("an empty spec is valid")
	}
}

func TestParseCustomImageSpec(t *testing.T) {
	if _, err := ParseCustomImageSpec([]byte(`{"version":1,"apt":["git"]}`)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"version":1,"dockerfile":"FROM x"}`, `{"version":1}{}`, `[]`, `{"version":"1"}`} {
		if _, err := ParseCustomImageSpec([]byte(raw)); !errors.Is(err, ErrInvalidCustomImageSpec) {
			t.Errorf("%s: want ErrInvalidCustomImageSpec, got %v", raw, err)
		}
	}
}

func TestCustomImageSpecHashIsCanonical(t *testing.T) {
	a := validSpec()
	b := validSpec()
	b.Files[0].Mode = "0644"
	b.Env = map[string]string{"GREETING": "it's ok", "JAVA_HOME": "/usr/lib/jvm/java-21-openjdk-amd64"}
	if a.Hash() != b.Hash() {
		t.Fatal("equivalent specs must hash the same")
	}
	if (CustomImageSpec{Version: 1, Apt: []string{}}).Hash() != (CustomImageSpec{Version: 1}).Hash() {
		t.Fatal("empty and missing lists must hash the same")
	}
	c := validSpec()
	c.Apt = []string{"openjdk-21-jdk-headless", "postgresql-client", "git=1:2.47.2-0.1"}
	if a.Hash() == c.Hash() {
		t.Fatal("package order is part of the spec")
	}
	back, err := ParseCustomImageSpec(a.CanonicalJSON())
	if err != nil || back.Hash() != a.Hash() {
		t.Fatalf("round trip: %v", err)
	}
}

func TestRenderCustomImage(t *testing.T) {
	r, v, err := RenderCustomImage(validSpec())
	if err != nil || v != nil {
		t.Fatalf("render: %v %v", err, v)
	}
	want := "# Rendered by OpenGent from custom image spec v1 (sha256:" + validSpec().Hash() + "). Do not edit.\n" +
		"# FROM base is bound to the pinned Runtime image digest at build time.\n" +
		"FROM base\n" +
		"USER root\n" +
		"COPY files/ /\n" +
		"COPY opengent-image.sh /etc/profile.d/50-opengent-image.sh\n" +
		"RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends 'postgresql-client' 'openjdk-21-jdk-headless' 'git=1:2.47.2-0.1' && rm -rf /var/lib/apt/lists/*\n" +
		"RUN npm install -g 'pnpm@9.15.0' '@anthropic-ai/sdk@0.30.1' 'typescript@latest' && npm cache clean --force\n" +
		"RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends python3-pip && rm -rf /var/lib/apt/lists/* && pip install --break-system-packages --no-cache-dir 'poetry==1.8.3' 'uvicorn[standard]==0.30.0' 'requests'\n" +
		`RUN ["/bin/bash", "-eo", "pipefail", "-c", "curl -fsSL https://example.com/tool-1.2.3.tar.gz | tar -xz -C /opt/tools"]` + "\n" +
		`RUN ["/bin/bash", "-eo", "pipefail", "-c", "echo \"done\" > /opt/tools/VERSION"]` + "\n" +
		"# OpenGent platform seal (not editable).\n" +
		"USER root\n" +
		`ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]` + "\n"
	if r.Dockerfile != want {
		t.Fatalf("dockerfile:\n%s\nwant:\n%s", r.Dockerfile, want)
	}
	wantProfile := "# Generated by OpenGent from the custom image spec. Do not edit.\n" +
		"export GREETING='it'\\''s ok'\n" +
		"export JAVA_HOME='/usr/lib/jvm/java-21-openjdk-amd64'\n" +
		"export PATH=\"/opt/opengent/bin:/opt/tools/bin:$PATH\"\n"
	if r.ProfileScript != wantProfile {
		t.Fatalf("profile:\n%s\nwant:\n%s", r.ProfileScript, wantProfile)
	}
	if len(r.Files) != 3 || r.Files[0] != (ContextFile{Path: "files/etc/pip.conf", Mode: "0644", Content: validSpec().Files[0].Content}) ||
		r.Files[1].Mode != "0755" || r.Files[2].Path != "opengent-image.sh" {
		t.Fatalf("context files: %+v", r.Files)
	}
	for i := 0; i < 20; i++ {
		again, _, _ := RenderCustomImage(validSpec())
		if again.Dockerfile != r.Dockerfile || again.ProfileScript != r.ProfileScript {
			t.Fatal("rendering is not deterministic")
		}
	}
}

func TestRenderCustomImageMinimalAndInvalid(t *testing.T) {
	r, _, err := RenderCustomImage(CustomImageSpec{Version: 1, Apt: []string{"jq"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Dockerfile, "COPY") || r.ProfileScript != "" || len(r.Files) != 0 ||
		strings.Contains(r.Dockerfile, "npm") || strings.Contains(r.Dockerfile, "pip install") {
		t.Fatalf("minimal spec rendered unexpected steps:\n%s", r.Dockerfile)
	}
	r, _, err = RenderCustomImage(CustomImageSpec{Version: 1, Run: []string{"echo $HOME\nUSER agent\nENTRYPOINT [\"sh\"]"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Dockerfile, `RUN ["/bin/bash", "-eo", "pipefail", "-c", "echo $HOME\nUSER agent\nENTRYPOINT [\"sh\"]"]`) ||
		strings.Count(r.Dockerfile, "\nUSER ") != 2 || strings.Count(r.Dockerfile, "\nENTRYPOINT ") != 1 {
		t.Fatalf("run command escaped into Dockerfile instructions:\n%s", r.Dockerfile)
	}
	_, v, err := RenderCustomImage(CustomImageSpec{Version: 1, Apt: []string{"BAD"}})
	if !errors.Is(err, ErrSpecViolations) || len(v) != 1 || v[0].Field != "apt[0]" {
		t.Fatalf("invalid spec: %v %v", err, v)
	}
}

func TestRevisionApprovalStateMachine(t *testing.T) {
	initial := []struct {
		project, require, admin bool
		want                    string
	}{
		{false, true, true, ApprovalNotRequired},
		{false, true, false, ApprovalNotRequired},
		{false, false, false, ApprovalNotRequired},
		{true, false, false, ApprovalNotRequired},
		{true, false, true, ApprovalNotRequired},
		{true, true, true, ApprovalApproved},
		{true, true, false, ApprovalPending},
	}
	for _, c := range initial {
		if got := InitialRevisionApproval(c.project, c.require, c.admin); got != c.want {
			t.Errorf("InitialRevisionApproval(%v,%v,%v) = %s, want %s", c.project, c.require, c.admin, got, c.want)
		}
	}
	transitions := []struct {
		from    string
		approve bool
		want    string
		err     bool
	}{
		{ApprovalPending, true, ApprovalApproved, false},
		{ApprovalPending, false, ApprovalRejected, false},
		{ApprovalApproved, true, ApprovalApproved, true},
		{ApprovalApproved, false, ApprovalApproved, true},
		{ApprovalRejected, true, ApprovalRejected, true},
		{ApprovalRejected, false, ApprovalRejected, true},
		{ApprovalNotRequired, true, ApprovalNotRequired, true},
		{ApprovalNotRequired, false, ApprovalNotRequired, true},
	}
	for _, c := range transitions {
		got, err := ReviewRevision(c.from, c.approve)
		if got != c.want || (err != nil) != c.err || (err != nil && !errors.Is(err, ErrRevisionNotPending)) {
			t.Errorf("ReviewRevision(%s,%v) = %s, %v", c.from, c.approve, got, err)
		}
	}
	for status, want := range map[string][2]bool{
		ApprovalNotRequired: {true, true}, ApprovalApproved: {true, true}, ApprovalPending: {false, true}, ApprovalRejected: {false, false},
	} {
		if RevisionPublishable(status) != want[0] || RevisionBuildable(status) != want[1] {
			t.Errorf("%s: publishable=%v buildable=%v", status, RevisionPublishable(status), RevisionBuildable(status))
		}
	}
}

func TestBuildInProgress(t *testing.T) {
	for _, s := range []string{BuildQueued, BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing, BuildVerifying} {
		if !BuildInProgress(s) {
			t.Errorf("%s should be in progress", s)
		}
	}
	for _, s := range []string{BuildSucceeded, BuildFailed, BuildRejected, BuildCancelled, BuildPruned} {
		if BuildInProgress(s) {
			t.Errorf("%s should be terminal", s)
		}
	}
}

func TestValidBuildStatus(t *testing.T) {
	for _, s := range []string{
		BuildQueued, BuildPreparing, BuildBuilding, BuildScanning, BuildPublishing, BuildVerifying, BuildBuilt,
		BuildSucceeded, BuildFailed, BuildRejected, BuildCancelled, BuildPruned,
	} {
		if !ValidBuildStatus(s) {
			t.Errorf("%s should be valid", s)
		}
	}
	for _, s := range []string{"", "running", "QUEUED"} {
		if ValidBuildStatus(s) {
			t.Errorf("%q should be invalid", s)
		}
	}
}

func TestValidCustomImageKey(t *testing.T) {
	for k, want := range map[string]bool{"java-21": true, "a": true, "": false, "Java": false, "-x": false, strings.Repeat("a", 63): true, strings.Repeat("a", 64): false} {
		if ValidCustomImageKey(k) != want {
			t.Errorf("%q: want %v", k, want)
		}
	}
}

func TestParseImagePolicy(t *testing.T) {
	for raw, want := range map[string]bool{"": true, "{}": true, `{"require_project_approval": false}`: false, `{"require_project_approval": true}`: true} {
		p, err := ParseImagePolicy([]byte(raw))
		if err != nil || p.RequireProjectApproval != want {
			t.Errorf("%q: %+v %v", raw, p, err)
		}
	}
	p, err := ParseImagePolicy([]byte(`{"require_project_approval": false, "scan_block_severity": "HIGH", "future_policy_key": {"x": 1}}`))
	if err != nil || p.RequireProjectApproval || p.ScanBlockSeverity != SeverityHigh || !p.AllowScanWaiver {
		t.Fatalf("unknown key: %+v %v", p, err)
	}
	for _, raw := range []string{
		`{"future_policy_key": 1, "scan_block_severity": "SEVERE"}`, `{"require_project_approval": "yes"}`, `[]`, `{"a": 1} {}`,
	} {
		if _, err := ParseImagePolicy([]byte(raw)); !errors.Is(err, ErrInvalidImagePolicy) {
			t.Errorf("%s: want ErrInvalidImagePolicy, got %v", raw, err)
		}
	}
}

func TestParseImageBuildSettings(t *testing.T) {
	s, err := ParseImageBuildSettings(nil)
	if err != nil || s.MaxConcurrentPerTenant != 1 || s.BuildTimeoutMinutes != 30 || s.TotalTimeoutMinutes != 45 ||
		s.CPUCores != 2 || s.MemoryGiB != 4 || s.MaxAddedGiB != 4 || s.LogRetentionDays != 30 ||
		len(s.Platforms) != 1 || s.Platforms[0] != PlatformAMD64 || !s.AllowScanWaiver {
		t.Fatalf("defaults: %+v %v", s, err)
	}
	s, err = ParseImageBuildSettings([]byte(`{"max_concurrent_per_tenant": 2, "platforms": ["linux/amd64", "linux/arm64"]}`))
	if err != nil || s.MaxConcurrentPerTenant != 2 || len(s.Platforms) != 2 || s.CPUCores != 2 {
		t.Fatalf("overlay: %+v %v", s, err)
	}
	for _, raw := range []string{
		`{"cpu_cores": 0}`, `{"build_timeout_minutes": 50}`, `{"platforms": []}`, `{"platforms": ["linux/s390x"]}`,
		`{"platforms": ["linux/amd64", "linux/amd64"]}`, `{"future_setting": true, "cpu_cores": -1}`, `{"log_mib": "10"}`,
	} {
		if _, err := ParseImageBuildSettings([]byte(raw)); !errors.Is(err, ErrInvalidImageBuildSettings) {
			t.Errorf("%s: want ErrInvalidImageBuildSettings, got %v", raw, err)
		}
	}
	s, err = ParseImageBuildSettings([]byte(`{"max_concurrent_per_tenant": 3, "future_setting": {"gpu": true}, "enabled": true}`))
	if err != nil || s.MaxConcurrentPerTenant != 3 || s.CPUCores != 2 || len(s.Platforms) != 1 {
		t.Fatalf("unknown key: %+v %v", s, err)
	}
}

func TestQuotasImageFields(t *testing.T) {
	q, err := ParseQuotas([]byte(`{"custom_images": 10, "image_storage_gib": 20, "image_build_minutes": 600}`))
	if err != nil || *q.CustomImages != 10 || *q.ImageStorageGiB != 20 || *q.ImageBuildMinutes != 600 {
		t.Fatalf("parse: %+v %v", q, err)
	}
	if _, err := ParseQuotas([]byte(`{"custom_images": -1}`)); !errors.Is(err, ErrInvalidQuotas) {
		t.Fatalf("negative: %v", err)
	}
	five := int64(5)
	if got := q.Overlay(Quotas{CustomImages: &five}); *got.CustomImages != 5 || *got.ImageStorageGiB != 20 {
		t.Fatalf("overlay: %+v", got)
	}
}

func TestCustomImageSpecV2Providers(t *testing.T) {
	// v1 rejects providers field.
	v1Bad := CustomImageSpec{Version: 1, Providers: &[]string{"codex"}}
	if vs := v1Bad.Validate(); len(vs) == 0 || vs[0].Field != "providers" {
		t.Fatalf("v1 with providers: want providers violation, got %+v", vs)
	}

	// v2 with empty providers [] means 0-provider base; distinct from nil (full).
	emptyProviders := []string{}
	v2Base := CustomImageSpec{Version: 2, Providers: &emptyProviders}
	if vs := v2Base.Validate(); len(vs) != 0 {
		t.Fatalf("v2 base violations: %+v", vs)
	}
	if v2Base.VariantKey() != RuntimeVariantBase {
		t.Fatalf("v2Base.VariantKey() = %q, want %q", v2Base.VariantKey(), RuntimeVariantBase)
	}
	v2FullDefault := CustomImageSpec{Version: 2}
	if v2FullDefault.VariantKey() != "" {
		t.Fatalf("v2FullDefault.VariantKey() = %q, want empty", v2FullDefault.VariantKey())
	}
	if v2Base.Hash() == v2FullDefault.Hash() {
		t.Fatal("v2 empty providers [] must hash differently from omitted providers")
	}

	// v2 with unordered providers normalizes deterministically and renders FROM base.
	p1 := []string{"codex", "claude-code"}
	p2 := []string{"claude-code", "codex"}
	s1 := CustomImageSpec{Version: 2, Providers: &p1}
	s2 := CustomImageSpec{Version: 2, Providers: &p2}
	if s1.Hash() != s2.Hash() || s1.VariantKey() != "claude-code+codex" {
		t.Fatalf("normalized hash/variant mismatch: %s vs %s (%q)", s1.Hash(), s2.Hash(), s1.VariantKey())
	}
	back, err := ParseCustomImageSpec(v2Base.CanonicalJSON())
	if err != nil || back.Providers == nil || len(*back.Providers) != 0 {
		t.Fatalf("round trip v2 base: err=%v providers=%#v", err, back.Providers)
	}
	rendered, vs, err := RenderCustomImage(s1)
	if err != nil || len(vs) != 0 {
		t.Fatalf("render v2: %v %+v", err, vs)
	}
	if !strings.Contains(rendered.Dockerfile, "custom image spec v2") || !strings.Contains(rendered.Dockerfile, "\nFROM base\n") {
		t.Fatalf("unexpected v2 dockerfile:\n%s", rendered.Dockerfile)
	}

	// Rejects unknown or duplicate providers.
	bad := []string{"codex", "unknown", "codex"}
	if vs := (CustomImageSpec{Version: 2, Providers: &bad}).Validate(); len(vs) != 2 {
		t.Fatalf("bad providers violations = %+v, want 2", vs)
	}
}
