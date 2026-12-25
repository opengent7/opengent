import { queryOptions } from "@tanstack/react-query";
import { api } from "~/api/client";

export const runtimeCatalogKey = ["catalog", "runtimes"] as const;

export const runtimeCatalogQuery = () =>
  queryOptions({
    queryKey: runtimeCatalogKey,
    queryFn: ({ signal }) => api.runtimes.list({ signal }),
    staleTime: 60_000,
  });
