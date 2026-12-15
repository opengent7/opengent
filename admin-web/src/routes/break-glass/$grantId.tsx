import { createFileRoute, redirect } from "@tanstack/react-router";

import { membershipHasAdminAccess } from "~/features/access/permissions";
import { meQuery } from "~/features/auth/api";
import { restoreSession } from "~/features/auth/session";
import { BreakGlassApprovalPage } from "~/features/breakGlass/components/BreakGlassApprovalPage";
import { detectLocale, setLocale } from "~/i18n";
import { setCurrentTimeZone } from "~/lib/format";

// Email links must remain accessible to owners who cannot enter the admin shell.
export const Route = createFileRoute("/break-glass/$grantId")({
  validateSearch: (search: Record<string, unknown>) => ({
    tenant: typeof search.tenant === "string" ? search.tenant : "",
  }),
  beforeLoad: async ({ context, location }) => {
    if (!(await restoreSession())) {
      throw redirect({ to: "/login", search: { redirect: location.href } });
    }
    const me = await context.queryClient.ensureQueryData(meQuery());
    if (me.user.must_change_password) {
      throw redirect({ to: "/change-password", search: { redirect: location.href } });
    }
    setCurrentTimeZone(me.user.timezone);
    await setLocale(detectLocale({ user: me.user.locale }), false);
    return { me };
  },
  component: BreakGlassApprovalRoute,
});

function BreakGlassApprovalRoute() {
  const { grantId } = Route.useParams();
  const { tenant } = Route.useSearch();
  const { me } = Route.useRouteContext();
  const membership = me.tenants.find((t) => t.id === tenant || t.slug === tenant);
  const canRevokeAsAdmin = me.user.is_super_admin || membership?.role === "tenant_admin";
  const instanceTenantSlug =
    membership && membershipHasAdminAccess(membership) ? membership.slug : undefined;
  return (
    <BreakGlassApprovalPage
      key={`${tenant}:${grantId}`}
      tenantId={membership?.id ?? tenant}
      grantId={grantId}
      currentUser={me.user}
      canRevokeAsAdmin={canRevokeAsAdmin}
      instanceTenantSlug={instanceTenantSlug}
    />
  );
}
