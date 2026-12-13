package skillscan_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/capability/archive"
	"github.com/opengent7/opengent/server/internal/capability/skillscan"
)

// TestOpenGentHarnessSkillPassesCapabilitySecurityScan verifies D-144 M5 item 2:
// .agents/skills/opengent-harness can be self-bootstrapped through OpenGent's Capability Center
// without triggering high-risk findings under skill_scan_high_action = block.
func TestOpenGentHarnessSkillPassesCapabilitySecurityScan(t *testing.T) {
	skillRoot := filepath.Join("..", "..", "..", "..", ".agents", "skills", "opengent-harness")
	root, err := os.OpenRoot(skillRoot)
	if err != nil {
		t.Fatalf("open harness skill root %s: %v", skillRoot, err)
	}
	defer func() { _ = root.Close() }()

	files := make(archive.Files)
	if err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel := filepath.ToSlash(p)
		data, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		files[rel] = archive.File{Data: data}
		return nil
	}); err != nil {
		t.Fatalf("walk harness skill %s: %v", skillRoot, err)
	}
	if _, ok := files["SKILL.md"]; !ok {
		t.Fatalf("expected SKILL.md in %s, got %d files", skillRoot, len(files))
	}
	if !strings.HasPrefix(string(files["SKILL.md"].Data), "---\n") {
		t.Fatal("SKILL.md must begin with YAML frontmatter for multi-driver capability delivery")
	}

	report := skillscan.Scan(files)
	if report.Status == skillscan.StatusHigh {
		t.Fatalf("opengent-harness skill triggered high-risk scan status (would be blocked by skill_scan_high_action=block): %+v", report)
	}
	for _, f := range report.Findings {
		if f.Category == skillscan.CategorySecret || f.Severity == skillscan.SeverityCritical || f.Severity == skillscan.SeverityHigh {
			t.Fatalf("opengent-harness skill has forbidden finding %+v", f)
		}
	}
}
