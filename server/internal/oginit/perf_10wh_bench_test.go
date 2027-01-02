package oginit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

func buildBenchRevokeSessionsFixture(tb testing.TB, userSessions int, delaySec string) *AgentExec {
	tb.Helper()
	dir := tb.TempDir()
	bin := filepath.Join(dir, "t3")

	type sessEntry struct {
		SessionID string   `json:"sessionId"`
		Scopes    []string `json:"scopes,omitempty"`
		Client    struct {
			Label string `json:"label"`
		} `json:"client"`
	}
	var list []sessEntry
	helpers := map[string]helperSession{}
	nowMS := time.Now().Add(time.Hour).UnixMilli()
	for i, h := range []struct {
		id, label, scope string
	}{
		{"helper-admin", "opengent-admin", "access:write"},
		{"helper-drain", "opengent-drain", "environment:maintain"},
		{"helper-activity", "opengent-activity", "orchestration:read"},
	} {
		var se sessEntry
		se.SessionID = h.id
		se.Scopes = []string{h.scope}
		se.Client.Label = h.label
		list = append(list, se)
		helpers[h.id] = helperSession{
			Label:     h.label,
			Digest:    strings.Repeat(fmt.Sprintf("%x", i+1), 64),
			ExpiresAt: nowMS,
		}
	}
	for i := 0; i < userSessions; i++ {
		var se sessEntry
		se.SessionID = fmt.Sprintf("sess_%03d", i)
		se.Scopes = []string{"access:write"}
		se.Client.Label = "opengent"
		list = append(list, se)
	}
	listJSON, err := json.Marshal(list)
	if err != nil {
		tb.Fatal(err)
	}
	sessionsPath := filepath.Join(dir, "sessions.json")
	if err := os.WriteFile(sessionsPath, listJSON, 0o600); err != nil {
		tb.Fatal(err)
	}
	helperPath := filepath.Join(dir, "t3-helper-sessions.json")
	if err := writeHelperSessions(helperPath, helpers); err != nil {
		tb.Fatal(err)
	}

	script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
case "$2 $3" in
    "session list")
        cat "%s"
        ;;
    "session revoke")
        sleep %s
        ;;
    *)
        exit 2
        ;;
