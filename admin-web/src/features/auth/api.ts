import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

export const meKeys = {
  all: ["me"] as const,
  me: () => [...meKeys.all, "profile"] as const,
  notifications: () => [...meKeys.all, "notifications"] as const,
  sessions: () => [...meKeys.all, "sessions"] as const,
};

export const meQuery = () =>
  queryOptions({
    queryKey: meKeys.me(),
    queryFn: ({ signal }) => api.me.get({ signal }),
    staleTime: 60_000,
  });

export const mySessionsQuery = () =>
  queryOptions({
    queryKey: meKeys.sessions(),
    queryFn: ({ signal }) => api.me.listMySessions({ signal }),
  });

export const publicBrandingQuery = () =>
  queryOptions({
    queryKey: ["public", "branding"] as const,
    queryFn: ({ signal }) => api.branding.getPublic({ signal }),
    staleTime: 5 * 60_000,
  });

export const signupOptionsQuery = () =>
  queryOptions({
    queryKey: ["public", "signup-options"] as const,
    queryFn: ({ signal }) => api.auth.getSignupOptions({ signal }),
    staleTime: 5 * 60_000,
  });
