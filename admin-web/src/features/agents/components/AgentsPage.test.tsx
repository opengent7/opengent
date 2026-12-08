import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { AgentsPage } from "~/features/agents/components/AgentsPage";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
}));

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
  vi.spyOn(api.agents, "getTenantPackagePolicy").mockResolvedValue({
    cli_source: "inherit",
    member_version_choice: false,
    compatible_fallback: "inherit",
    platform_cli_source: "image",
    tenant_override_allowed: false,
    effective_cli_source: "image",
    effective_compatible_fallback: false,
    effective: true,
  });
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

function setup(tab?: "policy" | "requests" | "versions") {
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

describe("AgentsPage (tenant)", () => {
  it("shows the enable switch only for ACP agents and enables one", async () => {
    mockApi({});
    const listProviders = vi.spyOn(api.providers, "listTenant");
    const update = vi.spyOn(api.agents, "updateTenant").mockResolvedValue({
      agent_key: "qwen-code",
      kind: "acp",
      display_name: "Qwen Code",
      enabled: true,
      provider_available: true,
    });
    const user = userEvent.setup();
    setup();
    await waitFor(() => expect(listProviders).toHaveBeenCalled());
    await user.click(screen.getByRole("tab", { name: i18n.t("agents:tabs.versions") }));

    const toggle = await screen.findByRole("switch", { name: i18n.t("agents:tenant.enabled") });
    expect(screen.getAllByRole("switch", { name: i18n.t("agents:tenant.enabled") })).toHaveLength(
      1,
    );
    expect(toggle).not.toBeChecked();
    expect(screen.getByText("@qwen-code/qwen-code@0.5.0")).toBeVisible();

    const callsBefore = listProviders.mock.calls.length;
    await user.click(toggle);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { agent: "qwen-code" },
        body: { enabled: true },
      }),
    );
    await user.click(screen.getByRole("tab", { name: i18n.t("agents:tabs.policy") }));
    await waitFor(() => expect(listProviders.mock.calls.length).toBeGreaterThan(callsBefore));
  });

  it("organizes AgentsPage into policy, requests, and versions tabs", async () => {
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
    expect(screen.queryByTestId("provider-requests-section")).toBeNull();
    const codexSwitch = await screen.findByRole("switch", {
      name: i18n.t("agents:providers.enableAria", { name: "Codex" }),
    });
    expect(codexSwitch).toBeChecked();

    await user.click(codexSwitch);
    await waitFor(() =>
      expect(updateProvider).toHaveBeenCalledWith({
        path: { driver: "codex" },
        body: { enabled: false },
      }),
    );

    await user.click(screen.getByRole("tab", { name: i18n.t("agents:tabs.requests") }));
    expect(await screen.findByTestId("provider-requests-section")).toBeVisible();
  });

  it("warns when an enabled ACP agent has no model provider of the required type", async () => {
    mockApi({ enabled: true, provider_available: false });
    setup("versions");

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
    const user = userEvent.setup();
    setup("versions");

    const channel = await screen.findByRole("combobox", { name: i18n.t("agents:tenant.channel") });
    expect(channel).toHaveTextContent(i18n.t("agents:channels.stable"));
    expect(screen.getByText(i18n.t("agents:tenant.builtinHint", { version: "—" }))).toBeVisible();
    await user.click(channel);
    await user.click(await screen.findByRole("option", { name: i18n.t("agents:channels.beta") }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { agent: "claude-code" },
        body: { channel: "beta" },
      }),
    );
  });

  it("warns when the pinned version was blocked", async () => {
    mockApi({ enabled: true, pinned_version: "0.4.0", effective_version: undefined });
    setup("versions");

    expect(
      await screen.findByText(i18n.t("agents:tenant.hints.pinnedBlocked", { version: "0.4.0" })),
    ).toBeVisible();
  });
});
