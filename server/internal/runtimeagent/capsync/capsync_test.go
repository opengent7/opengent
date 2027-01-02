package capsync

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/capability/archive"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(data))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type noRunner struct{}

func (noRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }
func (noRunner) Has(string) bool                                        { return false }

func TestSyncSkillsLinksIntoTheStore(t *testing.T) {
	home := t.TempDir()
	rep := &Report{}
	e := Env{Home: home, Runner: noRunner{}, Report: rep}
	review := Skill{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "v1"})}
	codexOnly := Skill{ID: "skl_2", Name: "cx", Agents: []string{"codex"}, Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "x"})}
	all := []Skill{review, codexOnly}

	old := filepath.Join(home, ".claude/skills/review")
	_ = os.MkdirAll(old, 0o750)
	_ = os.WriteFile(filepath.Join(old, MarkerFile), []byte(`{"source":"opengent","id":"skl_1","tag":"0"}`), 0o600)
	_ = os.MkdirAll(filepath.Join(home, ".claude/skills/mine"), 0o750)
	_ = os.Symlink("/somewhere/else", filepath.Join(home, ".claude/skills/linked-by-member"))

	if err := SyncSkills(e, ".claude/skills", For(all, "claude-code"), all); err != nil {
		t.Fatal(err)
	}
	if err := SyncSkills(e, ".codex/skills", For(all, "codex"), all); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{".claude/skills/review", ".codex/skills/review", ".codex/skills/cx"} {
		target, err := os.Readlink(filepath.Join(home, link))
		if err != nil || target != "../../.opengent/skills/"+filepath.Base(link) {
			t.Fatalf("%s must link into the store: %q %v", link, target, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".claude/skills/review/SKILL.md")); string(b) != "v1" { //nolint:gosec // 测试临时目录
		t.Fatalf("content through the link: %q", b)
	}
	if _, err := os.Lstat(filepath.Join(home, ".claude/skills/cx")); err == nil {
		t.Fatal("a codex-only skill must not be linked for Claude Code")
	}
	if fi, err := os.Lstat(filepath.Join(home, ".claude/skills/mine")); err != nil || !fi.IsDir() {
		t.Fatal("member directory must be kept")
	}
	if target, _ := os.Readlink(filepath.Join(home, ".claude/skills/linked-by-member")); target != "/somewhere/else" {
		t.Fatal("member link must be kept")
	}
	if _, ok := readMarker(filepath.Join(home, SkillStore, "review")); !ok {
		t.Fatal("store entry must carry the marker")
	}

	if err := SyncSkills(e, ".claude/skills", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := SyncSkills(e, ".codex/skills", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".claude/skills/review", ".codex/skills/cx", SkillStore + "/review"} {
		if _, err := os.Lstat(filepath.Join(home, p)); err == nil {
			t.Fatalf("%s must be removed", p)
		}
	}
	if len(rep.Warnings) != 0 {
		t.Fatalf("warnings: %v", rep.Warnings)
	}
}

func TestRemovingOneAgentSkillLinkKeepsSharedSkillReadable(t *testing.T) {
	home := t.TempDir()
	e := Env{Home: home, Runner: noRunner{}, Report: &Report{}}
	skill := Skill{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "shared"})}

	if err := SyncSkills(e, ".claude/skills", []Skill{skill}, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if err := SyncSkills(e, ".codex/skills", []Skill{skill}, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	codexOnly := skill
	codexOnly.Agents = []string{"codex"}
	if err := SyncSkills(e, ".claude/skills", nil, []Skill{codexOnly}); err != nil {
		t.Fatal(err)
	}

	shared := filepath.Join(home, SkillStore, skill.Name)
	info, err := os.Stat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("shared skill mode changed when only the Claude link was removed: got %04o, want 0755", got)
	}
	content, err := os.ReadFile(filepath.Join(home, ".codex/skills/review/SKILL.md")) //nolint:gosec // 测试临时目录
	if err != nil || string(content) != "shared" {
		t.Fatalf("Codex retained skill is unreadable: content=%q error=%v", content, err)
	}
}

