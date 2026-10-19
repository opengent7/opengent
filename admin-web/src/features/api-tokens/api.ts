import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";

/** Personal credentials belong to the signed-in user, independently of the selected tenant. */
export const apiTokenKeys = {
  list: (user: string) => [...meKeys.all, user, "api-tokens"] as const,
};

export const myAPITokensQuery = (user: string) =>
  queryOptions({
    queryKey: apiTokenKeys.list(user),
    queryFn: () => api.me.listMyAPITokens(),
  });
