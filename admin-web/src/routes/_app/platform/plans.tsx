import { createFileRoute } from "@tanstack/react-router";

import { plansQuery } from "~/features/platform/api";
import { PlansPage } from "~/features/platform/components/PlansPage";

export const Route = createFileRoute("/_app/platform/plans")({
  loader: ({ context, preload }) => {
    if (preload) return;
    void context.queryClient.prefetchQuery(plansQuery());
  },
  component: PlansPage,
});