func TestMergeConfigRejectsNullWithoutOverwriting(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	path := e.Path("config.json")
	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	managed := Managed{Top: map[string]any{"model": "managed"}}
	if err := MergeConfig(e, "config.json", "json", "config-state.json", managed); err == nil {
		t.Fatal("null must be rejected as a non-object configuration")
	}
	got, err := os.ReadFile(path) //nolint:gosec // 测试临时目录中的固定配置文件。
	if err != nil || string(got) != "null\n" {
		t.Fatalf("invalid member configuration changed: %q, %v", got, err)
	}
}

func TestBuildMarketplaceRejectsNullPluginManifest(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	mk := Marketplace{
		Dir: ".opengent/marketplace", ManifestPath: "marketplace.json", PluginManifest: "plugin.json",
		Entry: func(name, path, version string) map[string]any {
			return map[string]any{"name": name, "source": path, "version": version}
		},
	}
	plugins := []Plugin{{Name: "invalid", Tag: "1", Zip: zipOf(t, map[string]string{"plugin.json": "null"})}}
	installed, err := BuildMarketplace(e, mk, plugins)
	if err != nil {
		t.Fatal(err)
	}
	if len(installed) != 0 || len(e.Report.Failures) != 1 {
		t.Fatalf("null manifest must be rejected: installed=%v failures=%v", installed, e.Report.Failures)
	}
}

