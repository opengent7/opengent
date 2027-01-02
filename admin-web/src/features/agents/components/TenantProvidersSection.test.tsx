import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import type { TenantAccess } from "~/features/access/permissions";
import { TenantProvidersSection } from "~/features/agents/components/TenantProvidersSection";
import { i18n } from "~/i18n";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, to }: { children?: ReactNode; to?: string }) => (
    <a href={to ?? "/"}>{children}</a>
  ),
}));
const mocks = vi.hoisted(() => ({ access: vi.fn() }));
vi.mock("~/features/shell/context", () => ({ useCurrentAccess: mocks.access }));

const ADMIN: TenantAccess = {
  tenant: { id: "ten_1", slug: "acme", name: "Acme", status: "active" },
  isSuperAdmin: false,
  tenantRole: "tenant_admin",
  viaPlatform: false,
  managedProjectIds: [],
};
beforeEach(() => mocks.access.mockReturnValue(ADMIN));

type TenantProvider = components["schemas"]["TenantProvider"];
type RouteGroup = components["schemas"]["ModelRouteGroup"];
type DefaultModels = components["schemas"]["ModelGatewayDefaultModels"];

function makeProvider(
  overrides: Partial<TenantProvider> & Pick<TenantProvider, "driver" | "display_name" | "category">,
): TenantProvider {
  return {
    preinstalled_by_default: false,
    default_enabled: false,
    enabled: false,
    configured: false,
    supported_protocols: [],
    available_protocols: [],
    provider_available: false,
    supports_personal_login: false,
    personal_login_allowed: false,
    lock_fields: [],
    ...overrides,
  };
}

const ALL_PROVIDERS: TenantProvider[] = [
  makeProvider({
    driver: "claudeAgent",
    agent_key: "claude-code",
    display_name: "Claude Code",
    category: "gateway",
    preinstalled_by_default: true,
    default_enabled: true,
    enabled: true,
    supported_protocols: ["anthropic"],
    default_protocol: "anthropic",
    effective_protocol: "anthropic",
    available_protocols: ["anthropic"],
    provider_available: true,
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "codex",
    agent_key: "codex",
    display_name: "Codex",
    category: "gateway",
    preinstalled_by_default: true,
    default_enabled: true,
    enabled: true,
    supported_protocols: ["responses"],
    default_protocol: "responses",
    effective_protocol: "responses",
    available_protocols: ["responses"],
    provider_available: true,
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "opencode",
    agent_key: "opencode",
    display_name: "OpenCode",
    category: "gateway",
    preinstalled_by_default: true,
    default_enabled: false,
    enabled: false,
    supported_protocols: ["anthropic", "chat"],
    default_protocol: "anthropic",
    effective_protocol: "anthropic",
    available_protocols: ["anthropic", "chat"],
    provider_available: true,
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "pi",
    agent_key: "pi",
    display_name: "Pi",
    category: "gateway",
    preinstalled_by_default: true,
    default_enabled: false,
    enabled: false,
    supported_protocols: ["anthropic", "chat"],
    default_protocol: "anthropic",
    effective_protocol: "anthropic",
    available_protocols: ["anthropic", "chat"],
    provider_available: true,
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "acpRegistry",
    acp_key: "qwen-code",
    agent_key: "qwen-code",
    display_name: "Qwen Code",
    category: "acp",
    preinstalled_by_default: false,
    default_enabled: false,
    enabled: false,
    supported_protocols: ["chat"],
    default_protocol: "chat",
    effective_protocol: "chat",
    available_protocols: ["chat"],
    provider_available: true,
  }),
  makeProvider({
    driver: "antigravity",
    agent_key: "antigravity",
    display_name: "Antigravity",
    category: "hybrid",
    preinstalled_by_default: true,
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "cursor",
    display_name: "Cursor",
    category: "account_only",
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "kiro",
    display_name: "Kiro",
    category: "account_only",
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "fx",
    display_name: "FX",
    category: "account_only",
    supports_personal_login: true,
  }),
  makeProvider({
    driver: "muse",
    display_name: "Muse",
    category: "account_only",
    supports_personal_login: true,
  }),
];

