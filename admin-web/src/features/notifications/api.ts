import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { backoffPollInterval } from "~/api/polling";
import { meKeys } from "~/features/auth/api";

export const notificationsQuery = (unreadOnly = false) =>
  queryOptions({
    queryKey: [...meKeys.notifications(), unreadOnly ? "unread" : "all"] as const,
    queryFn: ({ signal }) =>
      api.me.listMyNotifications({
        query: { page_size: 20, ...(unreadOnly ? { unread_only: true } : {}) },
        signal,
      }),
    refetchInterval: (q) => backoffPollInterval(60_000, q),
    staleTime: 30_000,
  });