func TestBuildMarketplaceKeepsPreviousReleaseWhenUpgradeIsInvalid(t *testing.T) {
	e := Env{Home: t.TempDir(), Report: &Report{}}
	mk := Marketplace{
		Dir: ".opengent/marketplace", ManifestPath: "marketplace.json", PluginManifest: "plugin.json",
		Entry: func(name, path, version string) map[string]any {
			return map[string]any{"name": name, "source": path, "version": version}
		},
	}
	valid := Plugin{Name: "stable", Tag: "1", Zip: zipOf(t, map[string]string{"plugin.json": "{\"name\":\"stable\"}"})}
	if _, err := BuildMarketplace(e, mk, []Plugin{valid}); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(e.Path(".opengent/marketplace/plugins/stable/plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	reportFailures := len(e.Report.Failures)
	invalid := Plugin{Name: "stable", Tag: "2", Zip: zipOf(t, map[string]string{"plugin.json": "null"})}
	if _, err := BuildMarketplace(e, mk, []Plugin{invalid}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(e.Path(".opengent/marketplace/plugins/stable/plugin.json"))
	if err != nil || string(got) != string(old) || len(e.Report.Failures) <= reportFailures {
		t.Fatalf("previous marketplace was not preserved: old=%q got=%q err=%v failures=%v", old, got, err, e.Report.Failures)
	}
}

func makeWritable(t *testing.T, p string) {
	t.Helper()
	_ = os.Chmod(filepath.Dir(p), 0o700) //nolint:gosec // test fixture tamper setup
	_ = os.Chmod(p, 0o600)
}

func TestSyncSkillDirsIntegrityVerificationAndRebuild(t *testing.T) {
	home := t.TempDir()
	e := Env{Home: home, Runner: noRunner{}, Report: &Report{}}
	origSkillMD := "# review skill\noriginal content!"
	origHelper := "#!/bin/sh\necho ok\n"
	skill := Skill{
		ID:   "skl_integrity",
		Name: "review",
		Tag:  "1.0.0-og.1",
		Zip: zipOf(t, map[string]string{
			"SKILL.md":          origSkillMD,
			"scripts/helper.sh": origHelper,
		}),
	}
	skillDir := filepath.Join(home, SkillStore, skill.Name)
	skillMDPath := filepath.Join(skillDir, "SKILL.md")
	helperPath := filepath.Join(skillDir, "scripts", "helper.sh")
	markerPath := filepath.Join(skillDir, MarkerFile)

	if verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil || !verified[skill.Name] {
		t.Fatalf("initial SyncSkillDirs: verified=%v err=%v", verified, err)
	}
	markerInfo1, err := os.Stat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil || !verified[skill.Name] {
		t.Fatalf("steady-state SyncSkillDirs: verified=%v err=%v", verified, err)
	}
	markerInfo2, err := os.Stat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(markerInfo1, markerInfo2) {
		t.Fatal("steady-state SyncSkillDirs unexpectedly rebuilt intact skill")
	}

	tamperedSameLen := strings.Repeat("X", len(origSkillMD))
	makeWritable(t, skillMDPath)
	if err := os.WriteFile(skillMDPath, []byte(tamperedSameLen), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(skillMDPath); err != nil || string(got) != origSkillMD { //nolint:gosec // test temp dir
		t.Fatalf("same-length content tampering was not repaired: err=%v got=%q", err, string(got))
	}

	extraExec := filepath.Join(skillDir, "scripts", "evil.sh")
	_ = os.Chmod(filepath.Dir(extraExec), 0o700)                                              //nolint:gosec // test fixture tamper setup
	if err := os.WriteFile(extraExec, []byte("#!/bin/sh\necho pwned\n"), 0o700); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	if _, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(extraExec); !os.IsNotExist(err) {
		t.Fatalf("extra executable file was not removed on rebuild: err=%v", err)
	}

	extraDir := filepath.Join(skillDir, "unexpected-dir")
	_ = os.Chmod(skillDir, 0o700) //nolint:gosec // test fixture
	if err := os.MkdirAll(extraDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(extraDir); !os.IsNotExist(err) {
		t.Fatalf("extra directory was not removed on rebuild: err=%v", err)
	}

	extDir := t.TempDir()
	extHelper := filepath.Join(extDir, "helper.sh")
	if err := os.WriteFile(extHelper, []byte(origHelper), 0o600); err != nil {
		t.Fatal(err)
	}
	scriptsDir := filepath.Join(skillDir, "scripts")
	makeWritable(t, helperPath)
	_ = os.Chmod(skillDir, 0o700) //nolint:gosec // test fixture
	if err := os.RemoveAll(scriptsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extDir, scriptsDir); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(scriptsDir); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		t.Fatalf("intermediate symlink directory was not replaced with real directory: err=%v mode=%v", err, fi)
	}
	if _, err := os.Stat(extHelper); err != nil {
		t.Fatalf("external symlink target should not be deleted during rebuild: %v", err)
	}

	extFile := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(extFile, []byte(origSkillMD), 0o600); err != nil {
		t.Fatal(err)
	}
	makeWritable(t, skillMDPath)
	if err := os.Remove(skillMDPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extFile, skillMDPath); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(skillMDPath); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		t.Fatalf("file symlink was not replaced with regular file: err=%v mode=%v", err, fi)
	}

	makeWritable(t, markerPath)
	if err := os.WriteFile(markerPath, []byte(`{"source":"opengent","id":"skl_integrity","tag":"1.0.0-og.1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	makeWritable(t, helperPath)
	if err := os.Remove(helperPath); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(helperPath); err != nil || string(got) != origHelper { //nolint:gosec // test temp dir
		t.Fatalf("legacy marker missing file was not rebuilt: err=%v got=%q", err, string(got))
	}
	if m, ok := readMarker(skillDir); !ok || m.ZipSHA256 == "" {
		t.Fatalf("rebuilt skill marker must carry zip_sha256: ok=%v marker=%+v", ok, m)
	}

	updatedSkillMD := "# review skill\nupdated v2 content"
	updatedSkill := skill
	updatedSkill.Zip = zipOf(t, map[string]string{
		"SKILL.md":          updatedSkillMD,
		"scripts/helper.sh": origHelper,
	})
	if _, err := SyncSkillDirs(e, SkillStore, []Skill{updatedSkill}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(skillMDPath); err != nil || string(got) != updatedSkillMD { //nolint:gosec // test temp dir
		t.Fatalf("same-tag updated skill zip did not rebuild: err=%v got=%q", err, string(got))
	}
}

func TestSyncSkillsUnverifiedStoreDirectoryNotLinkedAndRemovesManagedSymlink(t *testing.T) {
	cases := []struct {
		name   string
		tamper func(t *testing.T, skillDir, markerPath string)
	}{
		{
			name: "deleted_marker",
			tamper: func(t *testing.T, _, markerPath string) {
				t.Helper()
				makeWritable(t, markerPath)
				if err := os.Remove(markerPath); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupted_marker",
			tamper: func(t *testing.T, _, markerPath string) {
				t.Helper()
				makeWritable(t, markerPath)
				if err := os.WriteFile(markerPath, []byte("{not-json"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "foreign_source_marker",
			tamper: func(t *testing.T, _, markerPath string) {
				t.Helper()
				makeWritable(t, markerPath)
				if err := os.WriteFile(markerPath, []byte(`{"source":"user","id":"skl_1","tag":"1"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "symlinked_marker",
			tamper: func(t *testing.T, _, markerPath string) {
				t.Helper()
				extMarker := filepath.Join(t.TempDir(), MarkerFile)
				orig, err := os.ReadFile(markerPath) //nolint:gosec // test temp dir
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(extMarker, orig, 0o600); err != nil {
					t.Fatal(err)
				}
				makeWritable(t, markerPath)
				if err := os.Remove(markerPath); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(extMarker, markerPath); err != nil {
					t.Fatal(err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			rep := &Report{}
			e := Env{Home: home, Runner: noRunner{}, Report: rep}
			review := Skill{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "managed-v1"})}
			healthy := Skill{ID: "skl_2", Name: "healthy", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "healthy-v1"})}
			all := []Skill{review, healthy}

			if err := SyncSkills(e, ".claude/skills", all, all); err != nil {
				t.Fatal(err)
			}
			claudeLink := filepath.Join(home, ".claude/skills/review")
			if _, err := os.Readlink(claudeLink); err != nil {
				t.Fatalf("pre-existing managed symlink must exist before tamper: %v", err)
			}

			storeReviewDir := filepath.Join(home, SkillStore, "review")
			storeReviewMD := filepath.Join(storeReviewDir, "SKILL.md")
			markerPath := filepath.Join(storeReviewDir, MarkerFile)
			makeWritable(t, storeReviewMD)
			if err := os.WriteFile(storeReviewMD, []byte("unverified-user-content"), 0o600); err != nil {
				t.Fatal(err)
			}
			tc.tamper(t, storeReviewDir, markerPath)

			if err := SyncSkills(e, ".claude/skills", all, all); err != nil {
				t.Fatal(err)
			}
			if err := SyncSkills(e, ".codex/skills", all, all); err != nil {
				t.Fatal(err)
			}

			if _, err := os.Lstat(claudeLink); !os.IsNotExist(err) {
				t.Fatalf("pre-existing managed symlink must be removed when store dir is unverified: err=%v", err)
			}
			codexLink := filepath.Join(home, ".codex/skills/review")
			if _, err := os.Lstat(codexLink); !os.IsNotExist(err) {
				t.Fatalf("fresh agent must not link unverified store dir: err=%v", err)
			}
			got, err := os.ReadFile(storeReviewMD) //nolint:gosec // test temp dir
			if err != nil || string(got) != "unverified-user-content" {
				t.Fatalf("unmanaged backing directory must be preserved untouched: err=%v got=%q", err, string(got))
			}
			for _, p := range []string{".claude/skills/healthy/SKILL.md", ".codex/skills/healthy/SKILL.md"} {
				if b, rerr := os.ReadFile(filepath.Join(home, p)); rerr != nil || string(b) != "healthy-v1" { //nolint:gosec // test temp dir
					t.Fatalf("verified sibling skill %s must stay linked: err=%v got=%q", p, rerr, string(b))
				}
			}
		})
	}
}

func TestSyncSkillDirsPermissionOnlyTamperingRebuilds(t *testing.T) {
	home := t.TempDir()
	e := Env{Home: home, Runner: noRunner{}, Report: &Report{}}
	origMD := "# exec skill\n"
	origScript := "#!/bin/sh\necho ok\n"
	zipBytes, _, err := (archive.Files{
		"SKILL.md":       {Data: []byte(origMD), Exec: false},
		"scripts/run.sh": {Data: []byte(origScript), Exec: true},
	}).Zip()
	if err != nil {
		t.Fatal(err)
	}
	skill := Skill{ID: "skl_perm", Name: "perm-skill", Tag: "1.0.0-og.1", Zip: zipBytes}
	skillDir := filepath.Join(home, SkillStore, skill.Name)
	mdPath := filepath.Join(skillDir, "SKILL.md")
	scriptPath := filepath.Join(skillDir, "scripts", "run.sh")
	markerPath := filepath.Join(skillDir, MarkerFile)

	verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill})
	if err != nil || !verified[skill.Name] {
		t.Fatalf("initial SyncSkillDirs: verified=%v err=%v", verified, err)
	}
	if fi, err := os.Lstat(scriptPath); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("expected executable script mode 0555, got err=%v mode=%04o", err, fi.Mode().Perm())
	}
	if fi, err := os.Lstat(mdPath); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("expected read-only file mode 0444, got err=%v mode=%04o", err, fi.Mode().Perm())
	}

	markerBefore, err := os.Stat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil || !verified[skill.Name] {
		t.Fatalf("steady-state SyncSkillDirs: verified=%v err=%v", verified, err)
	}
	markerAfter, err := os.Stat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(markerBefore, markerAfter) {
		t.Fatal("steady-state SyncSkillDirs unexpectedly rebuilt intact skill with exec script")
	}

	if err := os.Chmod(scriptPath, 0o444); err != nil { //nolint:gosec // test fixture tamper
		t.Fatal(err)
	}
	if verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil || !verified[skill.Name] {
		t.Fatalf("rebuild after script chmod 0444: verified=%v err=%v", verified, err)
	}
	if fi, err := os.Lstat(scriptPath); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("script chmod 0444 was not repaired to 0555: err=%v mode=%04o", err, fi.Mode().Perm())
	}

	if err := os.Chmod(mdPath, 0o644); err != nil { //nolint:gosec // test fixture tamper
		t.Fatal(err)
	}
	if verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil || !verified[skill.Name] {
		t.Fatalf("rebuild after SKILL.md chmod 0644: verified=%v err=%v", verified, err)
	}
	if fi, err := os.Lstat(mdPath); err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("SKILL.md chmod 0644 was not repaired to 0444: err=%v mode=%04o", err, fi.Mode().Perm())
	}

	if err := os.Chmod(scriptPath, 0o755); err != nil { //nolint:gosec // test fixture tamper
		t.Fatal(err)
	}
	if verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill}); err != nil || !verified[skill.Name] {
		t.Fatalf("rebuild after script chmod 0755: verified=%v err=%v", verified, err)
	}
	if fi, err := os.Lstat(scriptPath); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("script chmod 0755 was not repaired to 0555: err=%v mode=%04o", err, fi.Mode().Perm())
	}
}

