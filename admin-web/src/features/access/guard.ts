import { redirect } from "@tanstack/react-router";

import { type Action, can, type TenantAccess } from "~/features/access/permissions";

/** 路由守卫：没有权限时回到租户首页（首页再按角色跳到可见的模块）。 */
export function requireCan(action: Action) {
  return ({ context }: { context: { access: TenantAccess } }) => {
    if (!can(context.access, action)) {
      throw redirect({ to: "/t/$tenantSlug", params: { tenantSlug: context.access.tenant.slug } });
    }
  };
}
