import { createFileRoute } from "@tanstack/react-router";

import { PlatformUsersPage } from "~/features/platform/components/PlatformUsersPage";
import { defineSearchSchema, parseEnum, parseOptionalString } from "~/lib/searchParams";

const USER_STATUSES = ["active", "disabled"] as const;
const USER_ROLES = ["super_admin", "user"] as const;

export const Route = createFileRoute("/_app/platform/users")({
  validateSearch: defineSearchSchema((raw) => ({
    q: parseOptionalString(raw.q),
    status: parseEnum(USER_STATUSES, raw.status),
    role: parseEnum(USER_ROLES, raw.role),
    cursor: parseOptionalString(raw.cursor),
  })),
  component: () => <PlatformUsersPage search={Route.useSearch()} />,
});
