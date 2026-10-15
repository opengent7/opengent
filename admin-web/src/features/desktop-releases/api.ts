import { collect } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

/** 平台资源不属于租户。 */
export const desktopReleaseKeys = {
  releases: () => ["platform", "desktop-releases"] as const,
  policy: () => ["platform", "desktop-release-policy"] as const,
};

export const desktopReleasesQuery = () =>
  queryOptions({
    queryKey: desktopReleaseKeys.releases(),
    queryFn: () =>
      collect((page_token) => api.desktopReleases.list({ query: { page_size: 200, page_token } })),
  });

export const desktopReleasePolicyQuery = () =>
  queryOptions({
    queryKey: desktopReleaseKeys.policy(),
    queryFn: () => api.desktopReleases.getPolicy(),
  });
