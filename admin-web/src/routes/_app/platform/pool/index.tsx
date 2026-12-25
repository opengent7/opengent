import { createFileRoute } from "@tanstack/react-router";
import { z } from "zod";

import { PoolPage } from "~/features/platform/components/PoolPage";

export const Route = createFileRoute("/_app/platform/pool/")({
  validateSearch: z.object({
    q: z.string().optional().catch(undefined),
    type: z.enum(["docker", "kubernetes", "ssh", "sandbox"]).optional().catch(undefined),
    status: z.enum(["pending", "ready", "not_ready"]).optional().catch(undefined),
    role: z.enum(["builder", "instances"]).optional().catch(undefined),
    grantTarget: z.string().optional().catch(undefined),
  }),
  component: PoolRoute,
});

function PoolRoute() {
  const search = Route.useSearch();
  const navigate = Route.useNavigate();
  return (
    <PoolPage
      search={search}
      onSearchChange={(next) =>
        void navigate({
          search: {
            q: next.q || undefined,
            type: next.type,
            status: next.status,
            role: next.role,
            grantTarget: next.grantTarget,
          },
          replace: true,
        })
      }
    />
  );
}
