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

// 审计员在租户级仅允许只读操作，严禁任何租户级写操作或全量资源枚举。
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

// Exhaustive formal verification over ALL (SuperAdmin, TenantRole, ProjectRole, Action) tuples proving:
//  1. Role hierarchy monotonicity (SuperAdmin >= TenantAdmin >= ProjectAdmin >= ProjectMember >= None)
//  2. Auditor tenant-level write-denial and isolation when unassigned to a project
//  3. Privilege containment, anti-enumeration (404 vs 403), and fail-closed on unknown roles/actions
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

	// 1. Platform actions: strictly SuperAdmin-only, non-super always receives 403 PERMISSION_DENIED.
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

	// 2. Tenant actions: monotonicity, Auditor write-denial, outsider 404 containment, fail-closed unknowns.
	tenantActionsWithUnknown := append(slices.Clone(allTenantActions), TenantAction(""), TenantAction("tenant.unknown"))
	for _, a := range tenantActionsWithUnknown {
		known := slices.Contains(allTenantActions, a)
		for _, sa := range superFlags {
			for _, tr := range tenantRoles {
				p := Principal{UserID: "usr_test", SuperAdmin: sa, TenantRole: tr}
				err := CanTenant(p, a)

				// Unknown actions must always fail closed.
				if !known && err == nil {
					t.Errorf("CanTenant(%+v, %q): unknown action unexpectedly allowed", p, a)
				}
				// Outsiders (!SuperAdmin && TenantRole=="") must always receive 404 NOT_FOUND.
				if !sa && tr == "" && codeOf(err) != errs.CodeNotFound {
					t.Errorf("CanTenant(%+v, %q) code = %q, want NOT_FOUND", p, a, codeOf(err))
				}
				// Unknown tenant roles (!SuperAdmin) must never be allowed.
				if !sa && tr == "unknown_tenant_role" && err == nil {
					t.Errorf("CanTenant(%+v, %q): unknown tenant role unexpectedly allowed", p, a)
				}
				// SuperAdmin-only actions must never allow non-SuperAdmin.
				if superAdminOnly[a] && !sa && err == nil {
					t.Errorf("CanTenant(%+v, %q): superAdminOnly action allowed non-super", p, a)
				}
				// Auditor write-denial: only explicit read-only tenant actions may succeed.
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

		// Monotonicity across tenant hierarchy: SuperAdmin >= TenantAdmin >= {Member, Auditor} >= Outsider.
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

	// 3. Project actions: exhaustive over (SuperAdmin, TenantRole, ProjectRole, ProjectAction).
	projectActionsWithUnknown := append(slices.Clone(allProjectActions), ProjectAction(""), ProjectAction("project.unknown"))
	for _, a := range projectActionsWithUnknown {
		known := slices.Contains(allProjectActions, a)
		for _, sa := range superFlags {
			for _, tr := range tenantRoles {
				p := Principal{UserID: "usr_test", SuperAdmin: sa, TenantRole: tr}
				for _, pr := range projectRoles {
					err := CanProject(p, pr, a)

					// Unknown actions must fail closed even for SuperAdmin / TenantAdmin.
					if !known && err == nil {
						t.Errorf("CanProject(%+v, %q, %q): unknown action allowed", p, pr, a)
					}
					// Outsiders (!SuperAdmin && TenantRole=="") must NEVER gain access via projectRole and must get 404.
					if !sa && tr == "" && codeOf(err) != errs.CodeNotFound {
						t.Errorf("CanProject(outsider, %q, %q) code = %q, want NOT_FOUND", pr, a, codeOf(err))
					}
					// Non-admin tenant members without project membership must get 404 (anti-enumeration).
					if !sa && tr != TenantAdmin && pr == "" && codeOf(err) != errs.CodeNotFound {
						t.Errorf("CanProject(%+v, empty, %q) code = %q, want NOT_FOUND", p, a, codeOf(err))
					}
					// Unknown project roles must fail closed for non-admin principals.
					if !sa && tr != TenantAdmin && pr == "unknown_project_role" && err == nil {
						t.Errorf("CanProject(%+v, unknown_project_role, %q) unexpectedly allowed", p, a)
					}
					// Archive & Delete are strictly tenant-admin/super-admin operations (never ProjectAdmin).
					if (a == ProjectArchive || a == ProjectDelete) && !sa && tr != TenantAdmin && err == nil {
						t.Errorf("CanProject(%+v, %q, %q): tenant-only lifecycle op allowed non-tenant-admin", p, pr, a)
					}
				}

				// Monotonicity within fixed non-admin tenant role: ProjectAdmin >= ProjectMember >= "".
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

		// Full cross-tier monotonicity: SuperAdmin >= TenantAdmin >= Member+ProjectAdmin >= Member+ProjectMember >= Member+"" >= Outsider+ProjectAdmin.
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

	// 4. CanInstance exhaustive invariants over (SuperAdmin, TenantRole, ProjectRole, owner).
	for _, sa := range superFlags {
		for _, tr := range tenantRoles {
			p := Principal{UserID: "usr_test", SuperAdmin: sa, TenantRole: tr}
			for _, pr := range projectRoles {
				for _, owner := range bools {
					admin, err := CanInstance(p, pr, owner)

					// admin==true must always imply err==nil.
					if admin && err != nil {
						t.Errorf("CanInstance(%+v, %q, owner=%v): admin=true with err=%v", p, pr, owner, err)
					}
					// Outsiders must always get 404 NOT_FOUND even if owner==true and pr==ProjectAdmin.
					if !sa && tr == "" && (admin || codeOf(err) != errs.CodeNotFound) {
						t.Errorf("CanInstance(outsider, %q, owner=%v) = (%v, %v), want (false, NOT_FOUND)", pr, owner, admin, err)
					}
					// Unassigned auditor/member must always get 404 NOT_FOUND even if owner==true.
					if !sa && tr != TenantAdmin && pr == "" && (admin || codeOf(err) != errs.CodeNotFound) {
						t.Errorf("CanInstance(%+v, empty, owner=%v) = (%v, %v), want (false, NOT_FOUND)", p, owner, admin, err)
					}
					// Non-owner ProjectMember must never see another member's instance (member-private red line).
					if !sa && tr != TenantAdmin && pr == ProjectMember && !owner && (admin || codeOf(err) != errs.CodeNotFound) {
						t.Errorf("CanInstance(%+v, ProjectMember, owner=false) = (%v, %v), want (false, NOT_FOUND)", p, admin, err)
					}
					// SuperAdmin and TenantAdmin always hold admin access regardless of owner/projectRole.
					if (sa || tr == TenantAdmin) && (!admin || err != nil) {
						t.Errorf("CanInstance(%+v, %q, owner=%v) = (%v, %v), want (true, nil)", p, pr, owner, admin, err)
					}
				}
			}
		}
	}

	// 5. Image choice helpers: monotonicity in role hierarchy and policy switches.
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