esac
`, sessionsPath, delaySec)
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil { //nolint:gosec // benchmark mock executable
		tb.Fatal(err)
	}

	proc := NewProc("bench-revoke", io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil)))
	proc.currentBootID = 1
	proc.running = true
	a := &AgentExec{
		Home:            dir,
		T3Bin:           bin,
		Self:            bin,
		skipCredentials: true,
		helperPath:      helperPath,
	}
	a.replaceAuthBoot(&t3AuthBoot{
		proc:    proc,
		id:      1,
		dir:     dir,
		payload: "bench-key-payload",
		done:    make(chan struct{}),
	})
	tb.Cleanup(func() {
		a.replaceAuthBoot(&t3AuthBoot{})
	})
	return a
}

func BenchmarkPerf10WHRevokeSessions_25Sessions(b *testing.B) {
	a := buildBenchRevokeSessionsFixture(b, 25, "0.1")
	b.ReportAllocs()
	b.ResetTimer()
	var totalMS float64
	for i := 0; i < b.N; i++ {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		n, err := a.RevokeSessions(ctx, "")
		cancel()
		if err != nil {
			b.Fatal(err)
		}
		if n != 25 {
			b.Fatalf("revoked = %d, want 25", n)
		}
		totalMS += float64(time.Since(start).Microseconds()) / 1000.0
	}
	b.ReportMetric(totalMS/float64(b.N), "ms/op")
}

func buildSyntheticMountInfo(lines int) string {
	var sb strings.Builder
	sb.Grow(lines * 96)
	sb.WriteString("22 1 0:21 / / rw,relatime shared:1 - overlay overlay rw,lowerdir=/a,upperdir=/b,workdir=/c\n")
	sb.WriteString("23 22 0:22 / /run rw,nosuid,nodev shared:2 - tmpfs tmpfs rw,size=65536k,mode=755\n")
	for i := 0; i < lines-5; i++ {
		fmt.Fprintf(&sb, "%d 22 0:%d / /var/lib/kubelet/pods/pod-%04d/volumes/kubernetes.io~secret/vol-%04d ro,relatime - tmpfs tmpfs rw,size=4096k\n",
			100+i, 100+i, i, i)
	}
	sb.WriteString("901 23 0:91 / /run/opengent/runtime rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,size=16384k\n")
	sb.WriteString("902 23 0:92 / /run/opengent/secrets rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,size=16384k\n")
	sb.WriteString("903 23 0:93 / /run/opengent/t3-ephemeral rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,size=16384k\n")
	return sb.String()
}

func buildBenchProjection(tb testing.TB) *domain.ManagedProjection {
	tb.Helper()
	drivers := []struct {
		driver string
		envKey string
	}{
		{domain.ProviderDriverClaudeAgent, "ANTHROPIC_MODEL"},
		{domain.ProviderDriverCodex, "OPENAI_MODEL"},
		{domain.ProviderDriverOpenCode, "OPENAI_MODEL"},
		{domain.ProviderDriverPi, "OPENAI_MODEL"},
		{domain.ProviderDriverAntigravity, "OPENAI_MODEL"},
	}
	providers := make([]domain.ProjectedProvider, 0, len(drivers))
	for i, d := range drivers {
		models := make([]domain.ProjectedModel, 0, 10)
		for j := 0; j < 10; j++ {
			models = append(models, domain.ProjectedModel{
				Slug: fmt.Sprintf("provider-%d/model-%02d", i, j),
				Name: fmt.Sprintf("Provider %d Model %02d", i, j),
			})
		}
		providers = append(providers, domain.ProjectedProvider{
			ProviderBinding: domain.ProviderBinding{
				Driver:     d.driver,
				InstanceID: d.driver,
			},
			Models: models,
			Environment: []domain.ManagedProviderEnvVar{
				{Name: d.envKey, Value: models[0].Slug},
			},
		})
	}
	rules := make([]domain.ProjectedMCPRule, 0, 10)
	for i := 0; i < 10; i++ {
		rules = append(rules, domain.ProjectedMCPRule{
			Name:   fmt.Sprintf("mcp-server-%02d", i),
			Source: "t3",
		})
	}
	p := &domain.ManagedProjection{
		Version:            domain.ManagedProjectionVersion,
		RunOpID:            "run-bench-1",
		ConfigSeq:          42,
		PolicyGeneration:   3,
		CapabilityRevision: 12,
		Providers:          providers,
		MCP:                domain.ProjectedMCP{Rules: rules},
	}
	digest, err := domain.ManagedProjectionDigest(p)
	if err != nil {
		tb.Fatal(err)
	}
	p.NormalizedDigest = digest
	return p
}

func BenchmarkPerf10WHOpStatus_500Mounts(b *testing.B) {
	runCase := func(b *testing.B, name string, mountInfoContent string, sfsFlags uint64, sfsFlagsValid bool, wantMIReads, wantStatusReads float64) {
		b.Run(name, func(b *testing.B) {
			dir := b.TempDir()
			mountInfoPath := filepath.Join(dir, "mountinfo")
			statusPath := filepath.Join(dir, "status")
			if err := os.WriteFile(mountInfoPath, []byte(mountInfoContent), 0o600); err != nil {
				b.Fatal(err)
			}
			statusContent := "Name:\tog-init\nUmask:\t0022\nState:\tS (sleeping)\nNoNewPrivs:\t1\nCapEff:\t00000000000000c0\nCapBnd:\t00000000000000c0\n"
			if err := os.WriteFile(statusPath, []byte(statusContent), 0o600); err != nil {
				b.Fatal(err)
			}

			policyPath := filepath.Join(dir, "policy.json")
			projPath := filepath.Join(dir, "projection.json")
			proj := buildBenchProjection(b)
			rawPolicy, err := domain.MarshalManagedPolicy(domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{}))
			if err != nil {
				b.Fatal(err)
			}

			var mountReads atomic.Int64
			var statusReads atomic.Int64

			rt := &fakeRuntime{}
			ag := &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: projPath}
			srv := &Server{
				Runtime:               rt,
				Agent:                 ag,
				Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
				ManagedPolicyPath:     policyPath,
				ManagedProjectionPath: projPath,
				RuntimeStateDir:       "/run/opengent/runtime",
				SecretsDir:            "/run/opengent/secrets",
				EphemeralDir:          "/run/opengent/t3-ephemeral",
				RuntimeReady:          func(context.Context) bool { return true },
				verifyDirWithSnap: func(targetDir string, _, _ uint32, snap *tmpfsProcSnapshot) error {
					if snap.mountInfoPath == "" {
						snap.mountInfoPath = mountInfoPath
						snap.procStatusPath = statusPath
						snap.onMountInfoRead = func() { mountReads.Add(1) }
						snap.onStatusRead = func() { statusReads.Add(1) }
					}
					return verifyTmpfsMountWithSnapshot(targetDir, tmpfsMagic, sfsFlags, sfsFlagsValid, 16<<20, true, snap)
				},
			}

			startResp := srv.Handle(context.Background(), Request{
				Op:                OpStartRuntime,
				RunOpID:           proj.RunOpID,
				ConfigSeq:         proj.ConfigSeq,
				ManagedPolicy:     rawPolicy,
				ManagedProjection: proj,
				Capabilities:      json.RawMessage(`{"revision":12}`),
			})
			if !startResp.OK {
				b.Fatalf("start failed: %+v", startResp)
			}

			mountReads.Store(0)
			statusReads.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				resp := srv.Handle(context.Background(), Request{Op: OpStatus})
				if !resp.OK || resp.Status == nil || !resp.Status.RuntimeIdentityReady || !resp.Status.SecretInjectionReady || !resp.Status.T3EphemeralReady {
					b.Fatalf("unexpected status: %+v", resp)
				}
				if resp.Status.PolicyReceipt == nil || !resp.Status.PolicyReceipt.Loaded {
					b.Fatalf("unexpected policy receipt: %+v", resp.Status.PolicyReceipt)
				}
			}
			gotMI := float64(mountReads.Load()) / float64(b.N)
			gotSt := float64(statusReads.Load()) / float64(b.N)
			b.ReportMetric(gotMI, "mountinfo-reads/op")
			b.ReportMetric(gotSt, "status-reads/op")
			if gotMI != wantMIReads || gotSt != wantStatusReads {
				b.Fatalf("reads/op = (mountinfo=%.2f status=%.2f), want (%.2f, %.2f)", gotMI, gotSt, wantMIReads, wantStatusReads)
			}
		})
	}

	strictMI := buildSyntheticMountInfo(500)
	runCase(b, "StrictTmpfs", strictMI, stValid|stNoExec|stNoSuid|stNoDev, true, 1, 0)
	k8sMI := strings.ReplaceAll(strictMI, "rw,nosuid,nodev,noexec,relatime", "rw,relatime")
	runCase(b, "K8sEmptyDir", k8sMI, stValid, true, 1, 1)
}

func TestRevokeSessionsConcurrentCorrectnessAndCancellation(t *testing.T) {
	t.Parallel()

	t.Run("revokes all non-helper and expired-helper sessions concurrently", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bin := filepath.Join(dir, "t3")
		logPath := filepath.Join(dir, "revoked.log")
		now := time.Now()
		type sessEntry struct {
			SessionID string   `json:"sessionId"`
			Scopes    []string `json:"scopes,omitempty"`
			Client    struct {
				Label string `json:"label"`
			} `json:"client"`
		}
		list := make([]sessEntry, 0, 29)
		helpers := map[string]helperSession{
			"h-active":  {Label: "opengent-drain", Digest: strings.Repeat("a", 64), ExpiresAt: now.Add(time.Hour).UnixMilli()},
			"h-expired": {Label: "opengent-drain", Digest: strings.Repeat("b", 64), ExpiresAt: now.Add(-time.Minute).UnixMilli()},
		}
		addSess := func(id, label string, scopes ...string) {
			var se sessEntry
			se.SessionID = id
			se.Scopes = scopes
			se.Client.Label = label
			list = append(list, se)
		}
		addSess("h-active", "opengent-drain", "environment:maintain")
		addSess("h-expired", "opengent-drain", "environment:maintain")
		for i := 0; i < 25; i++ {
			addSess(fmt.Sprintf("user_%02d", i), "opengent", "access:write")
		}
		listJSON, err := json.Marshal(list)
		if err != nil {
			t.Fatal(err)
		}
		sessionsPath := filepath.Join(dir, "sessions.json")
		if err := os.WriteFile(sessionsPath, listJSON, 0o600); err != nil {
			t.Fatal(err)
		}
		helperPath := filepath.Join(dir, "t3-helper-sessions.json")
		if err := writeHelperSessions(helperPath, helpers); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
case "$2 $3" in
    "session list") cat "%s" ;;
    "session revoke")
        sleep 0.05
        printf '%%s\n' "$4" >> "%s"
        ;;
    *) exit 2 ;;
esac
`, sessionsPath, logPath)
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
		proc := NewProc("test-revoke", io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil)))
		proc.currentBootID = 1
		proc.running = true
		a := &AgentExec{Home: dir, T3Bin: bin, Self: bin, skipCredentials: true, helperPath: helperPath}
		a.replaceAuthBoot(&t3AuthBoot{proc: proc, id: 1, dir: dir, payload: "k", done: make(chan struct{})})
		t.Cleanup(func() { a.replaceAuthBoot(&t3AuthBoot{}) })

		start := time.Now()
		n, err := a.RevokeSessions(context.Background(), "")
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("RevokeSessions failed: %v", err)
		}
		if n != 26 {
			t.Fatalf("revoked = %d, want 26 (25 user + 1 expired helper)", n)
		}
		if elapsed > 5*time.Second {
			t.Fatalf("concurrent revoke took too long: %v", elapsed)
		}
		rawLog, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawLog), "h-active") {
			t.Fatalf("active helper session must not be revoked: %s", string(rawLog))
		}
		if !strings.Contains(string(rawLog), "h-expired") {
			t.Fatalf("expired helper session must be revoked: %s", string(rawLog))
		}

		labelCount, err := a.RevokeSessions(context.Background(), "opengent")
		if err != nil || labelCount != 25 {
			t.Fatalf("label-filtered revoke = (%d, %v), want (25, nil)", labelCount, err)
		}
	})

	t.Run("propagates error and cancels siblings on revoke failure", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		bin := filepath.Join(dir, "t3")
		sessionsPath := filepath.Join(dir, "sessions.json")
		var sb strings.Builder
		sb.WriteString("[")
		for i := 0; i < 12; i++ {
			if i > 0 {
				sb.WriteString(",")
			}
			fmt.Fprintf(&sb, `{"sessionId":"s_%02d","client":{"label":"opengent"}}`, i)
		}
		sb.WriteString("]")
		if err := os.WriteFile(sessionsPath, []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
case "$2 $3" in
    "session list") cat "%s" ;;
    "session revoke")
        if [ "$4" = "s_02" ]; then
            exit 9
        fi
        sleep 5
        ;;
    *) exit 2 ;;
