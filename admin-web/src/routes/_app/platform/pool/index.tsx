import { createFileRoute } from "@tanstack/react-router";

import { PoolPage } from "~/features/platform/components/PoolPage";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const POOL_TYPES = ["docker", "kubernetes", "ssh", "sandbox"] as const;
const POOL_STATUSES = ["pending", "ready", "not_ready"] as const;
const POOL_ROLES = ["builder", "instances"] as const;

export const Route = createFileRoute("/_app/platform/pool/")({
  validateSearch: defineSearchSchema((raw) => ({
    q: parseOptionalString(raw.q),
    type: parseEnum(POOL_TYPES, raw.type),
    status: parseEnum(POOL_STATUSES, raw.status),
    role: parseEnum(POOL_ROLES, raw.role),
    grantTarget: parseOptionalString(raw.grantTarget),
  })),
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
