import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";

export const apiTokenKeys = {
  list: (user: string) => [...meKeys.all, user, "api-tokens"] as const,
};

export const myAPITokensQuery = (user: string) =>
  queryOptions({
    queryKey: apiTokenKeys.list(user),
    queryFn: ({ signal }) => api.me.listMyAPITokens({ signal }),
  });
