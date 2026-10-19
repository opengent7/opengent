import { createFileRoute, redirect } from "@tanstack/react-router";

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
  return (
    <BreakGlassApprovalPage
      key={`${tenant}:${grantId}`}
      tenantId={tenant}
      grantId={grantId}
      currentUser={me.user}
    />
  );
}
