package memlimit_test

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/memlimit"
)

func TestApplyWithConfigHasExplicitGOMEMLIMIT(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		setEnv       bool
		envVal       string
		wantExplicit bool
		wantLimit    int64
		wantReason   string
	}{
		{
			name:         "unset",
			setEnv:       false,
			wantExplicit: false,
			wantLimit:    math.MaxInt64,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "empty",
			setEnv:       true,
			envVal:       "",
			wantExplicit: false,
			wantLimit:    math.MaxInt64,
			wantReason:   "no_cgroup_limit",
		},
		{
			name:         "off",
			setEnv:       true,
			envVal:       "off",
			wantExplicit: true,
			wantLimit:    math.MaxInt64,
			wantReason:   "already_configured",
		},
		{
			name:         "max_int64",
			setEnv:       true,
			envVal:       "9223372036854775807",
			wantExplicit: true,
			wantLimit:    math.MaxInt64,
			wantReason:   "already_configured",
		},
		{
			name:         "100MiB",
			setEnv:       true,
			envVal:       "100MiB",
			wantExplicit: true,
			wantLimit:    100 << 20,
			wantReason:   "already_configured",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd := exec.Command(os.Args[0], "-test.run=^TestApplyWithConfigHasExplicitGOMEMLIMITHelper$")
			env := make([]string, 0, len(os.Environ())+2)
			for _, kv := range os.Environ() {
				if strings.HasPrefix(kv, "GOMEMLIMIT=") || strings.HasPrefix(kv, "OPENGENT_MEMLIMIT_CFG_HELPER=") {
					continue
				}
				env = append(env, kv)
			}
			env = append(env, "OPENGENT_MEMLIMIT_CFG_HELPER=1")
			if tc.setEnv {
				env = append(env, "GOMEMLIMIT="+tc.envVal)
			}
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("subprocess failed: %v\noutput:\n%s", err, out)
			}

			var payload struct {
				Explicit bool            `json:"explicit"`
				Before   int64           `json:"before"`
				After    int64           `json:"after"`
				Result   memlimit.Result `json:"result"`
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) == 0 {
				t.Fatalf("empty subprocess output")
			}
			if err := json.Unmarshal([]byte(lines[0]), &payload); err != nil {
				t.Fatalf("decode subprocess output %q: %v", string(out), err)
			}
			if payload.Explicit != tc.wantExplicit {
				t.Errorf("HasExplicitGOMEMLIMIT() = %v, want %v", payload.Explicit, tc.wantExplicit)
			}
			if payload.Before != tc.wantLimit {
				t.Errorf("debug.SetMemoryLimit(-1) before = %d, want %d", payload.Before, tc.wantLimit)
			}
			if tc.wantExplicit {
				if payload.Result.Applied {
					t.Errorf("Result.Applied = true, want false")
				}
				if payload.Result.Reason != tc.wantReason {
					t.Errorf("Result.Reason = %q, want %q", payload.Result.Reason, tc.wantReason)
				}
				if payload.After != tc.wantLimit {
					t.Errorf("debug.SetMemoryLimit(-1) after = %d, want %d", payload.After, tc.wantLimit)
				}
			} else if payload.Result.Reason == "already_configured" {
				t.Errorf("expected unset/empty GOMEMLIMIT not to report already_configured, got %+v", payload.Result)
			}
		})
	}
}

func TestApplyWithConfigHasExplicitGOMEMLIMITHelper(t *testing.T) {
	if os.Getenv("OPENGENT_MEMLIMIT_CFG_HELPER") != "1" {
		t.Skip("subprocess helper")
	}
	explicit := config.HasExplicitGOMEMLIMIT()
	before := debug.SetMemoryLimit(-1)
	res := memlimit.Apply(nil, explicit)
	after := debug.SetMemoryLimit(-1)
	b, err := json.Marshal(struct {
		Explicit bool            `json:"explicit"`
		Before   int64           `json:"before"`
		After    int64           `json:"after"`
		Result   memlimit.Result `json:"result"`
	}{
		Explicit: explicit,
		Before:   before,
		After:    after,
		Result:   res,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
}
