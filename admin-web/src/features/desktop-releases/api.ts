import { collect } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";

export const desktopReleaseKeys = {
  releases: () => ["platform", "desktop-releases"] as const,
  policy: () => ["platform", "desktop-release-policy"] as const,
};

export const desktopReleasesQuery = () =>
  queryOptions({
    queryKey: desktopReleaseKeys.releases(),
    queryFn: ({ signal }) =>
      collect((page_token) =>
        api.desktopReleases.list({ query: { page_size: 200, page_token }, signal }),
      ),
  });

export const desktopReleasePolicyQuery = () =>
  queryOptions({
    queryKey: desktopReleaseKeys.policy(),
    queryFn: ({ signal }) => api.desktopReleases.getPolicy({ signal }),
  });
