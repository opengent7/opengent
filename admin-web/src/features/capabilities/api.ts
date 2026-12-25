import { type components, OpenGentApiError } from "@opengent/sdk";
import { queryOptions } from "@tanstack/react-query";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { tenantKeys } from "~/features/tenants/api";

export type CapabilityKind = "skill" | "mcp" | "plugin" | "instruction" | "subagent";
export type MarketplaceCapabilityKind = "skill" | "mcp" | "plugin";

export const capKeys = {
  all: (tenant: string) => [...tenantKeys.all(tenant), "capabilities"] as const,
  kind: (tenant: string, kind: CapabilityKind) => [...capKeys.all(tenant), kind] as const,
  assignmentLists: (tenant: string) => [...capKeys.all(tenant), "assignments"] as const,
  list: (tenant: string, kind: CapabilityKind, project?: string) =>
    [...capKeys.kind(tenant, kind), "list", project ?? ""] as const,
  versions: (tenant: string, kind: "skill" | "plugin", id: string) =>
    [...capKeys.all(tenant), kind, "versions", id] as const,
  egress: (tenant: string, kind: "mcp" | "plugin", id: string) =>
    [...capKeys.all(tenant), kind, "egress", id] as const,
  mcpRequests: (tenant: string, id: string, status?: string, pageToken?: string) =>
    [...capKeys.all(tenant), "mcp", "requests", id, status ?? "", pageToken ?? ""] as const,
  mcpOAuth: (tenant: string, id: string) => [...capKeys.all(tenant), "mcp", "oauth", id] as const,
  assignments: (tenant: string, project?: string) =>
    [...capKeys.assignmentLists(tenant), project ?? ""] as const,
  marketplace: (tenant: string, kind?: MarketplaceCapabilityKind) =>
    [...capKeys.all(tenant), "marketplace", ...(kind ? [kind] : [])] as const,
  marketplacePage: (
    tenant: string,
    params: {
      kind?: MarketplaceCapabilityKind;
      category?: string;
      q?: string;
      projectId?: string;
      pageToken?: string;
      pageSize?: number;
    },
  ) =>
    [
      ...capKeys.marketplace(tenant),
      params.kind ?? "",
      params.category ?? "",
      params.q ?? "",
      params.projectId ?? "",
      params.pageToken ?? "",
      params.pageSize ?? 24,
    ] as const,
};

export const modeKeys = (tenant: string, kind: CapabilityKind, project?: string) => [
  capKeys.list(tenant, kind, project),
  project ? capKeys.assignments(tenant, project) : capKeys.assignmentLists(tenant),
];

const tenantHeaders = (tenant: string) => ({ "X-OpenGent-Tenant": tenant });

