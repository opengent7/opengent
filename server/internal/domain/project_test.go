package domain

import (
	"errors"
	"testing"
)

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
