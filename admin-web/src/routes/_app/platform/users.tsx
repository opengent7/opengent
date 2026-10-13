import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { PlatformUsersPage } from "~/features/platform/components/PlatformUsersPage";

export const Route = createFileRoute("/_app/platform/users")({
  validateSearch: z.object({ q: z.string().optional(), cursor: z.string().optional() }),
  component: () => <PlatformUsersPage search={Route.useSearch()} />,
});