export const marketplaceQuery = (
  tenant: string,
  params: {
    kind?: MarketplaceCapabilityKind;
    category?: string;
    q?: string;
    projectId?: string;
    pageToken?: string;
    pageSize?: number;
  },
) =>
  queryOptions({
    queryKey: capKeys.marketplacePage(tenant, params),
    placeholderData: keepPreviousPage(tenantKeys.all(tenant)),
    queryFn: ({ signal }) =>
      api.capabilities.listMarketplace({
        query: {
          kind: params.kind,
          category: params.category || undefined,
          q: params.q || undefined,
          project_id: params.projectId || undefined,
          page_token: params.pageToken || undefined,
          page_size: params.pageSize ?? 24,
        },
        headers: tenantHeaders(tenant),
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const skillsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: capKeys.list(tenant, "skill", project),
    queryFn: ({ signal }) =>
      api.skills.list({ query: { project_id: project }, headers: tenantHeaders(tenant), signal }),
  });

export const mcpQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: capKeys.list(tenant, "mcp", project),
    queryFn: ({ signal }) =>
      api.mcpServers.list({
        query: { project_id: project },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export type McpProxyStatusFilter = "ok" | "denied" | "upstream_error" | "failed" | "aborted";

export const mcpRequestsQuery = (
  tenant: string,
  id: string,
  opts?: { status?: McpProxyStatusFilter; pageToken?: string; pageSize?: number },
) =>
  queryOptions({
    queryKey: capKeys.mcpRequests(tenant, id, opts?.status, opts?.pageToken),
    placeholderData: keepPreviousPage([...capKeys.kind(tenant, "mcp"), "requests", id]),
    queryFn: ({ signal }) =>
      api.mcpServers.listRequests({
        path: { mcp_server: id },
        query: {
          status: opts?.status,
          page_token: opts?.pageToken,
          page_size: opts?.pageSize ?? 50,
        },
        headers: tenantHeaders(tenant),
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
  });

export const pluginsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: capKeys.list(tenant, "plugin", project),
    queryFn: ({ signal }) =>
      api.agentPlugins.list({
        query: { project_id: project },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const instructionsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: capKeys.list(tenant, "instruction", project),
    queryFn: ({ signal }) =>
      api.instructions.list({
        query: { project_id: project },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const subagentsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: capKeys.list(tenant, "subagent", project),
    queryFn: ({ signal }) =>
      api.subagents.list({
        query: { project_id: project },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const mcpOAuthStatusQuery = (tenant: string, id: string) =>
  queryOptions({
    queryKey: capKeys.mcpOAuth(tenant, id),
    queryFn: ({ signal }) =>
      api.mcpServers.getOAuthStatus({
        path: { mcp_server: id },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export const assignmentsQuery = (tenant: string, project?: string) =>
  queryOptions({
    queryKey: capKeys.assignments(tenant, project),
    queryFn: ({ signal }) =>
      api.capabilities.listAssignments({
        query: { project_id: project },
        headers: tenantHeaders(tenant),
        signal,
      }),
  });

export type GitSource = {
  url: string;
  ref?: string;
  commit?: string;
  path?: string;
  plugin?: string;
  skill_id?: string;
  name_override?: string;
  secret_id?: string;
};
export type PackageInput = { kind: "zip"; file: File } | { kind: "git"; source: GitSource };

export type ProbeSkillResponse = components["schemas"]["ProbeSkillSourceResponse"];
export type ProbeSkillCandidate = components["schemas"]["ProbeSkillCandidate"];
export type ImportSkillItemInput = components["schemas"]["ImportSkillItemInput"];
export type ImportSkillsResponse = components["schemas"]["ImportSkillsResponse"];
export type ImportSkillsZipMeta = {
  scope: "tenant" | "project";
  project_id?: string;
  mode?: "default" | "optional";
  applicable_agents?: components["schemas"]["AgentKind"][];
  expected_sha256?: string;
  items?: ImportSkillItemInput[];
};

type RawPostFn = (
  p: string,
  init: Record<string, unknown>,
) => Promise<{ data?: unknown; error?: unknown; response: Response }>;

async function rawPost<T>(
  tenant: string,
  path: string,
  init: Omit<Record<string, unknown>, "headers">,
  extraHeaders?: Record<string, string>,
): Promise<T> {
  const { data, error, response } = await (api.raw.POST as unknown as RawPostFn)(path, {
    ...init,
    headers: { ...tenantHeaders(tenant), ...extraHeaders },
    bodySerializer: (b: unknown) => b,
  });
  if (error !== undefined || !response.ok) {
    throw await OpenGentApiError.fromResponse(response, error);
  }
  return data as T;
}

export async function probeSkillSource(
  input:
    | {
        tenant: string;
        kind: "git";
        scope: "tenant" | "project";
        projectId?: string;
        source: string;
        secretId?: string;
      }
    | {
        tenant: string;
        kind: "zip";
        scope: "tenant" | "project";
        projectId?: string;
        file: File;
      },
): Promise<ProbeSkillResponse> {
  const headers = tenantHeaders(input.tenant);
  if (input.kind === "git") {
    return api.skills.probeSource({
      body: {
        scope: input.scope,
        project_id: input.projectId,
        input: input.source,
        secret_id: input.secretId || undefined,
      },
      headers,
    });
  }
  return rawPost<ProbeSkillResponse>(
    input.tenant,
    "/skills:probe",
    {
      params: {
        query: {
          scope: input.scope,
          project_id: input.projectId || undefined,
        },
      },
      body: input.file,
    },
    { "Content-Type": "application/zip" },
  );
}

export async function batchImportSkills(
  input:
    | {
        tenant: string;
        kind: "git";
        body: components["schemas"]["ImportSkillsRequest"];
      }
    | {
        tenant: string;
        kind: "zip";
        file: File;
        meta: ImportSkillsZipMeta;
      },
): Promise<ImportSkillsResponse> {
  const headers = tenantHeaders(input.tenant);
  if (input.kind === "git") {
    return api.skills.batchImport({ body: input.body, headers });
  }
  const form = new FormData();
  form.append("file", input.file);
  form.append("meta", JSON.stringify(input.meta));
  return rawPost<ImportSkillsResponse>(input.tenant, "/skills:import", {
    body: form,
  });
}

const VERSION_PATHS = {
  skill: "/skills/{skill}/versions",
  plugin: "/agent-plugins/{plugin}/versions",
} as const;

export async function createVersion(
  tenant: string,
  kind: "skill" | "plugin",
  id: string,
  input: PackageInput,
): Promise<unknown> {
  const headers = tenantHeaders(tenant);
  if (input.kind === "git") {
    return kind === "skill"
      ? api.skills.createVersion({ path: { skill: id }, body: input.source, headers })
      : api.agentPlugins.createVersion({ path: { plugin: id }, body: input.source, headers });
  }
  const path = VERSION_PATHS[kind];
  const params = kind === "skill" ? { path: { skill: id } } : { path: { plugin: id } };
  return rawPost<unknown>(
    tenant,
    path,
    {
      params,
      body: input.file,
    },
    { "Content-Type": "application/zip" },
  );
}
