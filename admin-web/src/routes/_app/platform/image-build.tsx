import { createFileRoute, stripSearchParams } from "@tanstack/react-router";

import { ImageBuildPage } from "~/features/platform/components/ImageBuildPage";
import { BUILD_STATUS_FILTERS } from "~/features/platform/imageBuildFilters";
import { IMAGE_BUILD_TABS } from "~/features/platform/search";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

export const Route = createFileRoute("/_app/platform/image-build")({
  validateSearch: defineSearchSchema((raw) => ({
    tab: parseEnum(IMAGE_BUILD_TABS, raw.tab, "settings"),
    status: parseEnum(BUILD_STATUS_FILTERS, raw.status),
    tenant: parseOptionalString(raw.tenant),
    builder: parseOptionalString(raw.builder),
    cursor: parseOptionalString(raw.cursor),
  })),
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
