import type { components } from "@opengent/sdk";
import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";

export const DESKTOP_RELEASES_PAGE_SIZE = 50;

export const desktopReleaseKeys = {
  releases: () => ["platform", "desktop-releases"] as const,
  releasePage: (channel?: components["schemas"]["DesktopChannel"], cursor?: string) =>
    [...desktopReleaseKeys.releases(), "page", channel ?? "", cursor ?? ""] as const,
  policy: () => ["platform", "desktop-release-policy"] as const,
};

export const desktopReleasesQuery = (
  channel?: components["schemas"]["DesktopChannel"],
  cursor?: string,
) =>
  queryOptions({
    queryKey: desktopReleaseKeys.releasePage(channel, cursor),
    queryFn: ({ signal }) =>
      api.desktopReleases.list({
        query: {
          page_size: DESKTOP_RELEASES_PAGE_SIZE,
          ...(channel ? { channel } : {}),
          ...(cursor ? { page_token: cursor } : {}),
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
  });

export const desktopReleasePolicyQuery = () =>
  queryOptions({
    queryKey: desktopReleaseKeys.policy(),
    queryFn: ({ signal }) => api.desktopReleases.getPolicy({ signal }),
  });
