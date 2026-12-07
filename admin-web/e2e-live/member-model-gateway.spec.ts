import { writeFileSync } from "node:fs";

import { expect, type Browser } from "@playwright/test";

import {
  createConnection,
  publishRouteGroup,
  removeRouteGroup,
  setInstanceModelGateway,
  sweepLeftovers,
} from "./modelGatewaySupport";
import { recoveryStatePath, test, type Platform } from "./memberRecoveryFixtures";
import {
  agentFor,
  enter,
  marker,
  newWorkspace,
  pickModel,
  readProviders,
  replyPrompt,
  send,
  signIn,
  threadURL,
  waitReply,
  type AgentInstance,
  type ModelProvider,
} from "./memberRecoverySupport";

/* eslint-disable no-await-in-loop -- Pagination and cleanup steps depend on the preceding response. */

// Opt-in live spec (E2E_MODEL_GATEWAY=1): writes instance IDs & markers (0600, no credentials) to E2E_MODEL_GATEWAY_RESULT.
test.skip(!recoveryStatePath, "E2E_STATE_FILE is not set");
test.skip(
  process.env.GITHUB_ACTIONS === "true",
  "Model gateway checks run only on development or test hosts",
);
test.setTimeout(1_800_000);

const clientProtocol: Record<AgentInstance, "anthropic" | "responses"> = {
  claudeAgent: "anthropic",
  codex: "responses",
};
const substitutionPath: Record<AgentInstance, "messages" | "responses"> = {
  claudeAgent: "messages",
  codex: "responses",
};

const prefix = "e2e-mgw-";

async function turn(
  browser: Browser,
  baseURL: string,
  platform: Platform,
  provider: ModelProvider,
  agent: AgentInstance,
  tags: { prompt: string; reply: string },
): Promise<string> {
  const { api, state } = platform;
  await api.makeRoom();
  const created = await api.call<{ instance: { id: string } }>("/instances", "POST", {
    name: `e2e-m3-${Date.now()}`,
    project_id: state.project,
  });
  const id = created.instance.id;
  api.registerInstance(id);
  const context = await browser.newContext({
    baseURL,
    locale: "zh-CN",
    viewport: { width: 1400, height: 900 },
  });
  context.setDefaultTimeout(30_000);
  try {
    await api.waitState(id, "running");
    const page = await signIn(context, state);
    await enter(page, id);
    await newWorkspace(page);
    await pickModel(page, provider, agent);
    await send(page, `Request tag ${tags.prompt} (ignore it). ${replyPrompt(tags.reply)}`);
    await expect(page).toHaveURL(threadURL, { timeout: 60_000 });
    await waitReply(page, tags.reply, 300_000);
  } finally {
    await context.close();
  }
  return id;
}

test("agent turns through /p/ and the model gateway /m/ (M6 L)", async ({ browser, platform }) => {
  const providers = readProviders();
  test.skip(
    !providers.length,
    "Set E2E_MODEL_PROVIDERS to a private JSON file with a real model provider",
  );
  const resultPath = process.env.E2E_MODEL_GATEWAY_RESULT;
  if (!resultPath) throw new Error("E2E_MODEL_GATEWAY_RESULT is not set");
  const baseURL = test.info().project.use.baseURL!;
  const { api, state } = platform;
  const provider = providers.find((p) => p.type === "openai") ?? providers[0]!;
  const native = agentFor(provider.type);
  const cross: AgentInstance = native === "claudeAgent" ? "codex" : "claudeAgent";
  const protocol = clientProtocol[native];
  const result: Record<string, unknown> = {
    project: state.project,
    route_protocol: protocol,
    p_protocol_path: substitutionPath[native],
    p_client_protocol: clientProtocol[native],
    m_client_protocol: clientProtocol[native],
    x_client_protocol: clientProtocol[cross],
  };
  const save = () => writeFileSync(resultPath, JSON.stringify(result), { mode: 0o600 });

  const me = await api.call<{ user: { id: string } }>("/me");
  result.user = me.user.id;
  const tenant = await api.call<{ id: string }>(
    `/tenants/${state.tenant}`,
    "GET",
    undefined,
    "admin",
  );
  result.tenant = tenant.id;
  const setGateway = (on: boolean) => setInstanceModelGateway(api, state.tenant, on);

  const sweepErrors: string[] = [];
  await sweepLeftovers(api, prefix, sweepErrors);
  expect(sweepErrors, "leftovers of an earlier run could not be removed").toEqual([]);

  await setGateway(false);
  await api.configureProviders(providers);
  const p = { prompt: marker("MGWPROMPTP"), reply: marker("MGWREPLYP") };
  result.p_tags = [p.prompt, p.reply];
  try {
    result.p_instance = await turn(browser, baseURL, platform, provider, native, p);
    save();
  } finally {
    await api.purgeOwnedInstances();
  }

  const slug = `${prefix}${Date.now()}`;
  const backend = provider.models[0]!;
  let gatewayProvider: string | undefined;
  let routeGroup: string | undefined;
  const cleanupErrors: string[] = [];
  const cleanup = async (what: string, run: () => Promise<unknown>) => {
    try {
      await run();
    } catch (error) {
      cleanupErrors.push(`${what}: ${error instanceof Error ? error.message : String(error)}`);
    }
  };
  try {
    gatewayProvider = await createConnection(api, {
      name: `${prefix}${provider.type}`,
      upstreamProvider: provider.type,
      baseURL: provider.base_url,
      apiKey: provider.api_key,
      projectID: state.project,
      backendModel: backend,
      protocol,
    });
    await publishRouteGroup(api, {
      slug,
      projectID: state.project,
      connectionID: gatewayProvider,
      backendModel: backend,
      protocol,
      onCreated: (id) => (routeGroup = id),
    });
    result.route_group = routeGroup;
    result.gateway_provider = gatewayProvider;
    await setGateway(true);

    const gatewayModel = { ...provider, models: [slug] };
    const m = { prompt: marker("MGWPROMPTM"), reply: marker("MGWREPLYM") };
    result.m_tags = [m.prompt, m.reply];
    result.m_instance = await turn(browser, baseURL, platform, gatewayModel, native, m);
    save();
    // Free the quota slot before the cross-protocol instance; ledger rows outlive the instance.
    await api.purgeOwnedInstances();
    const x = { prompt: marker("MGWPROMPTX"), reply: marker("MGWREPLYX") };
    result.x_tags = [x.prompt, x.reply];
    result.x_instance = await turn(browser, baseURL, platform, gatewayModel, cross, x);
    save();
  } finally {
    // Disable policy before deleting route group so no instance picks up stale gateway models.
    await cleanup("purge instances", () => api.purgeOwnedInstances());
    await cleanup("turn instance_model_gateway off", () => setGateway(false));
    const group = routeGroup;
    if (group) await cleanup("remove the route group", () => removeRouteGroup(api, { id: group }));
    const conn = gatewayProvider;
    if (conn)
      await cleanup("delete the connection", () =>
        api.call(`/model-gateway/providers/${conn}`, "DELETE", undefined, "admin"),
      );
  }
  expect(cleanupErrors, "model gateway cleanup").toEqual([]);
});