esac
`, sessionsPath)
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
		proc := NewProc("test-revoke-err", io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil)))
		proc.currentBootID = 1
		proc.running = true
		a := &AgentExec{Home: dir, T3Bin: bin, Self: bin, skipCredentials: true}
		a.replaceAuthBoot(&t3AuthBoot{proc: proc, id: 1, dir: dir, payload: "k", done: make(chan struct{})})
		t.Cleanup(func() { a.replaceAuthBoot(&t3AuthBoot{}) })

		start := time.Now()
		n, err := a.RevokeSessions(context.Background(), "")
		if err == nil {
			t.Fatalf("expected error from failing revoke, got n=%d err=nil", n)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("failing revoke did not cancel slow siblings promptly: %v", time.Since(start))
		}
	})
}

func TestMountInfoStatusParityAndProjectionTamperDetection(t *testing.T) {
	t.Parallel()
	miRaw := strings.Join([]string{
		"1 0 0:1 / / rw,relatime - overlay overlay rw",
		"2 1 0:2 / /run rw,nosuid,nodev - tmpfs tmpfs rw",
		"3 2 0:3 / /run/my\\040dir rw,noexec,nosuid,nodev - tmpfs tmpfs rw",
		"4 2 0:4 / /run/opengent/secrets rw,nosuid - tmpfs tmpfs rw",
		"5 2 0:5 / /run/opengent/secrets rw,noexec,nosuid,nodev - tmpfs tmpfs rw",
		"6 2 0:6 / //run/./dirty/..//opengent/ephemeral/ rw,noexec,nosuid,nodev - ramfs ramfs rw",
		"short line with 4 fields",
		"7 2 0:7 / /run/no-sep rw,noexec,nosuid,nodev",
		"8 2 0:8 / /run/opengent/runtime rw,noexec,nosuid,nodev - ext4 /dev/sda1 rw",
	}, "\n")

	for _, tc := range []struct {
		target   string
		wantMP   string
		wantFS   string
		wantFlag uint64
		wantOK   bool
	}{
		{"/run/my dir/sub", "/run/my dir", "tmpfs", stNoExec | stNoSuid | stNoDev, true},
		{"/run/opengent/secrets", "/run/opengent/secrets", "tmpfs", stNoExec | stNoSuid | stNoDev, true},
		{"/run/opengent/ephemeral", "/run/opengent/ephemeral", "ramfs", stNoExec | stNoSuid | stNoDev, true},
		{"/run/no-sep", "/run/no-sep", "", stNoExec | stNoSuid | stNoDev, true},
		{"/run/opengent/runtime", "/run/opengent/runtime", "ext4", stNoExec | stNoSuid | stNoDev, true},
		{"/", "/", "overlay", 0, true},
		{"relative/path", "", "", 0, false},
	} {
		got := parseMountInfo(miRaw, tc.target)
		if got.found != tc.wantOK || got.mountPoint != tc.wantMP || got.fsType != tc.wantFS || got.flags != tc.wantFlag {
			t.Fatalf("parseMountInfo(%q) = %+v, want found=%v mp=%q fs=%q flags=%x", tc.target, got, tc.wantOK, tc.wantMP, tc.wantFS, tc.wantFlag)
		}
	}

	nnp, bnd, ok := parseProcStatusSecurity("Name:\ttest\nNoNewPrivs:\t1\nCapBnd:\t00000000000000c0\n")
	if !nnp || !ok || bnd != 0xc0 {
		t.Fatalf("parseProcStatusSecurity = (%v, %x, %v)", nnp, bnd, ok)
	}
	nnp2, bnd2, ok2 := parseProcStatusSecurity("NoNewPrivs:\t1\nNoNewPrivs:\t0\nCapBnd:\tzzzz\n")
	if nnp2 || ok2 || bnd2 != 0 {
		t.Fatalf("parseProcStatusSecurity duplicate/bad = (%v, %x, %v)", nnp2, bnd2, ok2)
	}

	dir := t.TempDir()
	policyPath := filepath.Join(dir, "policy.json")
	projPath := filepath.Join(dir, "projection.json")
	proj := buildBenchProjection(t)
	rawPolicy, err := domain.MarshalManagedPolicy(domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{}))
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{
		Runtime:               &fakeRuntime{},
		Agent:                 &observingProjectionAgent{fakeAgent: &fakeAgent{}, path: projPath},
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
		ManagedPolicyPath:     policyPath,
		ManagedProjectionPath: projPath,
		RuntimeReady:          func(context.Context) bool { return true },
	}
	startResp := srv.Handle(context.Background(), Request{
		Op:                OpStartRuntime,
		RunOpID:           proj.RunOpID,
		ConfigSeq:         proj.ConfigSeq,
		ManagedPolicy:     rawPolicy,
		ManagedProjection: proj,
		Capabilities:      json.RawMessage(`{"revision":12}`),
	})
	if !startResp.OK || len(srv.projectionJSON) == 0 {
		t.Fatalf("expected committed projectionJSON cache, resp=%+v", startResp)
	}
	if !srv.activeProjectionOnDisk() {
		t.Fatal("expected intact on-disk projection to verify true")
	}
	if err := os.WriteFile(projPath, []byte(`{"tampered":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if srv.activeProjectionOnDisk() {
		t.Fatal("cached projectionJSON must still detect on-disk tampering")
	}
}

