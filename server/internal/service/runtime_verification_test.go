package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func TestVerificationRequiresCompleteReport(t *testing.T) {
	good := []runtimeagent.Check{{Name: "t3", Status: "pass"}, {Name: "codex", Status: "skip"}, {Name: "claude", Status: "pass"}, {Name: "home_writable", Status: "pass"}, {Name: "runtime_running", Status: "pass"}}
	for _, tt := range []struct {
		name   string
		checks []runtimeagent.Check
		pass   bool
	}{
		{"complete", good, true},
		{"empty", nil, false},
		{"missing", good[:4], false},
		{"duplicate", append(append([]runtimeagent.Check{}, good...), good[0]), false},
	} {
		t.Run(tt.name, func(t *testing.T) { require.Equal(t, tt.pass, verificationPassed(tt.checks)) })
	}
	for _, status := range []string{"skip", "fail", "unknown"} {
		bad := append([]runtimeagent.Check{}, good...)
		bad[0].Status = status
		require.False(t, verificationPassed(bad))
	}
}
