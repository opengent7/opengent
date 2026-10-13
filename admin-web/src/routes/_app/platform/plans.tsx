import { createFileRoute } from "@tanstack/react-router";

import { PlansPage } from "~/features/platform/components/PlansPage";

export const Route = createFileRoute("/_app/platform/plans")({
  component: PlansPage,
});
