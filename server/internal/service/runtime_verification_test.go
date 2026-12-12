package service

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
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

func TestVerificationCreationFailureMessage(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "nil",
			err:  nil,
			want: "",
		},
		{
			name: "build no longer verifying",
			err:  errBuildNotVerifying,
			want: "the custom image build is no longer waiting for verification",
		},
		{
			name: "owner not tenant member",
			err:  errVerificationOwnerNotMember,
			want: "verification owner is not an active member of the tenant",
		},
		{
			name: "member instances quota",
			err:  errs.New(errs.CodeQuotaExceeded, "quota").WithDetails(map[string]any{"scope": "member", "quota": "instances"}),
			want: "verification instance blocked by member quota (instances)",
		},
		{
			name: "quota unknown details sanitized",
			err:  errs.New(errs.CodeQuotaExceeded, "raw internal").WithDetails(map[string]any{"scope": "secret", "quota": "token"}),
			want: "verification instance blocked by instance quota",
		},
		{
			name: "invalid owner_id",
			err:  invalidArgument("owner_id", errors.New("owner_id must be an active member")),
			want: "verification owner must be an active member who can create instances in the verification project",
		},
		{
			name: "invalid instance_class",
			err:  invalidArgument("instance_class", errors.New("not allowed")),
			want: "verification instance class is not allowed in the verification project",
		},
		{
			name: "invalid verification tenant inactive",
			err:  invalidArgument("verification", errors.New("tenant must be active")),
			want: "verification configuration invalid: tenant must be active",
		},
		{
			name: "archived project",
			err:  errs.New(errs.CodeInvalidState, "the project is archived"),
			want: "verification project is archived",
		},
		{
			name: "blocked runtime",
			err:  errs.New(errs.CodeInvalidState, "runtime version is blocked"),
			want: "verification runtime version is blocked",
		},
		{
			name: "missing instance class",
			err:  errs.NotFound("instance class"),
			want: "verification instance class not found",
		},
		{
			name: "permission denied",
			err:  errs.New(errs.CodePermissionDenied, "denied"),
			want: "verification owner does not have permission to create instances in the verification project",
		},
		{
			name: "raw database error never leaked",
			err:  errors.New("FATAL: password authentication failed for user opengent"),
			want: "verification instance creation failed",
		},
		{
			name: "internal errs.Error never leaked",
			err:  errs.New(errs.CodeInternal, "dial tcp 10.0.0.5:5432: connection refused"),
			want: "verification instance creation failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, verificationCreationFailureMessage(tc.err))
		})
	}
}
