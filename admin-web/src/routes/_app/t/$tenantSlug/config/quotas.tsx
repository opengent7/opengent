import { createFileRoute } from "@tanstack/react-router";

import { requireCan } from "~/features/access/guard";
import { can } from "~/features/access/permissions";
import { tenantQuotaQuery } from "~/features/config/api";
import { QuotasPage } from "~/features/config/components/QuotasPage";
import { availablePlansQuery } from "~/features/settings/api";
import { membersPageQuery } from "~/features/users/api";

const QUOTA_PAGE_SIZE = 10;

export const Route = createFileRoute("/_app/t/$tenantSlug/config/quotas")({
  beforeLoad: requireCan("config.view"),
  preloadStaleTime: 0,
  loader: ({ context, params, preload }) => {
    if (preload) return;
    const { queryClient, tenant, access } = context;
    const { tenantSlug } = params;
    void queryClient.prefetchQuery(tenantQuotaQuery(tenantSlug));
    void queryClient.prefetchQuery(
      membersPageQuery(tenantSlug, undefined, undefined, QUOTA_PAGE_SIZE),
    );
    if (can(access, "settings.view")) {
      void queryClient.prefetchQuery(availablePlansQuery(tenant.id));
    }
  },
  component: () => <QuotasPage tenant={Route.useParams().tenantSlug} />,
});
