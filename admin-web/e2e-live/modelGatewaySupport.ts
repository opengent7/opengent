import type { RecoveryAPI } from "./memberRecoverySupport";

/* eslint-disable no-await-in-loop -- Pagination and cleanup steps depend on the preceding response. */

type Policy = Record<string, unknown>;
type Created = { id: string };
export type RouteGroup = { id: string; name: string; status: string; draft_version: number };
type GatewayProvider = { id: string; name: string };
type Paged<T> = { items: T[]; next_page_token?: string };

export async function listAll<T>(api: RecoveryAPI, path: string): Promise<T[]> {
  const items: T[] = [];
  let cursor = "";
  do {
    const page = await api.call<Paged<T>>(
      `${path}?page_size=100${cursor ? `&page_token=${encodeURIComponent(cursor)}` : ""}`,
      "GET",
      undefined,
      "admin",
    );
    items.push(...page.items);
    cursor = page.next_page_token ?? "";
  } while (cursor);
  return items;
}

// removeRouteGroup deactivates a published route group first: deleting a published one is
// rejected (409 INVALID_STATE). Its members and revisions go with it, which releases the
// connection for deletion.
export async function removeRouteGroup(api: RecoveryAPI, group: { id: string; status?: string }) {
  const status =
    group.status ??
    (await api.call<RouteGroup>(`/model-route-groups/${group.id}`, "GET", undefined, "admin"))
      .status;
  if (status === "published")
    await api.call(`/model-route-groups/${group.id}`, "PATCH", { status: "disabled" }, "admin");
  await api.call(`/model-route-groups/${group.id}`, "DELETE", undefined, "admin");
}

// sweepLeftovers removes route groups and connections whose names start with prefix, left by an
// interrupted run. A leftover published route group would otherwise stay in the model list of
// every later instance once instance_model_gateway is on (and could become its default model).
export async function sweepLeftovers(api: RecoveryAPI, prefix: string, errors: string[]) {
  const attempt = async (what: string, run: () => Promise<unknown>) => {
    try {
      await run();
    } catch (error) {
      errors.push(`${what}: ${error instanceof Error ? error.message : String(error)}`);
    }
  };
  for (const group of await listAll<RouteGroup>(api, "/model-route-groups"))
    if (group.name.startsWith(prefix))
      await attempt(`remove route group ${group.id}`, () => removeRouteGroup(api, group));
  for (const conn of await listAll<GatewayProvider>(api, "/model-gateway/providers"))
    if (conn.name.startsWith(prefix))
      await attempt(`remove connection ${conn.id}`, () =>
        api.call(`/model-gateway/providers/${conn.id}`, "DELETE", undefined, "admin"),
      );
}

/** Turns the tenant policy instance_model_gateway on or off, keeping the rest of the policy. */
export async function setInstanceModelGateway(api: RecoveryAPI, tenant: string, on: boolean) {
  const current = await api.call<{ security_policy: Policy }>(
    `/tenants/${tenant}`,
    "GET",
    undefined,
    "admin",
  );
  await api.call(
    `/tenants/${tenant}/security-policy`,
    "PUT",
    { ...current.security_policy, instance_model_gateway: on },
    "admin",
  );
}

/**
 * Creates an own ("opengent" plugin) connection to the provider's upstream with an API-key account
 * and a catalog entry for backendModel; returns the connection ID.
 */
export async function createConnection(
  api: RecoveryAPI,
  input: {
    name: string;
    upstreamProvider: string;
    baseURL: string;
    apiKey: string;
    projectID: string;
    backendModel: string;
    protocol: string;
  },
): Promise<string> {
  const id = (
    await api.call<Created>(
      "/model-gateway/providers",
      "POST",
      {
        plugin_key: "opengent",
        name: input.name,
        upstream_provider: input.upstreamProvider,
        // The provider's own base URL as configured for /p/ (an OpenAI-compatible one ends in /v1).
        upstream_base_url: input.baseURL,
        allowed_project_ids: [input.projectID],
      },
      "admin",
    )
  ).id;
  await api.call(
    `/model-gateway/providers/${id}/accounts`,
    "POST",
    { account_label: "e2e", auth_kind: "api_key", api_key: input.apiKey },
    "admin",
  );
  await api.call(
    `/model-gateway/providers/${id}/models`,
    "POST",
    {
      backend_model: input.backendModel,
      model_slug: input.backendModel,
      protocols: [input.protocol],
    },
    "admin",
  );
  return id;
}

/** Creates and publishes a route group named slug (also its model_slug) with a single member. */
export async function publishRouteGroup(
  api: RecoveryAPI,
  input: {
    slug: string;
    projectID: string;
    connectionID: string;
    backendModel: string;
    protocol: string;
    onCreated?: (id: string) => void;
  },
): Promise<string> {
  const group = await api.call<RouteGroup>(
    "/model-route-groups",
    "POST",
    {
      name: input.slug,
      model_slug: input.slug,
      allowed_project_ids: [input.projectID],
      members: [
        {
          provider_id: input.connectionID,
          backend_model: input.backendModel,
          protocol: input.protocol,
        },
      ],
    },
    "admin",
  );
  input.onCreated?.(group.id);
  await api.call(
    `/model-route-groups/${group.id}:publish`,
    "POST",
    { expected_version: group.draft_version },
    "admin",
  );
  return group.id;
}
