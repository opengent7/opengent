import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { PlatformProjectsPage } from "~/features/platform/components/PlatformProjectsPage";

export const Route = createFileRoute("/_app/platform/projects")({
  validateSearch: z.object({
    q: z.string().optional(),
    tenant: z.string().optional(),
    cursor: z.string().optional(),
  }),
  component: () => <PlatformProjectsPage search={Route.useSearch()} />,
});
