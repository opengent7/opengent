import { createFileRoute } from "@tanstack/react-router";

import { PlatformOverviewPage } from "~/features/platform/components/PlatformOverviewPage";

export const Route = createFileRoute("/_app/platform/")({
  component: PlatformOverviewPage,
});
