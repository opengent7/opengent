package authz

import (
	"errors"
	"fmt"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// outcome 是判定结果：允许、403、404。
type outcome string

const (
	allow    outcome = "allow"
	forbid   outcome = "403"
	notFound outcome = "404"
)

func outcomeOf(err error) outcome {
	var e *errs.Error
	switch {
	case err == nil:
		return allow
	case errors.As(err, &e) && e.Code == errs.CodePermissionDenied:
		return forbid
	case errors.As(err, &e) && e.Code == errs.CodeNotFound:
		return notFound
	}
	return outcome(fmt.Sprint(err))
}

var principals = map[string]Principal{
	"super_admin":  {UserID: "u", SuperAdmin: true},
	"tenant_admin": {UserID: "u", TenantRole: TenantAdmin},
	"member":       {UserID: "u", TenantRole: Member},
	"auditor":      {UserID: "u", TenantRole: Auditor},
	"outsider":     {UserID: "u"},
}

func TestCanTenantMatrix(t *testing.T) {
	want := map[TenantAction]map[string]outcome{
		TenantRead:            {"super_admin": allow, "tenant_admin": allow, "member": allow, "auditor": allow, "outsider": notFound},
		TenantUpdate:          {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		ProjectListAll:        {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		ProjectCreate:         {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		MemberList:            {"super_admin": allow, "tenant_admin": allow, "member": allow, "auditor": allow, "outsider": notFound},
		TargetManage:          {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		TargetListAll:         {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		SSOManage:             {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		MemberManage:          {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		InstanceListAll:       {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		QuotaManage:           {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		EgressManage:          {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		SecretManage:          {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		CapabilityManage:      {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		LifecyclePolicyManage: {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		AuditRead:             {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": allow, "outsider": notFound},
		InstanceClassManage:   {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		ModelProviderManage:   {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		AgentManage:           {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		// 模型网关（plan-model-gateway-plugins.md §5.5、§11 第 5、7 项）：审计员不能管理凭据，只读全租户 LLM 用量聚合；
		// 估算费用随可见范围返回（产品负责人 2026-10-22），不再单独授权。
		ModelGatewayManage:    {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		RouteGroupManage:      {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		ModelVirtualKeyManage: {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": forbid, "outsider": notFound},
		ModelUsageRead:        {"super_admin": allow, "tenant_admin": allow, "member": forbid, "auditor": allow, "outsider": notFound},
		TenantChangeStatus:    {"super_admin": allow, "tenant_admin": forbid, "member": forbid, "auditor": forbid, "outsider": notFound},
		TenantSetPlan:         {"super_admin": allow, "tenant_admin": forbid, "member": forbid, "auditor": forbid, "outsider": notFound},
	}
	for action, row := range want {
		for name, exp := range row {
			if got := outcomeOf(CanTenant(principals[name], action)); got != exp {
				t.Errorf("%s / %s: got %s, want %s", action, name, got, exp)
			}
		}
	}
}

func TestCanProjectMatrix(t *testing.T) {
	type key struct{ principal, projectRole string }
	cases := []key{
		{"super_admin", ""},
		{"tenant_admin", ""},
		{"tenant_admin", ProjectMember},
		{"member", ProjectAdmin},
		{"member", ProjectMember},
		{"member", ""},
		{"auditor", ""},
		{"auditor", ProjectMember},
		{"outsider", ProjectAdmin},
		{"outsider", ""},
	}
	want := map[ProjectAction][]outcome{
		//                     super  tadmin tadmin+pm  m+padmin m+pm    m      aud    aud+pm  out+pa   out
		ProjectRead:               {allow, allow, allow, allow, allow, notFound, notFound, allow, notFound, notFound},
		ProjectUpdate:             {allow, allow, allow, allow, forbid, notFound, notFound, forbid, notFound, notFound},
		ProjectManageMembers:      {allow, allow, allow, allow, forbid, notFound, notFound, forbid, notFound, notFound},
		ProjectArchive:            {allow, allow, allow, forbid, forbid, notFound, notFound, forbid, notFound, notFound},
		ProjectDelete:             {allow, allow, allow, forbid, forbid, notFound, notFound, forbid, notFound, notFound},
		ProjectCreateInstance:     {allow, allow, allow, allow, allow, notFound, notFound, allow, notFound, notFound},
		ProjectManageSecrets:      {allow, allow, allow, allow, forbid, notFound, notFound, forbid, notFound, notFound},
		ProjectManageCapabilities: {allow, allow, allow, allow, forbid, notFound, notFound, forbid, notFound, notFound},
		ProjectReadModelUsage:     {allow, allow, allow, allow, forbid, notFound, notFound, forbid, notFound, notFound},
	}
	for action, row := range want {
		for i, k := range cases {
			if got := outcomeOf(CanProject(principals[k.principal], k.projectRole, action)); got != row[i] {
				t.Errorf("%s / %s+%q: got %s, want %s", action, k.principal, k.projectRole, got, row[i])
			}
		}
	}
	if outcomeOf(CanProject(principals["tenant_admin"], "", ProjectAction("unknown"))) != forbid {
		t.Error("unknown actions must be denied even for tenant admins")
	}
}

func TestCanPlatform(t *testing.T) {
	for _, a := range []PlatformAction{
		PlatformListTenants, PlatformCreateTenant, PlatformListPlans, PlatformManageCatalog, PlatformReadAudit,
		PlatformManageSettings, PlatformManagePlans, PlatformListAll, PlatformEnterTenantView,
	} {
		for name, p := range principals {
			want := forbid
			if name == "super_admin" {
				want = allow
			}
			if got := outcomeOf(CanPlatform(p, a)); got != want {
				t.Errorf("%s / %s: got %s, want %s", a, name, got, want)
			}
		}
	}
}

func TestCanInstance(t *testing.T) {
	super := Principal{UserID: "u", SuperAdmin: true}
	tadmin := Principal{UserID: "u", TenantRole: TenantAdmin}
	member := Principal{UserID: "u", TenantRole: Member}
	outsider := Principal{UserID: "u"}
	cases := []struct {
		name  string
		p     Principal
		role  string
		owner bool
		want  outcome
		admin bool
	}{
		{"super admin", super, "", false, allow, true},
		{"tenant admin", tadmin, "", false, allow, true},
		{"project admin of the project", member, ProjectAdmin, false, allow, true},
		{"owner who is a project member", member, ProjectMember, true, allow, false},
		{"owner removed from the project", member, "", true, notFound, false},
		{"other member of the project", member, ProjectMember, false, notFound, false},
		{"member of another project", member, "", false, notFound, false},
		{"not a tenant member", outsider, ProjectAdmin, true, notFound, false},
	}
	for _, tc := range cases {
		admin, err := CanInstance(tc.p, tc.role, tc.owner)
		if got := outcomeOf(err); got != tc.want || admin != tc.admin {
			t.Errorf("%s: got %s admin=%v, want %s admin=%v", tc.name, got, admin, tc.want, tc.admin)
		}
	}
}

func TestCanChooseStandardImage(t *testing.T) {
	tests := []struct {
		principal, role         string
		memberChoice, stdChoice bool
		want                    outcome
	}{
		{"member", ProjectMember, true, true, allow},
		{"member", ProjectMember, true, false, forbid}, // 默认：成员不能显式选择标准镜像（第 77 项）
		{"member", ProjectMember, false, true, forbid},
		{"member", ProjectMember, false, false, forbid},
		{"member", ProjectAdmin, false, false, allow},
		{"tenant_admin", "", false, false, allow},
		{"member", "", true, true, notFound},
		{"outsider", "", true, true, notFound},
	}
	for _, tc := range tests {
		err := CanChooseStandardImage(principals[tc.principal], tc.role, tc.memberChoice, tc.stdChoice)
		if got := outcomeOf(err); got != tc.want {
			t.Errorf("%s+%q member=%v standard=%v: got %s, want %s", tc.principal, tc.role, tc.memberChoice, tc.stdChoice, got, tc.want)
		}
		if tc.want == forbid && errs.From(err).Details["reason"] != "standard_image_choice_disabled" {
			t.Errorf("forbidden reason: %v", errs.From(err).Details)
		}
	}
}

func TestCanChooseCustomImage(t *testing.T) {
	tests := []struct {
		principal, role string
		choice          bool
		want            outcome
	}{
		{"member", ProjectMember, true, allow},
		{"member", ProjectMember, false, forbid},
		{"member", ProjectAdmin, false, allow},
		{"tenant_admin", "", false, allow},
		{"member", "", true, notFound},
		{"outsider", "", true, notFound},
	}
	for _, tc := range tests {
		if got := outcomeOf(CanChooseCustomImage(principals[tc.principal], tc.role, tc.choice)); got != tc.want {
			t.Errorf("%s+%q choice=%v: got %s, want %s", tc.principal, tc.role, tc.choice, got, tc.want)
		}
	}
}
