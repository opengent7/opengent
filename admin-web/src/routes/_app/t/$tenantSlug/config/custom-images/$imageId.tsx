import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { CustomImageDetailPage } from "~/features/custom-images/components/CustomImageDetailPage";
import { IMAGE_TABS } from "~/features/custom-images/search";
import { defineSearchSchema, parseEnum } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images/$imageId")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(IMAGE_TABS, raw.tab, "spec"),
  })),
  search: { middlewares: [stripSearchParams({ tab: "spec" as const })] },
  component: CustomImageRoute,
});

function CustomImageRoute() {
  const { tenantSlug, imageId } = Route.useParams();
  const { tab } = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <CustomImageDetailPage
      tenant={tenantSlug}
      imageId={imageId}
      tab={tab}
      onTabChange={(next) => void navigate({ search: { tab: next }, replace: true })}
    />
  );
}