func build30Skills1500Files12MiB(tb testing.TB) []Skill {
	tb.Helper()
	const (
		numSkills    = 30
		filesPerDir  = 50
		bytesPerFile = 8 * 1024
	)
	skills := make([]Skill, 0, numSkills)
	for s := range numSkills {
		name := fmt.Sprintf("skill-%02d", s)
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for f := range filesPerDir {
			sub := fmt.Sprintf("dir%d/file-%02d.md", f%5, f)
			if f == 0 {
				sub = "SKILL.md"
			}
			w, err := zw.Create(sub)
			if err != nil {
				tb.Fatal(err)
			}
			body := fmt.Sprintf("# %s %s\n", name, sub)
			pad := strings.Repeat("abcdefghij", (bytesPerFile/10)+1)
			if _, err := w.Write([]byte(body + pad[:bytesPerFile-len(body)])); err != nil {
				tb.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			tb.Fatal(err)
		}
		skills = append(skills, Skill{
			ID:   fmt.Sprintf("skl_%02d", s),
			Name: name,
			Tag:  "1.0.0-og.1",
			Zip:  buf.Bytes(),
		})
	}
	return skills
}

func TestSyncSkillDirsPreVerifiedAndFallback(t *testing.T) {
	home := t.TempDir()
	skill := Skill{ID: "skl_1", Name: "review", Tag: "1", Zip: zipOf(t, map[string]string{"SKILL.md": "v1"})}
	sum := sha256.Sum256(skill.Zip)
	zipHex := hex.EncodeToString(sum[:])

	rep := &Report{}
	e := Env{Home: home, Runner: noRunner{}, Report: rep}
	verified, err := SyncSkillDirs(e, SkillStore, []Skill{skill})
	if err != nil || !verified["review"] {
		t.Fatalf("initial sync failed: verified=%v err=%v", verified, err)
	}

	stripped := skill
	stripped.Zip = nil
	rep2 := &Report{}
	e2 := Env{Home: home, Runner: noRunner{}, Report: rep2, PreVerifiedSkills: map[string]string{"review": zipHex}}
	verified2, err := SyncSkillDirs(e2, SkillStore, []Skill{stripped})
	if err != nil || !verified2["review"] || len(rep2.Failures) != 0 {
		t.Fatalf("pre-verified sync failed: verified=%v err=%v failures=%v", verified2, err, rep2.Failures)
	}

	rep3 := &Report{}
	e3 := Env{Home: home, Runner: noRunner{}, Report: rep3, PreVerifiedSkills: map[string]string{"review": "wrong-hex"}}
	verified3, err := SyncSkillDirs(e3, SkillStore, []Skill{stripped})
	if err != nil || verified3["review"] || len(rep3.Failures) == 0 || len(rep3.PreVerifiedSkillMisses) != 1 || rep3.PreVerifiedSkillMisses[0] != "review" {
		t.Fatalf("mismatched pre-verified hex with empty zip must report explicit cache miss: verified=%v err=%v failures=%v misses=%v", verified3, err, rep3.Failures, rep3.PreVerifiedSkillMisses)
	}
}

func BenchmarkSyncSkillDirs30Skills1500Files12MiB_SteadyState(b *testing.B) {
	home := b.TempDir()
	skills := build30Skills1500Files12MiB(b)
	initRep := &Report{}
	if _, err := SyncSkillDirs(Env{Home: home, Runner: noRunner{}, Report: initRep}, SkillStore, skills); err != nil || len(initRep.Failures) > 0 {
		b.Fatalf("init sync: err=%v failures=%v", err, initRep.Failures)
	}

	b.Run("cold_streaming_verify", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			rep := &Report{}
			verified, err := SyncSkillDirs(Env{Home: home, Runner: noRunner{}, Report: rep}, SkillStore, skills)
			if err != nil || len(rep.Failures) > 0 || len(verified) != len(skills) {
				b.Fatalf("steady sync: verified=%d err=%v failures=%v", len(verified), err, rep.Failures)
			}
		}
	})

	preVerified := make(map[string]string, len(skills))
	stripped := make([]Skill, len(skills))
	for i, s := range skills {
		sum := sha256.Sum256(s.Zip)
		preVerified[s.Name] = hex.EncodeToString(sum[:])
		s.Zip = nil
		stripped[i] = s
	}
	b.Run("pre_verified_stat_cache_fast_path", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			rep := &Report{}
			verified, err := SyncSkillDirs(Env{Home: home, Runner: noRunner{}, Report: rep, PreVerifiedSkills: preVerified}, SkillStore, stripped)
			if err != nil || len(rep.Failures) > 0 || len(verified) != len(skills) {
				b.Fatalf("pre-verified sync: verified=%d err=%v failures=%v", len(verified), err, rep.Failures)
			}
		}
	})
}

func BenchmarkSyncSkillDirs30Skills1500Files12MiB_Fresh(b *testing.B) {
	skills := build30Skills1500Files12MiB(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		home := b.TempDir()
		rep := &Report{}
		verified, err := SyncSkillDirs(Env{Home: home, Runner: noRunner{}, Report: rep}, SkillStore, skills)
		if err != nil || len(rep.Failures) > 0 || len(verified) != len(skills) {
			b.Fatalf("fresh sync: verified=%d err=%v failures=%v", len(verified), err, rep.Failures)
		}
	}
}
