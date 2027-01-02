import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { TenantAccess } from "~/features/access/permissions";
import { AgentsPage } from "~/features/agents/components/AgentsPage";
import { Route as AgentsRoute } from "~/routes/_app/t/$tenantSlug/agents";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-router")>()),
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
}));
const ADMIN: TenantAccess = {
  tenant: { id: "ten_1", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: () => ADMIN }));

type Agent = components["schemas"]["AgentDefinition"];
type TenantAgent = components["schemas"]["TenantAgent"];
type TenantProvider = components["schemas"]["TenantProvider"];
type Version = components["schemas"]["AgentVersion"];

const CLAUDE: Agent = {
  id: "agt_claude_code",
  key: "claude-code",
  kind: "builtin",
  display_name: "Claude Code",
  t3_provider: "claude",
  executable: "claude",
  env_requirements: [],
  auth_methods: ["api_key"],
  enabled_by_default: true,
};

const QWEN: Agent = {
  id: "agt_qwen_code",
  key: "qwen-code",
  kind: "acp",
  acp: {
    registry_id: "qwen-code",
    npm_package: "@qwen-code/qwen-code",
    args: ["--acp"],
    auth_method_id: "openai",
    model_provider_type: "openai",
    wrapper: "qwen",
  },
  display_name: "Qwen Code",
  t3_provider: "acpRegistry",
  executable: "qwen",
  env_requirements: [],
  auth_methods: ["api_key"],
  enabled_by_default: false,
};

const QWEN_VERSION: Version = {
  id: "agv_1",
  agent_key: "qwen-code",
  version: "0.5.0",
  status: "published",
  channel: "stable",
  packages: { npm: "@qwen-code/qwen-code@0.5.0", integrity: `sha512-${"A".repeat(86)}==` },
  compatible_runtime: "",
  blocked_reason: "",
  created_at: "2026-10-20T08:00:00Z",
};

const DEFAULT_PROVIDERS: TenantProvider[] = [
  {
    driver: "claudeAgent",
    agent_key: "claude-code",
    display_name: "Claude Code",
    category: "gateway",
    preinstalled_by_default: true,
    default_enabled: true,
    enabled: true,
    configured: false,
    supported_protocols: ["anthropic"],
    default_protocol: "anthropic",
    effective_protocol: "anthropic",
    available_protocols: ["anthropic"],
    provider_available: true,
    supports_personal_login: true,
    personal_login_allowed: false,
    lock_fields: [],
  },
  {
    driver: "codex",
    agent_key: "codex",
    display_name: "Codex",
    category: "gateway",
    preinstalled_by_default: true,
    default_enabled: true,
    enabled: true,
    configured: false,
    supported_protocols: ["responses"],
    default_protocol: "responses",
    effective_protocol: "responses",
    available_protocols: ["responses"],
    provider_available: true,
    supports_personal_login: true,
    personal_login_allowed: false,
    lock_fields: [],
  },
  {
    driver: "acpRegistry",
    acp_key: "qwen-code",
    agent_key: "qwen-code",
    display_name: "Qwen Code",
    category: "acp",
    preinstalled_by_default: false,
    default_enabled: false,
    enabled: false,
    configured: false,
    supported_protocols: ["chat"],
    default_protocol: "chat",
    effective_protocol: "chat",
    available_protocols: ["chat"],
    provider_available: true,
    supports_personal_login: false,
    personal_login_allowed: false,
    lock_fields: [],
  },
];

function mockApi(qwen: Partial<TenantAgent>, providers: TenantProvider[] = DEFAULT_PROVIDERS) {
  vi.spyOn(api.providers, "listTenant").mockResolvedValue({
    items: providers,
    platform_personal_login_enabled: false,
    platform_allowed_personal_login_drivers: [],
  });
  vi.spyOn(api.providers, "listRequests").mockResolvedValue({ items: [] });
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "ten_1",
    name: "Acme",
    slug: "acme",
    plan_id: "pln_default",
    status: "active",
    default_locale: "zh-CN",
    default_timezone: "UTC",
    security_policy: {
      min_sandbox_level: "standard",
      allow_member_capabilities: true,
      allow_personal_provider_login: false,
      personal_login_drivers: [],
      allow_member_provider_requests: true,
    },
    quota_overrides: {},
    quotas: {},
    branding: {},
    created_at: "2026-10-01T00:00:00Z",
  } as components["schemas"]["Tenant"]);
  vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.agents, "list").mockResolvedValue({ items: [CLAUDE, QWEN] });
  vi.spyOn(api.agents, "listVersions").mockImplementation((async (opts: {
    path: { agent: string };
  }) => ({
    items: opts.path.agent === "qwen-code" ? [QWEN_VERSION] : [],
  })) as unknown as typeof api.agents.listVersions);
  vi.spyOn(api.agents, "listTenant").mockResolvedValue({
    items: [
      {
        agent_key: "claude-code",
        kind: "builtin",
        display_name: "Claude Code",
        enabled: true,
        provider_available: true,
      },
      {
        agent_key: "qwen-code",
        kind: "acp",
        display_name: "Qwen Code",
        enabled: false,
        provider_available: true,
        required_provider_type: "openai",
        effective_version: "0.5.0",
        ...qwen,
      },
    ],
  });
}

