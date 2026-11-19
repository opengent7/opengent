import { createFileRoute, stripSearchParams } from "@tanstack/react-router";
import { z } from "zod";

import { ImageBuildPage } from "~/features/platform/components/ImageBuildPage";
import { IMAGE_BUILD_TABS } from "~/features/platform/search";
import { BUILD_STATUS_FILTERS } from "~/features/platform/imageBuild";

export const Route = createFileRoute("/_app/platform/image-build")({
  validateSearch: z.object({
    tab: z.enum(IMAGE_BUILD_TABS).catch("settings").default("settings"),
    status: z.enum(BUILD_STATUS_FILTERS).optional().catch(undefined),
    tenant: z.string().optional(),
    builder: z.string().optional(),
    cursor: z.string().optional(),
  }),
  search: { middlewares: [stripSearchParams({ tab: "settings" as const })] },
  component: ImageBuildRoute,
});

function ImageBuildRoute() {
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <ImageBuildPage
      search={search}
      onSearchChange={(s) => void navigate({ search: s, replace: true })}
    />
  );
}
