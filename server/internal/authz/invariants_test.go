package authz

import (
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

var allPlatformActions = []PlatformAction{
	PlatformListTenants,
	PlatformCreateTenant,
	PlatformListPlans,
	PlatformManageCatalog,
	PlatformReadAudit,
	PlatformManageSettings,
	PlatformManagePlans,
	PlatformListAll,
	PlatformEnterTenantView,
	PlatformManagePool,
	PlatformOverview,
}

var allTenantActions = []TenantAction{
	TenantRead,
	TenantUpdate,
	ProjectListAll,
	ProjectCreate,
	MemberList,
	MemberManage,
	SSOManage,
	TargetManage,
	TargetListAll,
	InstanceListAll,
	ModelProviderManage,
	InstanceClassManage,
	QuotaManage,
	AuditRead,
	LifecyclePolicyManage,
	EgressManage,
	SecretManage,
	CapabilityManage,
	UsageRead,
	ServiceAccountManage,
	AgentManage,
	ModelGatewayManage,
	ModelGatewayPolicyRead,
	ModelGatewayPolicyManage,
	RouteGroupManage,
	ModelVirtualKeyManage,
	ModelUsageRead,
	CustomImageManage,
	CustomImageApprove,
	EvalManage,
	TenantChangeStatus,
	TenantCancelDeletion,
	TenantSetPlan,
}

var allProjectActions = []ProjectAction{
	ProjectRead,
	ProjectUpdate,
	ProjectManageMembers,
	ProjectArchive,
	ProjectDelete,
	ProjectCreateInstance,
	ProjectManageSecrets,
	ProjectManageCapabilities,
	ProjectReadModelUsage,
	ProjectManageCustomImages,
}

var auditorAllowedTenantActions = map[TenantAction]bool{
	TenantRead:             true,
	MemberList:             true,
	AuditRead:              true,
	ModelGatewayPolicyRead: true,
	ModelUsageRead:         true,
}

func TestFormalAuthzRuleCompleteness(t *testing.T) {
	for action := range tenantRules {
		if !slices.Contains(allTenantActions, action) {
			t.Errorf("tenantRules contains unregistered action %q; add it to formal verifier", action)
		}
	}
	for action := range superAdminOnly {
		if !slices.Contains(allTenantActions, action) {
			t.Errorf("superAdminOnly contains unregistered action %q; add it to formal verifier", action)
		}
	}
	for action := range projectRules {
		if !slices.Contains(allProjectActions, action) {
			t.Errorf("projectRules contains unregistered action %q; add it to formal verifier", action)
		}
	}
}

func TestFormalAuthzInvariantsExhaustive(t *testing.T) {
	superFlags := []bool{false, true}
	tenantRoles := []string{"", Auditor, Member, TenantAdmin, "unknown_tenant_role"}
	projectRoles := []string{"", ProjectMember, ProjectAdmin, "unknown_project_role"}
	bools := []bool{false, true}

	allowBool := func(err error) bool { return err == nil }
	codeOf := func(err error) errs.Code {
		if err == nil {
			return ""
		}
		return errs.From(err).Code
	}

	platformActions := append(slices.Clone(allPlatformActions), PlatformAction(""), PlatformAction("platform.unknown"))
	for _, sa := range superFlags {
		for _, tr := range tenantRoles {
			p := Principal{UserID: "usr_test", SuperAdmin: sa, TenantRole: tr}
			for _, a := range platformActions {
				err := CanPlatform(p, a)
				if sa {
					if err != nil {
						t.Errorf("CanPlatform(%+v, %q) = %v, want nil", p, a, err)
					}
				} else {
					if codeOf(err) != errs.CodePermissionDenied {
						t.Errorf("CanPlatform(%+v, %q) code = %q, want PERMISSION_DENIED", p, a, codeOf(err))
					}
				}
			}
		}
	}

	tenantActionsWithUnknown := append(slices.Clone(allTenantActions), TenantAction(""), TenantAction("tenant.unknown"))
	for _, a := range tenantActionsWithUnknown {
		known := slices.Contains(allTenantActions, a)
		for _, sa := range superFlags {
			for _, tr := range tenantRoles {
				p := Principal{UserID: "usr_test", SuperAdmin: sa, TenantRole: tr}
				err := CanTenant(p, a)

				if !known && err == nil {
					t.Errorf("CanTenant(%+v, %q): unknown action unexpectedly allowed", p, a)
				}
				if !sa && tr == "" && codeOf(err) != errs.CodeNotFound {
					t.Errorf("CanTenant(%+v, %q) code = %q, want NOT_FOUND", p, a, codeOf(err))
				}
				if !sa && tr == "unknown_tenant_role" && err == nil {
					t.Errorf("CanTenant(%+v, %q): unknown tenant role unexpectedly allowed", p, a)
				}
				if superAdminOnly[a] && !sa && err == nil {
					t.Errorf("CanTenant(%+v, %q): superAdminOnly action allowed non-super", p, a)
				}
				if !sa && tr == Auditor {
					if allowBool(err) && !auditorAllowedTenantActions[a] {
						t.Errorf("Auditor allowed non-read-only tenant action %q", a)
					}
					if !auditorAllowedTenantActions[a] && codeOf(err) != errs.CodePermissionDenied {
						t.Errorf("Auditor denied %q with code %q, want PERMISSION_DENIED", a, codeOf(err))
					}
				}
			}
		}

		for _, tr := range tenantRoles {
			superAllow := allowBool(CanTenant(Principal{UserID: "u", SuperAdmin: true, TenantRole: tr}, a))
			tAdminAllow := allowBool(CanTenant(Principal{UserID: "u", TenantRole: TenantAdmin}, a))
			memberAllow := allowBool(CanTenant(Principal{UserID: "u", TenantRole: Member}, a))
			auditorAllow := allowBool(CanTenant(Principal{UserID: "u", TenantRole: Auditor}, a))
			outsiderAllow := allowBool(CanTenant(Principal{UserID: "u"}, a))

			if tAdminAllow && !superAllow {
				t.Errorf("monotonicity violation on %q: TenantAdmin allowed but SuperAdmin(role=%q) denied", a, tr)
			}
			if memberAllow && !tAdminAllow {
				t.Errorf("monotonicity violation on %q: Member allowed but TenantAdmin denied", a)
			}
			if auditorAllow && !tAdminAllow {
				t.Errorf("monotonicity violation on %q: Auditor allowed but TenantAdmin denied", a)
			}
			if outsiderAllow {
				t.Errorf("containment violation on %q: Outsider allowed", a)
			}
		}
	}

	projectActionsWithUnknown := append(slices.Clone(allProjectActions), ProjectAction(""), ProjectAction("project.unknown"))
	for _, a := range projectActionsWithUnknown {
		known := slices.Contains(allProjectActions, a)
		for _, sa := range superFlags {
			for _, tr := range tenantRoles {
				p := Principal{UserID: "usr_test", SuperAdmin: sa, TenantRole: tr}
				for _, pr := range projectRoles {
					err := CanProject(p, pr, a)

					if !known && err == nil {
						t.Errorf("CanProject(%+v, %q, %q): unknown action allowed", p, pr, a)
					}
					if !sa && tr == "" && codeOf(err) != errs.CodeNotFound {
						t.Errorf("CanProject(outsider, %q, %q) code = %q, want NOT_FOUND", pr, a, codeOf(err))
					}
					if !sa && tr != TenantAdmin && pr == "" && codeOf(err) != errs.CodeNotFound {
						t.Errorf("CanProject(%+v, empty, %q) code = %q, want NOT_FOUND", p, a, codeOf(err))
					}
					if !sa && tr != TenantAdmin && pr == "unknown_project_role" && err == nil {
						t.Errorf("CanProject(%+v, unknown_project_role, %q) unexpectedly allowed", p, a)
					}
					if (a == ProjectArchive || a == ProjectDelete) && !sa && tr != TenantAdmin && err == nil {
						t.Errorf("CanProject(%+v, %q, %q): tenant-only lifecycle op allowed non-tenant-admin", p, pr, a)
					}
				}

				if !sa && tr != "" && tr != TenantAdmin {
					paAllow := allowBool(CanProject(p, ProjectAdmin, a))
					pmAllow := allowBool(CanProject(p, ProjectMember, a))
					noneAllow := allowBool(CanProject(p, "", a))
					if pmAllow && !paAllow {
						t.Errorf("project monotonicity violation on %q (tr=%q): ProjectMember allowed but ProjectAdmin denied", a, tr)
					}
					if noneAllow && !pmAllow {
						t.Errorf("project monotonicity violation on %q (tr=%q): none allowed but ProjectMember denied", a, tr)
					}
				}
			}
		}

		superAllow := allowBool(CanProject(Principal{UserID: "u", SuperAdmin: true}, "", a))
		tAdminAllow := allowBool(CanProject(Principal{UserID: "u", TenantRole: TenantAdmin}, "", a))
		pAdminAllow := allowBool(CanProject(Principal{UserID: "u", TenantRole: Member}, ProjectAdmin, a))
		pMemberAllow := allowBool(CanProject(Principal{UserID: "u", TenantRole: Member}, ProjectMember, a))
		noProjAllow := allowBool(CanProject(Principal{UserID: "u", TenantRole: Member}, "", a))
		outsiderAllow := allowBool(CanProject(Principal{UserID: "u"}, ProjectAdmin, a))

		chain := []struct {
			name string
			ok   bool
		}{
			{"SuperAdmin", superAllow},
			{"TenantAdmin", tAdminAllow},
			{"ProjectAdmin", pAdminAllow},
			{"ProjectMember", pMemberAllow},
			{"TenantMemberOnly", noProjAllow},
			{"OutsiderWithProjectAdmin", outsiderAllow},
		}
		for i := 0; i < len(chain)-1; i++ {
			if chain[i+1].ok && !chain[i].ok {
				t.Errorf("hierarchy violation on %q: %s allowed while %s denied", a, chain[i+1].name, chain[i].name)
			}
		}
		if outsiderAllow {
			t.Errorf("containment violation on %q: outsider with ProjectAdmin allowed", a)
		}
	}

	for _, sa := range superFlags {
		for _, tr := range tenantRoles {
			p := Principal{UserID: "usr_test", SuperAdmin: sa, TenantRole: tr}
			for _, pr := range projectRoles {
				for _, owner := range bools {
					admin, err := CanInstance(p, pr, owner)

					if admin && err != nil {
						t.Errorf("CanInstance(%+v, %q, owner=%v): admin=true with err=%v", p, pr, owner, err)
					}
					if !sa && tr == "" && (admin || codeOf(err) != errs.CodeNotFound) {
						t.Errorf("CanInstance(outsider, %q, owner=%v) = (%v, %v), want (false, NOT_FOUND)", pr, owner, admin, err)
					}
					if !sa && tr != TenantAdmin && pr == "" && (admin || codeOf(err) != errs.CodeNotFound) {
						t.Errorf("CanInstance(%+v, empty, owner=%v) = (%v, %v), want (false, NOT_FOUND)", p, owner, admin, err)
					}
					if !sa && tr != TenantAdmin && pr == ProjectMember && !owner && (admin || codeOf(err) != errs.CodeNotFound) {
						t.Errorf("CanInstance(%+v, ProjectMember, owner=false) = (%v, %v), want (false, NOT_FOUND)", p, admin, err)
					}
					if (sa || tr == TenantAdmin) && (!admin || err != nil) {
						t.Errorf("CanInstance(%+v, %q, owner=%v) = (%v, %v), want (true, nil)", p, pr, owner, admin, err)
					}
				}
			}
		}
	}

	for _, memberChoice := range bools {
		for _, stdChoice := range bools {
			levels := []struct {
				name string
				p    Principal
				pr   string
			}{
				{"SuperAdmin", Principal{UserID: "u", SuperAdmin: true}, ""},
				{"TenantAdmin", Principal{UserID: "u", TenantRole: TenantAdmin}, ""},
				{"ProjectAdmin", Principal{UserID: "u", TenantRole: Member}, ProjectAdmin},
				{"ProjectMember", Principal{UserID: "u", TenantRole: Member}, ProjectMember},
				{"TenantMemberOnly", Principal{UserID: "u", TenantRole: Member}, ""},
				{"Outsider", Principal{UserID: "u"}, ProjectAdmin},
			}
			for i := 0; i < len(levels)-1; i++ {
				hi, lo := levels[i], levels[i+1]
				if allowBool(CanChooseCustomImage(lo.p, lo.pr, memberChoice)) &&
					!allowBool(CanChooseCustomImage(hi.p, hi.pr, memberChoice)) {
					t.Errorf("CanChooseCustomImage monotonicity violation (memberChoice=%v): %s > %s", memberChoice, lo.name, hi.name)
				}
				if allowBool(CanChooseStandardImage(lo.p, lo.pr, memberChoice, stdChoice)) &&
					!allowBool(CanChooseStandardImage(hi.p, hi.pr, memberChoice, stdChoice)) {
					t.Errorf("CanChooseStandardImage monotonicity violation (%v,%v): %s > %s", memberChoice, stdChoice, lo.name, hi.name)
				}
			}
		}
	}
}
