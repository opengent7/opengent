import type { components } from "@opengent/sdk";
import { keepPreviousData, queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";

export type CustomImage = components["schemas"]["CustomImage"];
export type CustomImageSpec = components["schemas"]["CustomImageSpec"];
export type CustomImageRevision = components["schemas"]["CustomImageRevision"];
export type CustomImageBuild = components["schemas"]["CustomImageBuild"];
export type SpecViolation = components["schemas"]["CustomImageSpecViolation"];
export type BuildStatus = CustomImageBuild["status"];
export type RuntimeVersion = components["schemas"]["RuntimeVersion"];
export type ScanReport = components["schemas"]["CustomImageScanReport"];
export type Vulnerability = components["schemas"]["CustomImageVulnerability"];
export type ScanPolicy = components["schemas"]["ScanPolicy"];
export type TenantImagePolicy = components["schemas"]["TenantImagePolicy"];
export type TenantImagePolicyView = components["schemas"]["TenantImagePolicyView"];
export type ImageVerification = components["schemas"]["CustomImageVerification"];
export type ProjectImageList = components["schemas"]["ProjectImageList"];
export type ProjectImage = components["schemas"]["ProjectImage"];
export type Instance = components["schemas"]["Instance"];

export const IMAGE_SCOPES = [
  "tenant",
  "project",
] as const satisfies readonly CustomImage["scope"][];
export const IMAGE_STATUSES = [
  "active",
  "deprecated",
] as const satisfies readonly CustomImage["status"][];

const IN_PROGRESS: ReadonlySet<BuildStatus> = new Set([
  "queued",
  "preparing",
  "building",
  "scanning",
  "publishing",
  "verifying",
]);

const CANCELLABLE: ReadonlySet<BuildStatus> = new Set([
  "queued",
  "preparing",
  "building",
  "scanning",
  "publishing",
]);

export function buildInProgress(status: BuildStatus): boolean {
  return IN_PROGRESS.has(status);
}

export function buildCancellable(status: BuildStatus): boolean {
  return CANCELLABLE.has(status);
}

export const BUILD_PAGE_SIZE = 20;
const POLL_MS = 3000;

export const customImageKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "custom-images"] as const,
  lists: (tenant: string) => [...customImageKeys.all(tenant), "list"] as const,
  list: (tenant: string, project?: string) =>
    [...customImageKeys.lists(tenant), project ?? ""] as const,
  detail: (tenant: string, id: string) => [...customImageKeys.all(tenant), "detail", id] as const,
  revisions: (tenant: string, id: string) =>
    [...customImageKeys.detail(tenant, id), "revisions"] as const,
  builds: (tenant: string, id: string) =>
    [...customImageKeys.detail(tenant, id), "builds"] as const,
  build: (tenant: string, buildId: string) =>
    [...customImageKeys.all(tenant), "build", buildId] as const,
  render: (tenant: string, specJSON: string) =>
    [...customImageKeys.all(tenant), "render", specJSON] as const,
  runtimes: (tenant: string) => [...customImageKeys.all(tenant), "runtimes"] as const,
  allRuntimes: (tenant: string) => [...customImageKeys.all(tenant), "all-runtimes"] as const,
  scan: (tenant: string, buildId: string) =>
    [...customImageKeys.build(tenant, buildId), "scan"] as const,
  recentBuilds: (tenant: string, id: string) =>
    [...customImageKeys.builds(tenant, id), "recent"] as const,
  policy: (tenant: string) => [...customImageKeys.all(tenant), "policy"] as const,
  projectImages: (tenant: string, project: string) =>
    [...customImageKeys.all(tenant), "project-images", project] as const,
  instances: (tenant: string, id: string) =>
    [...customImageKeys.detail(tenant, id), "instances"] as const,
};

export const customImagesQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: customImageKeys.list(tenant, project),
    queryFn: ({ signal }) =>
      api.customImages.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: project ? { project_id: project } : {},
        signal,
      }),
  });

export const customImageQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: customImageKeys.detail(tenant, id),
    queryFn: ({ signal }) =>
      api.customImages.get({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: id },
        signal,
      }),
  });

