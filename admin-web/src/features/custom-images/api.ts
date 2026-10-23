import type { components } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { tenantKeys } from "~/features/tenants/api";

export type CustomImage = components["schemas"]["CustomImage"];
export type CustomImageSpec = components["schemas"]["CustomImageSpec"];
export type CustomImageRevision = components["schemas"]["CustomImageRevision"];
export type CustomImageBuild = components["schemas"]["CustomImageBuild"];
export type RenderResult = components["schemas"]["RenderCustomImageSpecResult"];
export type SpecViolation = components["schemas"]["CustomImageSpecViolation"];
export type BuildStatus = CustomImageBuild["status"];
export type RuntimeVersion = components["schemas"]["RuntimeVersion"];
export type ScanReport = components["schemas"]["CustomImageScanReport"];
export type Vulnerability = components["schemas"]["CustomImageVulnerability"];
export type ScanPolicy = components["schemas"]["ScanPolicy"];
export type TenantImagePolicy = components["schemas"]["TenantImagePolicy"];
export type TenantImagePolicyView = components["schemas"]["TenantImagePolicyView"];
export type ImageVerification = components["schemas"]["CustomImageVerification"];

export const IMAGE_SCOPES = [
  "tenant",
  "project",
] as const satisfies readonly CustomImage["scope"][];
export const IMAGE_STATUSES = [
  "active",
  "deprecated",
] as const satisfies readonly CustomImage["status"][];

/** 与服务端 domain.BuildInProgress 一致：这些状态的构建可以取消，详情与日志需要持续刷新。 */
const IN_PROGRESS: ReadonlySet<BuildStatus> = new Set([
  "queued",
  "preparing",
  "building",
  "scanning",
  "publishing",
  "verifying",
]);

export function buildInProgress(status: BuildStatus): boolean {
  return IN_PROGRESS.has(status);
}

const BUILD_PAGE_SIZE = 20;
const POLL_MS = 3000;

/**
 * 自定义镜像（plan-custom-images.md 第九节）的 query key：全部以租户开头（AGENTS.md §4.5）。构建详情不在镜像之下，
 * 因为构建页面只知道构建 ID；取消构建后同时失效构建详情与所属镜像的构建列表。
 */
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
  scan: (tenant: string, buildId: string) =>
    [...customImageKeys.build(tenant, buildId), "scan"] as const,
  recentBuilds: (tenant: string, id: string) =>
    [...customImageKeys.builds(tenant, id), "recent"] as const,
  policy: (tenant: string) => [...customImageKeys.all(tenant), "policy"] as const,
};

/** 可见的镜像（接口不分页，按可见范围返回全部；范围与状态筛选在页面完成）。 */
export const customImagesQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: customImageKeys.list(tenant, project),
    queryFn: () => api.customImages.list({ query: project ? { project_id: project } : {} }),
  });

export const customImageQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: customImageKeys.detail(tenant, id),
    queryFn: () => api.customImages.get({ path: { custom_image: id } }),
  });

export const revisionsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: customImageKeys.revisions(tenant, id),
    queryFn: () => api.customImages.listRevisions({ path: { custom_image: id } }),
  });

/** 构建列表（新的在前，游标分页）；当前页有进行中的构建时轮询。 */
export const buildsQuery = (tenant: string, id: string, cursor?: string) =>
  queryOptions({
    queryKey: [...customImageKeys.builds(tenant, id), cursor ?? ""],
    queryFn: () =>
      api.customImages.listBuilds({
        path: { custom_image: id },
        query: { page_size: BUILD_PAGE_SIZE, page_token: cursor },
      }),
    refetchInterval: (q) =>
      q.state.data?.items.some((b) => buildInProgress(b.status)) ? POLL_MS : false,
  });

export const buildQuery = (tenant: string, buildId: string) =>
  queryOptions({
    queryKey: customImageKeys.build(tenant, buildId),
    queryFn: () => api.customImages.getBuild({ path: { build: buildId } }),
    refetchInterval: (q) =>
      q.state.data && buildInProgress(q.state.data.status) ? POLL_MS : false,
  });

/** 校验并渲染规范（不保存）；相同规范的结果不变，因此按规范内容缓存。 */
export const renderQuery = (tenant: string, spec: CustomImageSpec) => {
  const specJSON = JSON.stringify(spec);
  return queryOptions({
    queryKey: customImageKeys.render(tenant, specJSON),
    queryFn: () => api.customImages.renderSpec({ body: { spec } }),
    staleTime: Infinity,
  });
};

/** 可选的 Runtime 版本：只有已发布的版本可以构建（`buildCustomImage` 要求）。 */
export const buildRuntimesQuery = (tenant: string) =>
  queryOptions({
    queryKey: customImageKeys.runtimes(tenant),
    queryFn: async () => (await api.runtimes.list()).items.filter((r) => r.status === "published"),
    staleTime: 60_000,
  });

/**
 * 扫描报告（全部明细，最多 3000 条）：严重级别与层的筛选、排序与分页都在页面完成，因为报告有上限且 summary 与筛选无关。
 * 读取报告写审计，所以不轮询、不在聚焦时刷新；`version`（构建的 updated_at）变化时才重新读取。
 */
export const scanQuery = (tenant: string, buildId: string, version: string) =>
  queryOptions({
    queryKey: [...customImageKeys.scan(tenant, buildId), version],
    queryFn: () => api.customImages.getBuildScan({ path: { build: buildId } }),
    staleTime: Infinity,
  });

const RECENT_BUILDS = 200;

/**
 * 最近的构建（一页 200 条，新的在前），用于"已发布修订在各 Runtime 版本 / 架构上的构建"。接口没有按修订或 Runtime 筛选，
 * 也没有各 Runtime 上的构建状态汇总，所以在页面里从最近的构建中计算。
 */
export const recentBuildsQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: customImageKeys.recentBuilds(tenant, id),
    queryFn: async () =>
      (
        await api.customImages.listBuilds({
          path: { custom_image: id },
          query: { page_size: RECENT_BUILDS },
        })
      ).items,
    refetchInterval: (q) =>
      q.state.data?.some((b) => buildInProgress(b.status)) ? POLL_MS : false,
  });

/** 租户镜像策略（租户管理员可读写，项目管理员可读），含平台下限与叠加后的有效策略。 */
export const imagePolicyQuery = (tenant: string) =>
  queryOptions({
    queryKey: customImageKeys.policy(tenant),
    queryFn: () => api.tenants.getImagePolicy({ path: { tenant } }),
  });
