import type { components } from "@opengent/sdk";

type Me = components["schemas"]["Me"];
type Membership = components["schemas"]["TenantMembership"];

export type TenantAccess = {
  tenant: { id: string; slug: string; name: string; status: Membership["status"] };
  isSuperAdmin: boolean;
  tenantRole: Membership["role"] | null;
  viaPlatform: boolean;
  managedProjectIds: readonly string[];
};

export type Action =
  | "dashboard.view"
  | "projects.view"
  | "project.create"
  | "project.manage"
  | "users.view"
  | "service_accounts.view"
  | "machines.view"
  | "instances.view"
  | "agents.view"
  | "capabilities.view"
  | "eval.manage"
  | "config.view"
  | "model_gateway.manage"
  | "model_gateway_policy.read"
  | "custom_images.view"
  | "custom_image.manage"
  | "custom_image.approve"
  | "usage.view"
  | "resource_usage.view"
  | "audit.view"
  | "settings.view";

const TENANT_ADMIN_ACTIONS: ReadonlySet<Action> = new Set([
  "dashboard.view",
  "projects.view",
  "project.create",
  "project.manage",
  "users.view",
  "service_accounts.view",
  "machines.view",
  "instances.view",
  "agents.view",
  "capabilities.view",
  "eval.manage",
  "config.view",
  "model_gateway.manage",
  "model_gateway_policy.read",
  "custom_images.view",
  "custom_image.manage",
  "custom_image.approve",
  "usage.view",
  "resource_usage.view",
  "audit.view",
  "settings.view",
]);

const managedProjectSets = new WeakMap<
  readonly string[],
  { length: number; set: ReadonlySet<string> }
>();

function hasManagedProject(ids: readonly string[], projectId: string): boolean {
  if (ids.length <= 4) return ids.includes(projectId);
  let entry = managedProjectSets.get(ids);
  if (!entry || entry.length !== ids.length) {
    entry = { length: ids.length, set: new Set(ids) };
    managedProjectSets.set(ids, entry);
  }
  return entry.set.has(projectId);
}

export function isTenantAdmin(a: TenantAccess): boolean {
  return a.isSuperAdmin || a.tenantRole === "tenant_admin";
}

export function can(a: TenantAccess, action: Action, resource?: { projectId?: string }): boolean {
  if (isTenantAdmin(a)) return TENANT_ADMIN_ACTIONS.has(action);
  switch (action) {
    case "projects.view":
      return a.managedProjectIds.length > 0;
    case "usage.view":
      return a.tenantRole === "auditor" || can(a, "resource_usage.view", resource);
    case "resource_usage.view":
      return (
        a.managedProjectIds.length > 0 &&
        (resource?.projectId === undefined ||
          hasManagedProject(a.managedProjectIds, resource.projectId))
      );
    case "project.manage":
      return (
        resource?.projectId !== undefined &&
        hasManagedProject(a.managedProjectIds, resource.projectId)
      );
    case "custom_images.view":
      return a.managedProjectIds.length > 0;
    case "custom_image.manage":
      return (
        resource?.projectId !== undefined &&
        hasManagedProject(a.managedProjectIds, resource.projectId)
      );
    case "audit.view":
      return a.tenantRole === "auditor";
    case "model_gateway_policy.read":
      return a.tenantRole === "auditor";
    default:
      return false;
  }
}

export function hasAdminAccess(a: TenantAccess): boolean {
  return can(a, "dashboard.view") || can(a, "projects.view") || can(a, "audit.view");
}

export function tenantHome(a: TenantAccess): "dashboard" | "projects" | "audit" | null {
  if (can(a, "dashboard.view")) return "dashboard";
  if (can(a, "projects.view")) return "projects";
  if (can(a, "audit.view")) return "audit";
  return null;
}

export function tenantAccess(
  me: Me,
  tenant: TenantAccess["tenant"],
  projects: readonly { id: string; my_role?: "project_admin" | "project_member" }[],
): TenantAccess | null {
  const membership = me.tenants.find((t) => t.id === tenant.id);
  if (!membership && !me.user.is_super_admin) return null;
  const tenantRole = membership?.role ?? null;
  return {
    tenant,
    isSuperAdmin: me.user.is_super_admin,
    tenantRole,
    viaPlatform: me.user.is_super_admin && tenantRole !== "tenant_admin",
    managedProjectIds: projects.filter((p) => p.my_role === "project_admin").map((p) => p.id),
  };
}

export function membershipHasAdminAccess(m: Membership): boolean {
  return m.role !== "member" || m.manages_projects !== false;
}

export function needsProjectsForTenantAccess(
  me: Me,
  membership: Membership | undefined,
  tenantStatus?: Membership["status"],
): boolean {
  if (me.user.is_super_admin) return false;
  if (!membership) return false;
  if (membership.role === "tenant_admin") return false;
  if ((tenantStatus ?? membership.status) === "deleting") return false;
  return membership.manages_projects !== false;
}

export function landing(me: Me): { area: "platform" } | { area: "tenant"; slug: string } | null {
  if (me.user.is_super_admin) return { area: "platform" };
  const active = me.tenants.filter((t) => t.status === "active");
  const manageable = active.filter(membershipHasAdminAccess);
  const last = manageable.find((t) => t.id === me.last_tenant_id);
  const deletingAdmin = me.tenants.filter(
    (t) => t.status === "deleting" && t.role === "tenant_admin",
  );
  const pick = last ?? manageable[0] ?? deletingAdmin[0] ?? active[0];
  return pick ? { area: "tenant", slug: pick.slug } : null;
}