function setup(tab?: "policy" | "t3-policy" | "requests") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <AgentsPage tenant="acme" tab={tab} />
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
});

async function openVersions(name: string) {
  const user = userEvent.setup();
  await user.click(
    await screen.findByRole("button", { name: i18n.t("agents:versions.openAria", { name }) }),
  );
  return user;
}

describe("AgentsPage (tenant)", () => {
  it("shows policy, t3-policy, and requests tabs and maps legacy ?tab=versions to policy", async () => {
    mockApi({});
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue({
      organization: "",
      support_url: "",
      max_runtime_mode: "inherit",
      allowed_clients: [],
      allow_webhook_tasks: "inherit",
      allow_preview_tunnel: "inherit",
      allow_worktree_layout_commands: "inherit",
      allow_linked_environments: "inherit",
      managed_settings: {},
      allowed_setting_keys: ["defaultRuntimeMode", "pullRequestMergeMethod"],
      effective_organization: "OpenGent",
      effective_support_url: "",
      effective_max_runtime_mode: "auto",
      effective_clients: ["desktop", "local-browser", "remote"],
      effective_webhook_tasks: false,
      effective_preview_tunnel: true,
      effective_worktree_layout_commands: true,
      effective_linked_environments: false,
      platform_max_runtime_mode_ceiling: "auto",
      platform_allowed_clients: ["desktop", "local-browser", "remote"],
      platform_allow_webhook_tasks: false,
      platform_allow_preview_tunnel: true,
      platform_allow_worktree_layout_commands: true,
      platform_allow_linked_environments: false,
    });
    const user = userEvent.setup();
    setup();
    expect(await screen.findByRole("tab", { name: i18n.t("agents:tabs.policy") })).toBeVisible();
    expect(screen.getByRole("tab", { name: i18n.t("agents:tabs.t3-policy") })).toBeVisible();
    expect(screen.getByRole("tab", { name: i18n.t("agents:tabs.requests") })).toBeVisible();
    expect(screen.getAllByRole("tab")).toHaveLength(3);
    expect(AgentsRoute.options.validateSearch).toBeDefined();
    const parse = AgentsRoute.options.validateSearch as unknown as {
      parse: (v: unknown) => { tab: string };
    };
    expect(parse.parse({ tab: "versions" }).tab).toBe("policy");
    expect(parse.parse({ tab: "t3-policy" }).tab).toBe("t3-policy");
    expect(parse.parse({ tab: "requests" }).tab).toBe("requests");

    await user.click(screen.getByRole("tab", { name: i18n.t("agents:tabs.t3-policy") }));
    expect(await screen.findByTestId("tenant-t3-policy-section")).toBeVisible();
  });

  it("opens a provider's versions drawer without a duplicate ACP enable switch", async () => {
    mockApi({});
    const update = vi.spyOn(api.agents, "updateTenant").mockResolvedValue({
      agent_key: "qwen-code",
      kind: "acp",
      display_name: "Qwen Code",
      enabled: false,
      pinned_version: "0.5.0",
      provider_available: true,
    });
    setup();
    const user = await openVersions("Qwen Code");
    const drawer = await screen.findByTestId("agent-versions-qwen-code");
    expect(within(drawer).getByText("@qwen-code/qwen-code@0.5.0")).toBeVisible();
    expect(within(drawer).queryByRole("switch")).toBeNull();
    expect(
      screen.getAllByRole("switch", {
        name: i18n.t("agents:providers.enableAria", { name: "Qwen Code" }),
        hidden: true,
      }),
    ).toHaveLength(1);

    await user.click(
      within(drawer).getByRole("combobox", { name: i18n.t("agents:tenant.version") }),
    );
    await user.click(await screen.findByRole("option", { name: /0\.5\.0/ }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { agent: "qwen-code" },
        body: { pinned_version: "0.5.0", version_range: "" },
      }),
    );
  });

  it("organizes the policy tab with providers and personal login without the deprecated package policy card", async () => {
    mockApi({});
    const updateProvider = vi.spyOn(api.providers, "updateTenant").mockResolvedValue({
      ...DEFAULT_PROVIDERS[1]!,
      enabled: false,
      configured: true,
    });
    const user = userEvent.setup();
    setup();

    expect(await screen.findByRole("heading", { name: i18n.t("nav:items.agents") })).toBeVisible();
    expect(await screen.findByTestId("tenant-personal-login-card")).toBeVisible();
    expect(screen.queryByTestId("agent-package-policy")).toBeNull();
    expect(screen.queryByTestId("provider-requests-section")).toBeNull();
    const codexSwitch = await screen.findByRole("switch", {
      name: i18n.t("agents:providers.enableAria", { name: "Codex" }),
    });
    expect(codexSwitch).toBeChecked();

    await user.click(codexSwitch);
    await waitFor(() =>
      expect(updateProvider).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "codex" },
        body: { enabled: false },
      }),
    );

    await user.click(screen.getByRole("tab", { name: i18n.t("agents:tabs.requests") }));
    expect(await screen.findByTestId("provider-requests-section")).toBeVisible();
  });

  it("warns when an enabled ACP agent has no model provider of the required type", async () => {
    mockApi({ enabled: true, provider_available: false });
    setup();
    await openVersions("Qwen Code");

    expect(
      await screen.findByText(i18n.t("agents:tenant.hints.noProvider", { provider: "openai" })),
    ).toBeVisible();
  });

  it("lets tenant admins pick the channel for builtin agents", async () => {
    mockApi({});
    const update = vi.spyOn(api.agents, "updateTenant").mockResolvedValue({
      agent_key: "claude-code",
      kind: "builtin",
      display_name: "Claude Code",
      enabled: true,
      provider_available: true,
      channel: "beta",
    });
    setup();
    const user = await openVersions("Claude Code");

    const channel = await screen.findByRole("combobox", { name: i18n.t("agents:tenant.channel") });
    expect(channel).toHaveTextContent(i18n.t("agents:channels.stable"));
    expect(screen.getByText(i18n.t("agents:tenant.builtinHint", { version: "—" }))).toBeVisible();
    await user.click(channel);
    await user.click(await screen.findByRole("option", { name: i18n.t("agents:channels.beta") }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { agent: "claude-code" },
        body: { channel: "beta" },
      }),
    );
  });

  it("warns when the pinned version was blocked", async () => {
    mockApi({ enabled: true, pinned_version: "0.4.0", effective_version: undefined });
    setup();
    await openVersions("Qwen Code");

    expect(
      await screen.findByText(i18n.t("agents:tenant.hints.pinnedBlocked", { version: "0.4.0" })),
    ).toBeVisible();
  });

  it("updates tenant version range, upgrade policy, and batch upgrades existing instances", async () => {
    mockApi({ platform_range: ">=0.5.0", upgrade_policy: "keep", effective_source: "version" });
    const update = vi.spyOn(api.agents, "updateTenant").mockResolvedValue({
      agent_key: "qwen-code",
      kind: "acp",
      display_name: "Qwen Code",
      enabled: false,
      provider_available: true,
      version_range: ">=0.5.0 <1.0.0",
      upgrade_policy: "follow_latest",
    });
    const upgradeAll = vi.spyOn(api.agents, "upgradeTenantInstances").mockResolvedValue({
      agent_key: "qwen-code",
      affected_instances: 3,
    });
    setup();
    const user = await openVersions("Qwen Code");
    const drawer = await screen.findByTestId("agent-versions-qwen-code");

    const rangeInput = within(drawer).getByLabelText(i18n.t("agents:tenant.versionRange"));
    await fillInput(user, rangeInput, ">=0.5.0 <1.0.0");
    await user.click(
      within(drawer).getByRole("button", { name: i18n.t("agents:tenant.saveRange") }),
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { agent: "qwen-code" },
        body: { version_range: ">=0.5.0 <1.0.0" },
      }),
    );

    const policySelect = within(drawer).getByRole("combobox", {
      name: i18n.t("agents:tenant.upgradePolicy"),
    });
    await user.click(policySelect);
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("agents:tenant.upgradePolicies.follow_latest"),
      }),
    );
    await waitFor(() =>
      expect(update).toHaveBeenLastCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { agent: "qwen-code" },
        body: { upgrade_policy: "follow_latest" },
      }),
    );

    await user.click(
      within(drawer).getByRole("button", { name: i18n.t("agents:tenant.upgradeInstances") }),
    );
    const confirm = await within(drawer).findByTestId("upgrade-instances-confirm");
    expect(screen.queryByRole("alertdialog")).toBeNull();
    await user.click(
      within(confirm).getByRole("button", { name: i18n.t("agents:tenant.upgradeInstances") }),
    );
    await waitFor(() =>
      expect(upgradeAll).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { agent: "qwen-code" },
      }),
    );
  });

  it("shows batch upgrade errors inline inside the open sheet without firing a duplicate toast", async () => {
    mockApi({ platform_range: ">=0.5.0", upgrade_policy: "keep", effective_source: "version" });
    vi.spyOn(api.agents, "upgradeTenantInstances").mockRejectedValue(
      new ApiError(500, "INTERNAL", "upgrade failed", {}, "req_upgrade_fail"),
    );
    const addToast = vi.spyOn(toast, "add");
    setup();
    const user = await openVersions("Qwen Code");
    const drawer = await screen.findByTestId("agent-versions-qwen-code");

    await user.click(
      within(drawer).getByRole("button", { name: i18n.t("agents:tenant.upgradeInstances") }),
    );
    const confirm = await within(drawer).findByTestId("upgrade-instances-confirm");
    await user.click(
      within(confirm).getByRole("button", { name: i18n.t("agents:tenant.upgradeInstances") }),
    );

    const alert = await within(confirm).findByRole("alert");
    expect(alert).toHaveTextContent("req_upgrade_fail");
    expect(addToast).not.toHaveBeenCalled();
  });
});
