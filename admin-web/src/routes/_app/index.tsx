import { createFileRoute, redirect } from "@tanstack/react-router";

import { landing } from "~/features/access/permissions";

export const Route = createFileRoute("/_app/")({
  beforeLoad: ({ context }) => {
    const to = landing(context.me);
    if (!to) throw redirect({ to: "/no-access" });
    if (to.area === "platform") throw redirect({ to: "/platform" });
    throw redirect({ to: "/t/$tenantSlug", params: { tenantSlug: to.slug } });
  },
});
