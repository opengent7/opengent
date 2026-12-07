import { redirect } from "@tanstack/react-router";

import { type Action, can, type TenantAccess } from "~/features/access/permissions";

export function requireCan(action: Action) {
  return ({ context }: { context: { access: TenantAccess } }) => {
    if (!can(context.access, action)) {
      throw redirect({ to: "/t/$tenantSlug", params: { tenantSlug: context.access.tenant.slug } });
    }
  };
}
