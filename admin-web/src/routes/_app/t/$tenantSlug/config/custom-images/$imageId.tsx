import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { CustomImageDetailPage } from "~/features/custom-images/components/CustomImageDetailPage";
import { IMAGE_TABS } from "~/features/custom-images/search";

export const Route = createFileRoute("/_app/t/$tenantSlug/config/custom-images/$imageId")({
  validateSearch: z.object({ tab: z.enum(IMAGE_TABS).catch("spec").default("spec") }),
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
