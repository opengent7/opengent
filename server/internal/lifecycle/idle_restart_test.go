package lifecycle

import (
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestActivityInUse(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		a    runtimeagent.Activity
		err  error
		want bool
	}{
		{"idle", runtimeagent.Activity{Known: true}, nil, false},
		{"read failed", runtimeagent.Activity{Known: true}, errors.New("unreachable"), true},
		{"unknown", runtimeagent.Activity{}, nil, true},
		{"active turn", runtimeagent.Activity{Known: true, ActiveRuns: 1}, nil, true},
		{"pending approval", runtimeagent.Activity{Known: true, PendingApprovalSince: &now}, nil, true},
		{"terminal process", runtimeagent.Activity{Known: true, TerminalProcesses: 1}, nil, true},
		{"open IDE", runtimeagent.Activity{Known: true, IDEConnections: 1}, nil, true},
	} {
		if got := ActivityInUse(tc.a, tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