func TestColdBootRedundantForkElimination(t *testing.T) {
	t.Parallel()

	t.Run("T3Runtime skips redundant prelaunch WriteFiles only on initial boot after OpStartRuntime", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		counterFile := filepath.Join(dir, "write-count")
		selfBin := filepath.Join(dir, "fake-self")
		script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
if [ "$1" = "write-files" ]; then
    echo x >> "%s"
fi
exit 0
`, counterFile)
		if err := os.WriteFile(selfBin, []byte(script), 0o700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
		a := &AgentExec{Home: dir, T3Home: filepath.Join(dir, ".t3"), T3Bin: selfBin, Self: selfBin, skipCredentials: true}
		rt := &T3Runtime{Agent: a, Proc: NewProc("prelaunch-test", io.Discard, slog.New(slog.NewTextHandler(io.Discard, nil)))}
		prelaunch := []File{{Path: EnvironmentIDFilePath, Content: "env-1\n", Mode: 0o600}}

		specSkipped := rt.buildSpecWithOptions(nil, prelaunch, true)
		if _, err := specSkipped.BeforeStart(context.Background()); err != nil {
			t.Fatalf("attempt 1 BeforeStart failed: %v", err)
		}
		if raw, err := os.ReadFile(counterFile); err == nil && len(bytes.TrimSpace(raw)) != 0 {
			t.Fatalf("attempt 1 with prewritten prelaunch must not call write-files, got %q", string(raw))
		}
		if _, err := specSkipped.BeforeStart(context.Background()); err != nil {
			t.Fatalf("attempt 2 (restart) BeforeStart failed: %v", err)
		}
		raw, err := os.ReadFile(counterFile)
		if err != nil || len(bytes.Split(bytes.TrimSpace(raw), []byte("\n"))) != 1 {
			t.Fatalf("attempt 2 crash-restart must invoke write-files once, got raw=%q err=%v", string(raw), err)
		}

		specDirect := rt.buildSpec(nil, prelaunch)
		if _, err := specDirect.BeforeStart(context.Background()); err != nil {
			t.Fatalf("direct buildSpec BeforeStart failed: %v", err)
		}
		raw, err = os.ReadFile(counterFile)
		if err != nil || len(bytes.Split(bytes.TrimSpace(raw), []byte("\n"))) != 2 {
			t.Fatalf("direct buildSpec must invoke write-files on attempt 1, got raw=%q err=%v", string(raw), err)
		}
	})

	t.Run("prelaunchWrittenByFiles rejects deleted or merged trailing entries", func(t *testing.T) {
		t.Parallel()
		fWrite := File{Path: EnvironmentIDFilePath, Content: "env-1", Mode: 0o600}
		fDelete := File{Path: EnvironmentIDFilePath, Delete: true}
		if !prelaunchWrittenByFiles([]File{fWrite}, []File{fWrite}) {
			t.Fatal("expected plain write to mark prelaunch prewritten")
		}
		if prelaunchWrittenByFiles([]File{fWrite, fDelete}, []File{fWrite}) {
			t.Fatal("trailing delete must not mark prelaunch prewritten")
		}
		if prelaunchWrittenByFiles([]File{fWrite}, nil) {
			t.Fatal("empty prelaunch must return false")
		}
	})

	t.Run("OpInstallCLI skips empty sync only when CLIRoot is safely absent or empty", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		ag := &AgentExec{Home: home, Self: "/nonexistent/og-init-self"}
		srv := &Server{
			Runtime: &fakeRuntime{},
			Agent:   ag,
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		if !srv.canSkipEmptyCLISync() {
			t.Fatal("expected skip when .opengent is absent")
		}
		resp := srv.Handle(context.Background(), Request{Op: OpInstallCLI, SyncCLI: true})
		if !resp.OK || len(resp.CLI) != 0 {
			t.Fatalf("expected skipped empty OpInstallCLI to succeed, got %+v", resp)
		}

		cliDir := filepath.Join(home, filepath.FromSlash(CLIRoot))
		if err := os.MkdirAll(cliDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if !srv.canSkipEmptyCLISync() {
			t.Fatal("expected skip when .opengent/cli is empty")
		}

		if err := os.Mkdir(filepath.Join(cliDir, "codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		if srv.canSkipEmptyCLISync() {
			t.Fatal("must not skip when .opengent/cli is non-empty")
		}

		if err := os.RemoveAll(cliDir); err != nil {
			t.Fatal(err)
		}
		outside := t.TempDir()
		if err := os.Symlink(outside, cliDir); err != nil {
			t.Fatal(err)
		}
		if srv.canSkipEmptyCLISync() {
			t.Fatal("must fail closed and not skip when .opengent/cli is a symlink")
		}

		if err := os.Remove(cliDir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cliDir, []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		if srv.canSkipEmptyCLISync() {
			t.Fatal("must fail closed and not skip when .opengent/cli is a regular file")
		}
	})
}

func TestSubscriptionsScanSingleSettingsReadAndStatGuard(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	settingsPath := filepath.Join(home, t3StateDir, "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	settingsJSON := `{"providerInstances":{
		"codex":{"driver":"codex"},
		"codex_b":{"driver":"codex"},
		"codex_a":{"driver":"codex"},
		"cursor":{"driver":"cursor"},
		"cursor_z":{"driver":"cursor"},
		"cursor_a":{"driver":"cursor"},
		"claude":{"driver":"claudeAgent"}
	}}`
	if err := os.WriteFile(settingsPath, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	candsAbsent := subscriptionCandidates(home)
	var gotPaths []string
	for _, c := range candsAbsent {
		gotPaths = append(gotPaths, c.path)
	}
	wantSuffix := []string{
		t3CodexCredentialFile("codex"),
		t3CodexCredentialFile("codex_a"),
		t3CodexCredentialFile("codex_b"),
		t3CursorCredentialFile("cursor"),
		t3CursorCredentialFile("cursor_a"),
		t3CursorCredentialFile("cursor_z"),
	}
	tail := gotPaths[len(subscriptionFiles):]
	if len(tail) != len(wantSuffix) {
		t.Fatalf("candidates tail = %v, want %v", tail, wantSuffix)
	}
	for i := range wantSuffix {
		if tail[i] != wantSuffix[i] {
			t.Fatalf("tail[%d] = %q, want %q", i, tail[i], wantSuffix[i])
		}
	}

	codexShadow := filepath.Join(home, t3StateDir, "providers", "codex", "p1", "shadow", "auth.json")
	if err := os.MkdirAll(filepath.Dir(codexShadow), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexShadow, []byte(`{"auth_mode":"chatgpt"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	candsCodexOnly := subscriptionCandidates(home)
	if len(candsCodexOnly) != len(candsAbsent)+1 {
		t.Fatalf("codex-only count = %d, want %d", len(candsCodexOnly), len(candsAbsent)+1)
	}

	agyCred := filepath.Join(home, t3StateDir, "providers", "antigravity", "a1", "oauth_creds.json")
	if err := os.MkdirAll(filepath.Dir(agyCred), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyCred, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	candsBoth := subscriptionCandidates(home)
	if len(candsBoth) != len(candsAbsent)+2 {
		t.Fatalf("both providers count = %d, want %d", len(candsBoth), len(candsAbsent)+2)
	}
}

func BenchmarkPerf10WHSubscriptionsScan(b *testing.B) {
	writeSettings := func(home string) {
		p := filepath.Join(home, t3StateDir, "settings.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			b.Fatal(err)
		}
		instances := map[string]any{}
		for i := 0; i < 20; i++ {
			drv := "claudeAgent"
			switch i % 4 {
			case 0:
				drv = domain.ProviderDriverCodex
			case 1:
				drv = domain.ProviderDriverCursor
			}
			instances[fmt.Sprintf("inst_%02d", i)] = map[string]any{
				"driver":      drv,
				"displayName": fmt.Sprintf("Provider Instance %02d", i),
				"config":      map[string]any{"customModels": []string{"model-a", "model-b", "model-c"}},
			}
		}
		raw, _ := json.Marshal(map[string]any{"providerInstances": instances})
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			b.Fatal(err)
		}
	}

	b.Run("ProvidersAbsent", func(b *testing.B) {
		home := b.TempDir()
		writeSettings(home)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if cands := subscriptionCandidates(home); len(cands) == 0 {
				b.Fatal("empty candidates")
			}
		}
	})

	b.Run("ProvidersPresent", func(b *testing.B) {
		home := b.TempDir()
		writeSettings(home)
		for _, rel := range []string{
			".t3/userdata/providers/codex/codex_1/shadow/auth.json",
			".t3/userdata/providers/codex/codex_2/shadow/auth.json",
			".t3/userdata/providers/antigravity/prof_1/oauth_creds.json",
			".t3/userdata/providers/antigravity/prof_1/google_accounts.json",
			".t3/userdata/providers/antigravity/prof_2/antigravity-acp/oauth_creds.json",
		} {
			p := filepath.Join(home, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"x"}}`), 0o600); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if cands := subscriptionCandidates(home); len(cands) == 0 {
				b.Fatal("empty candidates")
			}
		}
	})
}