const ROUTE_GROUPS: RouteGroup[] = [
  {
    id: "mrg_1",
    name: "Claude Sonnet",
    model_slug: "claude-sonnet",
    description: "",
    strategy: "order",
    status: "published",
    draft_version: 1,
    members: [
      {
        provider_id: "mgp_1",
        backend_model: "claude-sonnet-4",
        backend_route_ref: "",
        protocol: "anthropic",
        priority: 0,
        weight: 1,
        enabled: true,
      },
    ],
    allowed_project_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  },
  {
    id: "mrg_2",
    name: "GPT-5",
    model_slug: "gpt-5",
    description: "",
    strategy: "order",
    status: "published",
    draft_version: 1,
    members: [
      {
        provider_id: "mgp_2",
        backend_model: "gpt-5",
        backend_route_ref: "",
        protocol: "responses",
        priority: 0,
        weight: 1,
        enabled: true,
      },
    ],
    allowed_project_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  },
  {
    id: "mrg_disabled_member",
    name: "Disabled Anthropic",
    model_slug: "disabled-anthropic",
    description: "",
    strategy: "order",
    status: "published",
    draft_version: 1,
    members: [
      {
        provider_id: "mgp_1",
        backend_model: "claude-old",
        backend_route_ref: "",
        protocol: "anthropic",
        priority: 0,
        weight: 1,
        enabled: false,
      },
    ],
    allowed_project_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  },
  {
    id: "mrg_3",
    name: "Draft Model",
    model_slug: "draft-only",
    description: "",
    strategy: "order",
    status: "draft",
    draft_version: 1,
    members: [
      {
        provider_id: "mgp_1",
        backend_model: "draft",
        backend_route_ref: "",
        protocol: "anthropic",
        priority: 0,
        weight: 1,
        enabled: true,
      },
    ],
    allowed_project_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  },
];

function mockTenant(defaults?: DefaultModels) {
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
      model_gateway_default_models: defaults ?? {},
    },
    quota_overrides: {},
    quotas: {},
    branding: {},
    created_at: "2026-10-01T00:00:00Z",
  } as components["schemas"]["Tenant"]);
}

function setup(
  providers: TenantProvider[] = ALL_PROVIDERS,
  routeGroups: RouteGroup[] | Error = ROUTE_GROUPS,
  defaultModels?: DefaultModels,
) {
  mockTenant(defaultModels);
  vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: providers });
  if (routeGroups instanceof Error) {
    vi.spyOn(api.modelRouteGroups, "list").mockRejectedValue(routeGroups);
  } else {
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: routeGroups });
  }
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return {
    client,
    ...render(
      <QueryClientProvider client={client}>
        <TenantProvidersSection tenant="acme" />
      </QueryClientProvider>,
    ),
  };
}

afterEach(() => {
  vi.restoreAllMocks();
});

