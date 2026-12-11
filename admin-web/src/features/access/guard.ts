import { redirect } from "@tanstack/react-router";

import { type Action, can, type TenantAccess } from "~/features/access/permissions";
import { useShellStore } from "~/features/shell/store";

export function requireCan(action: Action) {
  return ({ context, preload }: { context: { access: TenantAccess }; preload?: boolean }) => {
    if (!can(context.access, action)) {
      if (!preload) useShellStore.getState().notifyPermissionDenied();
      throw redirect({ to: "/t/$tenantSlug", params: { tenantSlug: context.access.tenant.slug } });
    }
  };
}
