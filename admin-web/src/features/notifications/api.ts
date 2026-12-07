import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { meKeys } from "~/features/auth/api";

export const notificationsQuery = () =>
  queryOptions({
    queryKey: meKeys.notifications(),
    queryFn: () => api.me.listMyNotifications({ query: { page_size: 20 } }),
    refetchInterval: 60_000,
    staleTime: 30_000,
  });
