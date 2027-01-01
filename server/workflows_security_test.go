package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSecurityWorkflowCodeQLPushScopeAndGoBuildCache(t *testing.T) {
	path := filepath.Join("..", ".github", "workflows", "security.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc workflowDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal security.yml: %v", err)
	}

	changesJob, ok := doc.Jobs["changes"]
	if !ok {
		t.Fatal("security.yml missing changes job")
	}
	if _, ok := changesJob.Outputs["cache_week"]; !ok {
		t.Error("security.yml changes job must expose cache_week output")
	}

	hasPushCheckout := false
	hasPushAndPRFilter := false
	hasScheduleFallback := false
	for _, step := range changesJob.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") && strings.Contains(step.If, "github.event_name == 'push'") {
			if fd := strings.TrimSpace(strings.ReplaceAll(fmt.Sprintf("%v", step.With["fetch-depth"]), "'", "")); fd == "0" {
				hasPushCheckout = true
			}
		}
		if strings.HasPrefix(step.Uses, "dorny/paths-filter@") &&
			strings.Contains(step.If, "github.event_name == 'pull_request'") &&
			strings.Contains(step.If, "github.event_name == 'push'") {
			hasPushAndPRFilter = true
		}
		if step.ID == "matrix" &&
			strings.Contains(step.Run, `if [ "$EVENT_NAME" != "pull_request" ] && [ "$EVENT_NAME" != "push" ]; then`) {
			hasScheduleFallback = true
		}
	}
	if !hasPushCheckout {
		t.Error("security.yml changes job must checkout with fetch-depth: 0 on push events for dorny/paths-filter")
	}
	if !hasPushAndPRFilter {
		t.Error("security.yml changes job must run dorny/paths-filter on both pull_request and push events")
	}
	if !hasScheduleFallback {
		t.Error("security.yml changes matrix step must fall back to all 4 languages on non-PR/non-push events (e.g. schedule)")
	}

	codeqlJob, ok := doc.Jobs["codeql"]
	if !ok {
		t.Fatal("security.yml missing codeql job")
	}
	hasGoBuildRestore := false
	for _, step := range codeqlJob.Steps {
		if strings.HasPrefix(step.Uses, "actions/cache/restore@") && strings.Contains(step.If, "matrix.language == 'go'") {
			if p, _ := step.With["path"].(string); strings.TrimSpace(p) == "~/.cache/go-build" {
				hasGoBuildRestore = true
			}
		}
		if strings.HasPrefix(step.Uses, "actions/cache/save@") {
			t.Error("security.yml codeql must restore ~/.cache/go-build read-only without saving duplicate build caches")
		}
	}
	if !hasGoBuildRestore {
		t.Error("security.yml codeql job must restore ~/.cache/go-build when matrix.language == 'go'")
	}
}