export const revisionsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: customImageKeys.revisions(tenant, id),
    queryFn: ({ signal }) =>
      api.customImages.listRevisions({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: id },
        signal,
      }),
  });

export const buildsQuery = (tenant: string, id: string, cursor?: string) =>
  queryOptions({
    queryKey: [...customImageKeys.builds(tenant, id), cursor ?? ""],
    queryFn: ({ signal }) =>
      api.customImages.listBuilds({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: id },
        query: { page_size: BUILD_PAGE_SIZE, page_token: cursor },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    refetchInterval: (q) =>
      cursor === undefined && q.state.data?.items.some((b) => buildInProgress(b.status))
        ? POLL_MS
        : false,
  });

export const buildQuery = (tenant: string, buildId: string) =>
  queryOptions({
    queryKey: customImageKeys.build(tenant, buildId),
    queryFn: ({ signal }) =>
      api.customImages.getBuild({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { build: buildId },
        signal,
      }),
    refetchInterval: (q) =>
      q.state.data && buildInProgress(q.state.data.status) ? POLL_MS : false,
  });

export const renderQuery = (tenant: string, spec: CustomImageSpec) => {
  const specJSON = JSON.stringify(spec);
  return queryOptions({
    queryKey: customImageKeys.render(tenant, specJSON),
    queryFn: ({ signal }) =>
      api.customImages.renderSpec({
        headers: { "X-OpenGent-Tenant": tenant },
        body: { spec },
        signal,
      }),
    staleTime: Infinity,
  });
};

export const buildRuntimesQuery = (tenant: string) =>
  queryOptions({
    queryKey: customImageKeys.runtimes(tenant),
    queryFn: async ({ signal }) =>
      (await api.runtimes.list({ signal })).items.filter((r) => r.status === "published"),
    staleTime: 60_000,
  });

export const allRuntimesQuery = (tenant: string) =>
  queryOptions({
    queryKey: customImageKeys.allRuntimes(tenant),
    queryFn: async ({ signal }) => (await api.runtimes.list({ signal })).items,
    staleTime: 60_000,
  });

export const scanQuery = (tenant: string, buildId: string, version: string) =>
  queryOptions({
    queryKey: [...customImageKeys.scan(tenant, buildId), version],
    queryFn: ({ signal }) =>
      api.customImages.getBuildScan({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { build: buildId },
        signal,
      }),
    staleTime: Infinity,
  });

const RECENT_BUILDS = 200;

export const recentBuildsPageQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: customImageKeys.recentBuilds(tenant, id),
    queryFn: ({ signal }) =>
      api.customImages.listBuilds({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: id },
        query: { page_size: RECENT_BUILDS },
        signal,
      }),
    refetchInterval: (q) =>
      q.state.data?.items.some((b) => buildInProgress(b.status)) ? POLL_MS : false,
  });

export const recentBuildsQuery = (tenant: string, id: string) =>
  queryOptions({
    ...recentBuildsPageQuery(tenant, id),
    select: (data) => data.items,
  });

export const imagePolicyQuery = (tenant: string) =>
  queryOptions({
    queryKey: customImageKeys.policy(tenant),
    queryFn: ({ signal }) => api.tenants.getImagePolicy({ path: { tenant }, signal }),
  });

export const projectImagesQuery = (tenant: string, project: string) =>
  queryOptions({
    queryKey: customImageKeys.projectImages(tenant, project),
    queryFn: ({ signal }) =>
      api.projects.listImages({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { project },
        signal,
      }),
  });

export const IMAGE_INSTANCES_PAGE = 50;

export const imageInstancesQuery = (tenant: string, id: string, cursor?: string) =>
  queryOptions({
    queryKey: [...customImageKeys.instances(tenant, id), cursor ?? ""],
    queryFn: ({ signal }) =>
      api.instances.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: {
          scope: "tenant",
          custom_image_id: id,
          page_size: IMAGE_INSTANCES_PAGE,
          page_token: cursor,
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
  });

export function usesImage(inst: Instance, id: string): boolean {
  return inst.custom_image_id === id || pendingImageId(inst) === id;
}

export function pendingImageId(inst: Instance): string | null | undefined {
  if (!inst.pending_image) return undefined;
  return inst.pending_image.custom_image_id ?? null;
}
