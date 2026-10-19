import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

/** 当前用户相关的 query key（不属于任何租户，AGENTS.md §4.5 的租户前缀规则不适用）。 */
export const meKeys = {
  all: ["me"] as const,
  me: () => [...meKeys.all, "profile"] as const,
  notifications: () => [...meKeys.all, "notifications"] as const,
};

export const meQuery = () =>
  queryOptions({
    queryKey: meKeys.me(),
    queryFn: () => api.me.get(),
    staleTime: 60_000,
  });

export const publicBrandingQuery = () =>
  queryOptions({
    queryKey: ["public", "branding"] as const,
    queryFn: () => api.branding.getPublic(),
    staleTime: 5 * 60_000,
  });

export const signupOptionsQuery = () =>
  queryOptions({
    queryKey: ["public", "signup-options"] as const,
    queryFn: () => api.auth.getSignupOptions(),
  });
