import type { components } from "@opengent/sdk";

type Me = components["schemas"]["Me"];
type Membership = components["schemas"]["TenantMembership"];

/**
 * 当前用户在一个租户中的访问上下文（需求文档 §3.2、§10.1）。前端只用它决定菜单与按钮的显隐，真正的鉴权在后端。
 */
export type TenantAccess = {
  tenant: { id: string; slug: string; name: string; status: Membership["status"] };
  isSuperAdmin: boolean;
  /** 租户角色；超级管理员以租户视图进入非成员租户时为 null。 */
  tenantRole: Membership["role"] | null;
  /** 超级管理员以租户视图管理该租户（不是该租户的租户管理员），顶栏常驻提示（§10.2.14）。 */
  viaPlatform: boolean;
  /** 调用者担任项目管理员的项目。 */
  managedProjectIds: readonly string[];
};

/** 租户区与平台区的操作。资源相关的操作（project.manage）需要传项目 ID。 */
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

/** 租户管理员能做的事；超级管理员在租户视图中等同租户管理员。 */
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

export function isTenantAdmin(a: TenantAccess): boolean {
  return a.isSuperAdmin || a.tenantRole === "tenant_admin";
}

/**
 * 判断是否允许：租户管理员（含超级管理员）全部；项目管理员可管理自己的项目、查看其用量；审计员只读审计日志与模型用量（P1）；
 * 项目成员不使用 Admin Web。
 */
export function can(a: TenantAccess, action: Action, resource?: { projectId?: string }): boolean {
  if (isTenantAdmin(a)) return TENANT_ADMIN_ACTIONS.has(action);
  switch (action) {
    case "projects.view":
      return a.managedProjectIds.length > 0;
    // 用量菜单：项目管理员看所管理项目的资源与模型用量；审计员只读全租户模型用量，费用由接口按可见范围返回。
    case "usage.view":
      return a.tenantRole === "auditor" || can(a, "resource_usage.view", resource);
    case "resource_usage.view":
      return (
        a.managedProjectIds.length > 0 &&
        (resource?.projectId === undefined || a.managedProjectIds.includes(resource.projectId))
      );
    case "project.manage":
      return resource?.projectId !== undefined && a.managedProjectIds.includes(resource.projectId);
    // 自定义镜像（plan-custom-images.md 3.1）：项目管理员看到对其项目可用的镜像，只能维护所管理项目的项目自用镜像；
    // 租户公用镜像（没有 projectId）与修订审批只限租户管理员。
    case "custom_images.view":
      return a.managedProjectIds.length > 0;
    case "custom_image.manage":
      return resource?.projectId !== undefined && a.managedProjectIds.includes(resource.projectId);
    case "audit.view":
      return a.tenantRole === "auditor";
    case "model_gateway_policy.read":
      return a.tenantRole === "auditor";
    default:
      return false;
  }
}

/** 是否可以使用该租户的 Admin Web（至少有一个可见模块）。 */
export function hasAdminAccess(a: TenantAccess): boolean {
  return can(a, "dashboard.view") || can(a, "projects.view") || can(a, "audit.view");
}

/** 进入租户时的首页：Dashboard → 项目 → 审计日志。 */
export function tenantHome(a: TenantAccess): "dashboard" | "projects" | "audit" | null {
  if (can(a, "dashboard.view")) return "dashboard";
  if (can(a, "projects.view")) return "projects";
  if (can(a, "audit.view")) return "audit";
  return null;
}

/** 构建访问上下文；membership 为空且不是超级管理员时返回 null（无权访问该租户）。 */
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

/**
 * 成员身份是否能使用该租户的 Admin Web：租户管理员、审计员，或担任项目管理员的成员。旧版服务端不返回
 * manages_projects，这时按可以使用处理，由进入租户时的访问上下文最终判断。
 */
export function membershipHasAdminAccess(m: Membership): boolean {
  return m.role !== "member" || m.manages_projects !== false;
}

/**
 * 登录后的落点：超级管理员进平台区；其他用户进上次使用且能管理的租户，否则进第一个能管理的正常租户；
 * 都不能管理时进第一个正常租户（显示该租户的无权访问说明）；没有任何租户时为 null（显示无权访问）。
 */
export function landing(me: Me): { area: "platform" } | { area: "tenant"; slug: string } | null {
  if (me.user.is_super_admin) return { area: "platform" };
  const active = me.tenants.filter((t) => t.status === "active");
  const manageable = active.filter(membershipHasAdminAccess);
  const last = manageable.find((t) => t.id === me.last_tenant_id);
  const pick = last ?? manageable[0] ?? active[0];
  return pick ? { area: "tenant", slug: pick.slug } : null;
}
