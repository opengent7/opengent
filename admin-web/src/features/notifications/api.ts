import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";

export const notificationsQuery = (unreadOnly = false) =>
  queryOptions({
    queryKey: [...meKeys.notifications(), unreadOnly ? "unread" : "all"] as const,
    queryFn: () =>
      api.me.listMyNotifications({
        query: { page_size: 20, ...(unreadOnly ? { unread_only: true } : {}) },
      }),
    refetchInterval: 60_000,
    staleTime: 30_000,
  });