describe("TenantProvidersSection", () => {
  it("renders gateway, ACP, inline single-protocol badges, and compact collapsible non-gateway footnote", async () => {
    const user = userEvent.setup();
    setup();

    expect(await screen.findByTestId("provider-row-claudeAgent")).toBeVisible();
    expect(screen.getByTestId("provider-row-codex")).toBeVisible();
    expect(screen.getByTestId("provider-row-opencode")).toBeVisible();
    expect(screen.getByTestId("provider-row-pi")).toBeVisible();
    expect(screen.getByTestId("provider-row-acpRegistry:qwen-code")).toBeVisible();
    expect(screen.getByText("acpRegistry/qwen-code")).toBeVisible();
    expect(screen.queryByTestId("all-providers-disabled-alert")).toBeNull();

    const claudeRow = screen.getByTestId("provider-row-claudeAgent");
    expect(
      within(claudeRow).getByText(i18n.t("agents:providers.protocols.anthropic")),
    ).toBeVisible();
    expect(within(claudeRow).queryByText(i18n.t("agents:providers.protocol"))).toBeNull();
    expect(
      within(claudeRow).queryByRole("combobox", {
        name: i18n.t("agents:providers.protocolAria", { name: "Claude Code" }),
      }),
    ).toBeNull();

    const footnote = screen.getByTestId("non-gateway-providers-footnote");
    expect(screen.queryByTestId("non-gateway-provider-antigravity")).toBeNull();
    await user.click(
      within(footnote).getByRole("button", {
        name: i18n.t("agents:providers.nonGateway.compactSummary", { count: 5 }),
      }),
    );

    const agyRow = await screen.findByTestId("non-gateway-provider-antigravity");
    expect(within(agyRow).getByText("Antigravity")).toBeVisible();
    expect(within(agyRow).getByText(i18n.t("agents:providers.preinstalled"))).toBeVisible();
    expect(
      within(agyRow).getByText(i18n.t("agents:providers.nonGateway.statusReadOnly")),
    ).toBeVisible();
    expect(within(agyRow).queryByRole("switch")).toBeNull();

    for (const driver of ["cursor", "kiro", "fx", "muse"]) {
      const row = screen.getByTestId(`non-gateway-provider-${driver}`);
      expect(row).toBeVisible();
      expect(within(row).queryByRole("switch")).toBeNull();
    }
  });

  it("allows disabling built-in codex and enabling ACP qwen-code with acp_key", async () => {
    const user = userEvent.setup();
    const update = vi
      .spyOn(api.providers, "updateTenant")
      .mockResolvedValueOnce({ ...ALL_PROVIDERS[1]!, enabled: false, configured: true })
      .mockResolvedValueOnce({ ...ALL_PROVIDERS[4]!, enabled: true, configured: true });
    setup();

    const codexSwitch = await screen.findByRole("switch", {
      name: i18n.t("agents:providers.enableAria", { name: "Codex" }),
    });
    expect(codexSwitch).toBeChecked();
    await user.click(codexSwitch);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "codex" },
        body: { enabled: false },
      }),
    );

    const qwenSwitch = screen.getByRole("switch", {
      name: i18n.t("agents:providers.enableAria", { name: "Qwen Code" }),
    });
    expect(qwenSwitch).not.toBeChecked();
    await user.click(qwenSwitch);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "acpRegistry" },
        body: { acp_key: "qwen-code", enabled: true },
      }),
    );
  });

  it("enables opencode and changes route_protocol_override to chat and back to auto", async () => {
    const user = userEvent.setup();
    const update = vi
      .spyOn(api.providers, "updateTenant")
      .mockResolvedValueOnce({ ...ALL_PROVIDERS[2]!, enabled: true, configured: true })
      .mockResolvedValueOnce({
        ...ALL_PROVIDERS[2]!,
        enabled: true,
        route_protocol_override: "chat",
        effective_protocol: "chat",
        configured: true,
      })
      .mockResolvedValueOnce({
        ...ALL_PROVIDERS[2]!,
        enabled: true,
        route_protocol_override: undefined,
        effective_protocol: "anthropic",
        configured: true,
      });

    mockTenant();
    let currentProviders = ALL_PROVIDERS.map((p) => ({ ...p }));
    vi.spyOn(api.providers, "listTenant").mockImplementation(async () => ({
      items: currentProviders,
    }));
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: ROUTE_GROUPS });

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <TenantProvidersSection tenant="acme" />
      </QueryClientProvider>,
    );

    const openCodeSwitch = await screen.findByRole("switch", {
      name: i18n.t("agents:providers.enableAria", { name: "OpenCode" }),
    });
    currentProviders = currentProviders.map((p) =>
      p.driver === "opencode" ? { ...p, enabled: true } : p,
    );
    await user.click(openCodeSwitch);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "opencode" },
        body: { enabled: true },
      }),
    );

    const protocolSelect = screen.getByRole("combobox", {
      name: i18n.t("agents:providers.protocolAria", { name: "OpenCode" }),
    });
    expect(protocolSelect).toHaveTextContent(
      i18n.t("agents:providers.protocolAuto", { protocol: "anthropic" }),
    );

    currentProviders = currentProviders.map((p) =>
      p.driver === "opencode"
        ? { ...p, route_protocol_override: "chat", effective_protocol: "chat" }
        : p,
    );
    await user.click(protocolSelect);
    await user.click(
      await screen.findByRole("option", { name: i18n.t("agents:providers.protocols.chat") }),
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "opencode" },
        body: { route_protocol_override: "chat" },
      }),
    );

    await waitFor(() =>
      expect(protocolSelect).toHaveTextContent(i18n.t("agents:providers.protocols.chat")),
    );
    await user.click(protocolSelect);
    await user.click(
      await screen.findByRole("option", {
        name: i18n.t("agents:providers.protocolAuto", { protocol: "anthropic" }),
      }),
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "opencode" },
        body: { route_protocol_override: "" },
      }),
    );
  });

  it("filters published route group suggestions strictly by protocol, displays inherited default, and clears inline", async () => {
    const user = userEvent.setup();
    let claudeDefault: string | undefined;
    mockTenant({ claude_code: "claude-tenant-default", codex: "gpt-tenant-default" });
    vi.spyOn(api.providers, "listTenant").mockImplementation(async () => ({
      items: ALL_PROVIDERS.map((p) =>
        p.driver === "claudeAgent" ? { ...p, default_model: claudeDefault } : p,
      ),
    }));
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items: ROUTE_GROUPS });
    const update = vi.spyOn(api.providers, "updateTenant").mockImplementation((async (opts: {
      body: { default_model?: string };
    }) => {
      claudeDefault = opts.body.default_model || undefined;
      return { ...ALL_PROVIDERS[0]!, default_model: claudeDefault };
    }) as unknown as typeof api.providers.updateTenant);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <TenantProvidersSection tenant="acme" />
      </QueryClientProvider>,
    );

    const claudeRow = await screen.findByTestId("provider-row-claudeAgent");
    expect(
      await within(claudeRow).findByText(
        i18n.t("agents:providers.defaultModelPrecedenceWithInherited", {
          model: "claude-tenant-default",
        }),
      ),
    ).toBeVisible();

    const modelSelect = within(claudeRow).getByRole("combobox", {
      name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Claude Code" }),
    });
    await user.click(modelSelect);
    expect(await screen.findByRole("option", { name: "claude-sonnet" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "gpt-5" })).toBeNull();
    expect(screen.queryByRole("option", { name: "disabled-anthropic" })).toBeNull();
    expect(screen.queryByRole("option", { name: "draft-only" })).toBeNull();
    await user.click(await screen.findByRole("option", { name: "claude-sonnet" }));

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "claudeAgent" },
        body: { default_model: "claude-sonnet" },
      }),
    );

    const clearBtn = await screen.findByRole("button", {
      name: i18n.t("agents:providers.clearDefaultModelAria", { name: "Claude Code" }),
    });
    await user.click(clearBtn);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "claudeAgent" },
        body: { default_model: "" },
      }),
    );
  });

  it("commits a manual slug on Enter inside the default model combobox", async () => {
    const user = userEvent.setup();
    setup();
    const update = vi.spyOn(api.providers, "updateTenant").mockResolvedValue(ALL_PROVIDERS[0]!);
    const combo = await screen.findByRole("combobox", {
      name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Claude Code" }),
    });
    await fillInput(user, combo, "my-custom-slug");
    expect(await screen.findByText(i18n.t("agents:providers.defaultModelNoMatch"))).toBeVisible();
    await user.keyboard("{Escape}{Enter}");
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "claudeAgent" },
        body: { default_model: "my-custom-slug" },
      }),
    );
  });

  it("uses a plain text default model input without loading route groups when the viewer cannot manage the gateway", async () => {
    mocks.access.mockReturnValue({ ...ADMIN, tenantRole: "auditor" });
    mockTenant();
    const routeGroupsList = vi.spyOn(api.modelRouteGroups, "list");
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: ALL_PROVIDERS });
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <TenantProvidersSection tenant="acme" />
      </QueryClientProvider>,
    );
    expect(
      await screen.findByRole("textbox", {
        name: i18n.t("agents:providers.defaultModelAria", { name: "Claude Code" }),
      }),
    ).toBeVisible();
    expect(
      screen.queryByRole("combobox", {
        name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Claude Code" }),
      }),
    ).toBeNull();
    expect(routeGroupsList).not.toHaveBeenCalled();
  });

  it("falls back to direct default_model input when route groups are unavailable and commits on blur", async () => {
    const user = userEvent.setup();
    let codexDefault: string | undefined;
    mockTenant();
    vi.spyOn(api.providers, "listTenant").mockImplementation(async () => ({
      items: [
        makeProvider({
          driver: "codex",
          display_name: "Codex",
          category: "gateway",
          enabled: true,
          supported_protocols: ["responses"],
          default_protocol: "responses",
          effective_protocol: "responses",
          available_protocols: ["responses"],
          provider_available: true,
          default_model: codexDefault,
        }),
      ],
    }));
    const routeGroupsList = vi
      .spyOn(api.modelRouteGroups, "list")
      .mockRejectedValue(new Error("forbidden"));
    const update = vi.spyOn(api.providers, "updateTenant").mockImplementation((async (opts: {
      body: { default_model?: string };
    }) => {
      codexDefault = opts.body.default_model || undefined;
      return makeProvider({
        driver: "codex",
        display_name: "Codex",
        category: "gateway",
        enabled: true,
        supported_protocols: ["responses"],
        default_protocol: "responses",
        effective_protocol: "responses",
        available_protocols: ["responses"],
        provider_available: true,
        default_model: codexDefault,
      });
    }) as unknown as typeof api.providers.updateTenant);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <TenantProvidersSection tenant="acme" />
      </QueryClientProvider>,
    );

    const input = await screen.findByRole("combobox", {
      name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Codex" }),
    });
    expect(routeGroupsList).not.toHaveBeenCalled();
    await fillInput(user, input, "gpt-5.4");
    await waitFor(() => expect(routeGroupsList).toHaveBeenCalledTimes(1));
    await user.tab();
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "codex" },
        body: { default_model: "gpt-5.4" },
      }),
    );

    const clearBtn = await screen.findByRole("button", {
      name: i18n.t("agents:providers.clearDefaultModelAria", { name: "Codex" }),
    });
    await user.click(clearBtn);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "codex" },
        body: { default_model: "" },
      }),
    );
  });

  it("shows the unavailable protocol warning when an enabled provider lacks a route group", async () => {
    const providers = [
      makeProvider({
        driver: "codex",
        display_name: "Codex",
        category: "gateway",
        enabled: true,
        supported_protocols: ["responses"],
        default_protocol: "responses",
        effective_protocol: "responses",
        available_protocols: [],
        provider_available: false,
      }),
      makeProvider({
        driver: "opencode",
        display_name: "OpenCode",
        category: "gateway",
        enabled: false,
        supported_protocols: ["anthropic", "chat"],
        default_protocol: "anthropic",
        effective_protocol: "anthropic",
        available_protocols: [],
        provider_available: false,
      }),
    ];
    setup(providers, []);

    const warning = await screen.findByTestId("provider-unavailable-codex");
    expect(warning).toBeVisible();
    expect(warning).toHaveTextContent(
      i18n.t("agents:providers.unavailableWarning", { protocol: "responses" }),
    );
    expect(
      within(warning).getByRole("link", { name: i18n.t("agents:providers.manageRouteGroups") }),
    ).toBeVisible();

    expect(screen.queryByTestId("provider-unavailable-opencode")).toBeNull();
  });

  it("allows toggling non-gateway drivers when personal_login_allowed is true without duplicating egress domains", async () => {
    const user = userEvent.setup();
    const providers = ALL_PROVIDERS.map((p) =>
      p.driver === "antigravity"
        ? {
            ...p,
            personal_login_allowed: true,
            enabled: false,
            personal_login_egress_domains: ["oauth2.googleapis.com", "cloudcode-pa.googleapis.com"],
          }
        : p,
    );
    const update = vi.spyOn(api.providers, "updateTenant").mockResolvedValue({
      ...providers.find((p) => p.driver === "antigravity")!,
      enabled: true,
      configured: true,
    });
    setup(providers);

    const agyRow = await screen.findByTestId("non-gateway-provider-antigravity");
    expect(within(agyRow).getByText(i18n.t("agents:providers.personalLoginAllowed"))).toBeVisible();
    expect(agyRow).not.toHaveTextContent("oauth2.googleapis.com");

    const agySwitch = within(agyRow).getByRole("switch", {
      name: i18n.t("agents:providers.enableAria", { name: "Antigravity" }),
    });
    expect(agySwitch).not.toBeChecked();
    await user.click(agySwitch);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "antigravity" },
        body: { enabled: true },
      }),
    );

    const cursorRow = screen.getByTestId("non-gateway-provider-cursor");
    expect(within(cursorRow).queryByRole("switch")).toBeNull();
    expect(
      within(cursorRow).queryByRole("button", {
        name: i18n.t("agents:versions.openAria", { name: "Cursor" }),
      }),
    ).toBeNull();
    expect(
      within(cursorRow).getByText(i18n.t("agents:providers.nonGateway.statusReadOnly")),
    ).toBeVisible();

    vi.spyOn(api.agents, "list").mockResolvedValue({
      items: [
        {
          id: "agt_antigravity",
          key: "antigravity",
          kind: "builtin",
          display_name: "Antigravity",
          t3_provider: "antigravity",
          executable: "agy",
          upstream_sync_supported: true,
          env_requirements: [],
          auth_methods: ["api_key"],
          enabled_by_default: false,
        },
      ],
    });
    vi.spyOn(api.agents, "listTenant").mockResolvedValue({
      items: [
        {
          agent_key: "antigravity",
          kind: "builtin",
          display_name: "Antigravity",
          enabled: true,
          provider_available: true,
          channel: "stable",
          image_version: "1.5.26",
          effective_version: "1.5.26",
          effective_source: "image",
          upgrade_policy: "keep",
        },
      ],
    });
    const listVersions = vi.spyOn(api.agents, "listVersions").mockResolvedValue({ items: [] });

    await user.click(
      within(agyRow).getByRole("button", {
        name: i18n.t("agents:versions.openAria", { name: "Antigravity" }),
      }),
    );
    expect(await screen.findByTestId("agent-versions-antigravity")).toBeVisible();
    await waitFor(() =>
      expect(listVersions).toHaveBeenCalledWith(
        expect.objectContaining({ path: { agent: "antigravity" } }),
      ),
    );
  });

  it("recovers default model suggestions via refetch on refocus after an initial route-groups error", async () => {
    const user = userEvent.setup();
    mockTenant();
    vi.spyOn(api.providers, "listTenant").mockResolvedValue({ items: [ALL_PROVIDERS[0]!] });
    const listRouteGroups = vi
      .spyOn(api.modelRouteGroups, "list")
      .mockRejectedValueOnce(new Error("transient gateway error"))
      .mockResolvedValueOnce({ items: ROUTE_GROUPS });
    const update = vi.spyOn(api.providers, "updateTenant").mockResolvedValue({
      ...ALL_PROVIDERS[0]!,
      default_model: "claude-sonnet",
    });

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <TenantProvidersSection tenant="acme" />
      </QueryClientProvider>,
    );

    const combo = await screen.findByRole("combobox", {
      name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Claude Code" }),
    });
    expect(listRouteGroups).not.toHaveBeenCalled();

    await user.click(combo);
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(1));

    await user.tab();
    await user.click(
      screen.getByRole("combobox", {
        name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Claude Code" }),
      }),
    );
    await waitFor(() => expect(listRouteGroups).toHaveBeenCalledTimes(2));
    await user.click(await screen.findByRole("option", { name: "claude-sonnet" }));

    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { driver: "claudeAgent" },
        body: { default_model: "claude-sonnet" },
      }),
    );
  });

  it("caps DefaultModelControl autocomplete suggestions to 60 options for large route group lists", async () => {
    const user = userEvent.setup();
    const manyGroups: RouteGroup[] = Array.from({ length: 200 }, (_, i) => ({
      ...ROUTE_GROUPS[0]!,
      id: `mrg_many_${i}`,
      name: `Model ${i}`,
      model_slug: `claude-model-${String(i).padStart(3, "0")}`,
    }));
    setup([ALL_PROVIDERS[0]!], manyGroups);

    const combo = await screen.findByRole("combobox", {
      name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Claude Code" }),
    });
    await user.click(combo);
    const options = await screen.findAllByRole("option");
    expect(options).toHaveLength(60);

    await fillInput(
      user,
      screen.getByRole("combobox", {
        name: i18n.t("agents:providers.defaultModelSelectAria", { name: "Claude Code" }),
      }),
      "claude-model-199",
    );
    expect(await screen.findByRole("option", { name: "claude-model-199" })).toBeVisible();
  });

  it("paginates 200 ACP provider rows at 20 initially and expands cleanly with Show more", async () => {
    const user = userEvent.setup();
    const manyAcp = Array.from({ length: 200 }, (_, i) =>
      makeProvider({
        driver: "acpRegistry",
        acp_key: `acp-${String(i).padStart(3, "0")}`,
        display_name: `ACP Agent ${String(i).padStart(3, "0")}`,
        category: "acp",
        supported_protocols: ["chat"],
        default_protocol: "chat",
        effective_protocol: "chat",
        available_protocols: ["chat"],
        provider_available: true,
      }),
    );
    setup(manyAcp, []);

    expect(await screen.findByTestId("provider-row-acpRegistry:acp-000")).toBeVisible();
    expect(screen.getByTestId("provider-row-acpRegistry:acp-019")).toBeVisible();
    expect(screen.queryByTestId("provider-row-acpRegistry:acp-020")).toBeNull();
    const more = screen.getByTestId("tenant-gateway-providers-more");
    expect(more).toHaveTextContent("20");
    expect(more).toHaveTextContent("200");

    await user.click(within(more).getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(screen.getByTestId("provider-row-acpRegistry:acp-020")).toBeVisible();
    expect(screen.queryByTestId("provider-row-acpRegistry:acp-040")).toBeNull();
  });
});
