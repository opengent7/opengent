package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCIWorkflowE2EM1bAndSDKParallelism(t *testing.T) {
	path := filepath.Join("..", ".github", "workflows", "ci.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc workflowDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal ci.yml: %v", err)
	}

	e2eJob, ok := doc.Jobs["e2e-m1b"]
	if !ok {
		t.Fatal("ci.yml missing e2e-m1b job")
	}
	e2eText := fmt.Sprintf("%v", e2eJob.Steps)
	for _, want := range []string{
		`pnpm install --frozen-lockfile --filter "@opengent/admin-web..." --filter "@opengent/sdk..."`,
		`E2E_OGCTL="$prebuild_dir/ogctl"`,
		`E2E_PREBUILT_RUNTIME_TEST=1`,
		`./cmd/ogctl`,
		`./test/testdata/faket3`,
	} {
		if !strings.Contains(e2eText, want) {
			t.Errorf("e2e-m1b must contain %q", want)
		}
	}

	sdkJob, ok := doc.Jobs["sdk-typescript"]
	if !ok {
		t.Fatal("ci.yml missing sdk-typescript job")
	}
	sdkText := fmt.Sprintf("%v", sdkJob.Steps)
	for _, want := range []string{
		"start typecheck pnpm -C sdk/typescript typecheck",
		"start lint pnpm -C sdk/typescript lint",
		"start test pnpm -C sdk/typescript test",
		"start build pnpm -C sdk/typescript build",
	} {
		if !strings.Contains(sdkText, want) {
			t.Errorf("sdk-typescript parallel step must contain %q", want)
		}
	}
}
