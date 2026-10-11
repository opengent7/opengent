package domain

import (
	"errors"
	"testing"
	"time"
)

func TestValidateProjectSlug(t *testing.T) {
	for slug, ok := range map[string]bool{"default": true, "a": true, "web-2": true, "": false, "-x": false, "X": false, "a_b": false} {
		if got := ValidateProjectSlug(slug) == nil; got != ok {
			t.Errorf("%q: valid=%v", slug, got)
		}
	}
}

func TestNextProjectStatus(t *testing.T) {
	cases := []struct {
		cur, op, want string
	}{
		{ProjectActive, "archive", ProjectArchived},
		{ProjectArchived, "unarchive", ProjectActive},
		{ProjectArchived, "archive", ""},
		{ProjectActive, "unarchive", ""},
	}
	for _, tc := range cases {
		got, err := NextProjectStatus(tc.cur, tc.op)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s %s: %q %v", tc.cur, tc.op, got, err)
		}
	}
}

func TestRoles(t *testing.T) {
	for _, r := range []string{"tenant_admin", "member", "auditor"} {
		if ValidateTenantRole(r) != nil {
			t.Errorf("tenant role %s", r)
		}
	}
	if !errors.Is(ValidateTenantRole("project_admin"), ErrInvalidRole) || !errors.Is(ValidateProjectRole("member"), ErrInvalidRole) {
		t.Error("cross-level roles must be rejected")
	}
	for _, r := range []string{"project_admin", "project_member"} {
		if ValidateProjectRole(r) != nil {
			t.Errorf("project role %s", r)
		}
	}
}

func TestCheckTenantAdminChange(t *testing.T) {
	cases := []struct {
		name                                   string
		admins                                 int64
		curRole, curStatus, newRole, newStatus string
		want                                   error
	}{
		{"demote last admin", 1, "tenant_admin", "active", "member", "active", ErrLastTenantAdmin},
		{"disable last admin", 1, "tenant_admin", "active", "tenant_admin", "disabled", ErrLastTenantAdmin},
		{"demote one of two", 2, "tenant_admin", "active", "member", "active", nil},
		{"promote member", 1, "member", "active", "tenant_admin", "active", nil},
		{"disable member", 1, "member", "active", "member", "disabled", nil},
		{"disabled admin changes", 1, "tenant_admin", "disabled", "member", "disabled", nil},
	}
	for _, tc := range cases {
		if err := CheckTenantAdminChange(tc.admins, tc.curRole, tc.curStatus, tc.newRole, tc.newStatus); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v", tc.name, err)
		}
	}
}

func TestCheckInvitationUsable(t *testing.T) {
	now := time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)
	if CheckInvitationUsable(now.Add(time.Hour), false, false, now) != nil {
		t.Error("fresh invitation must be usable")
	}
	if !errors.Is(CheckInvitationUsable(now, false, false, now), ErrInvitationExpired) {
		t.Error("expired invitation")
	}
	if !errors.Is(CheckInvitationUsable(now.Add(time.Hour), true, false, now), ErrInvitationUsed) ||
		!errors.Is(CheckInvitationUsable(now.Add(time.Hour), false, true, now), ErrInvitationUsed) {
		t.Error("used or revoked invitation")
	}
}
