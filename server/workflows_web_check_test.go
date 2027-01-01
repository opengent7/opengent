package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCIWorkflowWebCheckIncrementalCacheAndParallelism(t *testing.T) {
	path := filepath.Join("..", ".github", "workflows", "ci.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc workflowDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal ci.yml: %v", err)
	}
	job, ok := doc.Jobs["web-check"]
	if !ok {
		t.Fatal("ci.yml missing web-check job")
	}

	installIdx := -1
	restoreIdx := -1
	runIdx := -1
	saveIdx := -1
	for i, step := range job.Steps {
		if strings.Contains(step.Run, "pnpm install --frozen-lockfile") {
			installIdx = i
		}
		if strings.HasPrefix(step.Uses, "actions/cache/restore@") && step.ID == "tsc-cache" {
			restoreIdx = i
			if p, _ := step.With["path"].(string); strings.TrimSpace(p) != "admin-web/node_modules/.cache/tsc" {
				t.Errorf("tsc-cache restore path must be admin-web/node_modules/.cache/tsc, got %q", p)
			}
		}
		if strings.Contains(step.Run, "pnpm -C admin-web typecheck") {
			runIdx = i
			for _, cmd := range []string{
				"pnpm -C admin-web typecheck",
				"pnpm -C admin-web lint",
				"pnpm -C admin-web fmt:check",
				"pnpm test:dependency-security",
			} {
				if !strings.Contains(step.Run, cmd) {
					t.Errorf("web-check parallel run step missing %q", cmd)
				}
			}
		}
		if strings.HasPrefix(step.Uses, "actions/cache/save@") {
			saveIdx = i
			if !strings.Contains(step.If, "github.event_name == 'push'") || !strings.Contains(step.If, "steps.tsc-cache.outputs.cache-hit != 'true'") {
				t.Errorf("tsc-cache save step must be gated on push cache miss, got %q", step.If)
			}
		}
	}

	if installIdx < 0 || restoreIdx < 0 || runIdx < 0 || saveIdx < 0 {
		t.Fatalf("missing expected web-check steps: install=%d restore=%d run=%d save=%d (%s)", installIdx, restoreIdx, runIdx, saveIdx, fmt.Sprintf("%v", job.Steps))
	}
	if installIdx >= restoreIdx || restoreIdx >= runIdx || runIdx >= saveIdx {
		t.Errorf("web-check step ordering must be install < restore < run < save, got %d < %d < %d < %d", installIdx, restoreIdx, runIdx, saveIdx)
	}
}
