import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider, type QueryKey } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { AgentVersionsSheet } from "~/features/agents/components/AgentVersionsSheet";
import { TenantT3PolicySection } from "~/features/agents/components/TenantT3PolicySection";
import { instanceKeys } from "~/features/instances/api";
import type { PlatformPlugin } from "~/features/model-gateway/api";
import { ImageBuildSettings } from "~/features/platform/components/ImageBuildSettings";
import { PlatformModelGatewayPluginsSection } from "~/features/platform/components/ModelGatewayPluginsPage";
import { ModelGatewaySettingsCard } from "~/features/platform/components/ModelGatewaySettingsCard";
import { PlatformProviderPolicyCard } from "~/features/platform/components/PlatformProviderPolicyCard";
import { PlatformT3PolicyCard } from "~/features/platform/components/PlatformT3PolicyCard";
import {
  PluginDedicatedManagementField,
  PluginTenantDefaultField,
} from "~/features/platform/components/PluginSwitches";
import { SandboxDriverSettingsForm } from "~/features/platform/components/SandboxDriverSettingsCard";
import { tenantKeys } from "~/features/tenants/api";
import { i18n } from "~/i18n";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

afterEach(() => vi.restoreAllMocks());

const TENANT_SECTIONS: readonly QueryKey[] = [
  ["detail"],
  ["projects"],
  ["members", "page", "", ""],
  ["invitations"],
  ["instances", "list", {}],
  ["instances", "detail", "ins_1"],
  ["instances", "detail", "ins_1", "snapshots"],
  ["targets", "sandbox-drivers"],
  ["targets", "nodes", "tgt_1"],
  ["capabilities", "skill", "list", ""],
  ["custom-images", "policy"],
  ["model-gateway", "providers", "all"],
  ["model-virtual-keys"],
  ["quotas"],
  ["tenant-providers"],
  ["tenant-agents"],
  ["t3-policy"],
  ["audit", "list"],
];

function seed180TenantQueries(client: QueryClient): QueryKey[] {
  const keys: QueryKey[] = [];
  for (let t = 0; t < 10; t += 1) {
    const slug = `tenant_${t}`;
    for (const suffix of TENANT_SECTIONS) {
      const key: QueryKey = [...tenantKeys.all(slug), ...suffix];
      client.setQueryData(key, { seeded: true });
      keys.push(key);
    }
  }
  return keys;
}

function invalidatedKeys(client: QueryClient, keys: readonly QueryKey[]): QueryKey[] {
  return keys.filter((k) => client.getQueryState(k)?.isInvalidated === true);
}

function seedInstanceMatrix(client: QueryClient, tenant: string): QueryKey[] {
  const keys: QueryKey[] = [instanceKeys.list(tenant, {})];
  for (let i = 1; i <= 10; i += 1) {
    const id = `ins_${i}`;
    const detail = instanceKeys.detail(tenant, id);
    keys.push(
      detail,
      [...detail, "snapshots"],
      [...detail, "operations"],
      [...detail, "events"],
      [...detail, "capabilities"],
      [...detail, "secret-bindings"],
      [...detail, "agent-versions"],
    );
  }
  for (const key of keys) {
    client.setQueryData(key, { seeded: true });
  }
  return keys;
}

const SAMPLE_PLUGIN: PlatformPlugin = {
  id: "mgp_1",
  plugin_key: "cliproxyapi",
  manifest: {
    plugin_key: "cliproxyapi",
    version: "1.0.0",
    plugin_kind: "external_connector",
    contract_version: "og-model-gateway-plugin-v1",
    sha256: `sha256:${"a".repeat(64)}`,
    connection_mode: "external_service",
    capabilities: ["inference"],
    optional_capabilities: [],
    credential_purposes: ["backend_inference"],
    supported_protocols: ["chat"],
    backend_compatibility_ref: "compatibility/cliproxyapi.json",
    backend_versions: ["v8.0.0"],
    capability_tiers: { "accounts.read": "dedicated" },
  },
  compatibility: {
    source: { upstream: "router-for-me/CLIProxyAPI", license: "MIT" },
    locked_versions: [{ version: "v8.0.0" }],
    verified_capabilities: ["inference"],
    known_issues: [],
    verified_at: "2026-10-22",
  },
  platform_status: "allowed",
  tenant_default_status: "disabled",
  allow_dedicated_management: false,
  tenants_with_connections: 1,
  tenants_using_default: 2,
  dedicated_connections: 0,
  updated_at: "2026-10-24T08:00:00Z",
};

describe("scoped tenantKeys.root invalidations (180 -> targeted subset)", () => {
  it("ModelGatewayPluginsPage invalidates only model-gateway tenant caches (180 -> 10)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGatewayPlugins, "listPlatform").mockResolvedValue({
      items: [SAMPLE_PLUGIN],
    } as never);
    vi.spyOn(api.modelGatewayPlugins, "deny").mockResolvedValue({
      ...SAMPLE_PLUGIN,
      platform_status: "denied",
    } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seed180TenantQueries(client);

    render(
      <QueryClientProvider client={client}>
        <PlatformModelGatewayPluginsSection />
      </QueryClientProvider>,
    );
    const card = await screen.findByTestId("plugin-cliproxyapi");
    await user.click(within(card).getByRole("button", { name: "禁止" }));
    const dialog = await screen.findByRole("alertdialog");
    await fillInput(user, within(dialog).getByRole("textbox"), "cliproxyapi");
    await user.click(within(dialog).getByRole("button", { name: "禁止" }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(10));
    expect(invalidatedKeys(client, keys).every((k) => k[2] === "model-gateway")).toBe(true);
  });

  it("PluginSwitches (default + dedicated) invalidate only model-gateway tenant caches (180 -> 10)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGatewayPlugins, "setTenantDefault").mockResolvedValue({
      ...SAMPLE_PLUGIN,
      tenant_default_status: "enabled",
    } as never);
    vi.spyOn(api.modelGatewayPlugins, "setDedicatedManagement").mockResolvedValue({
      ...SAMPLE_PLUGIN,
      allow_dedicated_management: true,
    } as never);

    const client1 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys1 = seed180TenantQueries(client1);
    const r1 = render(
      <QueryClientProvider client={client1}>
        <PluginTenantDefaultField plugin={SAMPLE_PLUGIN} name="CLIProxyAPI" />
      </QueryClientProvider>,
    );
    await user.click(screen.getByRole("switch", { name: "租户默认" }));
    await user.click(await screen.findByRole("button", { name: "默认启用" }));
    await waitFor(() => expect(invalidatedKeys(client1, keys1)).toHaveLength(10));
    expect(invalidatedKeys(client1, keys1).every((k) => k[2] === "model-gateway")).toBe(true);
    r1.unmount();

    const client2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys2 = seed180TenantQueries(client2);
    render(
      <QueryClientProvider client={client2}>
        <PluginDedicatedManagementField plugin={SAMPLE_PLUGIN} name="CLIProxyAPI" />
      </QueryClientProvider>,
    );
    await user.click(screen.getByRole("switch", { name: "允许专属管理" }));
    await waitFor(() => expect(invalidatedKeys(client2, keys2)).toHaveLength(10));
    expect(invalidatedKeys(client2, keys2).every((k) => k[2] === "model-gateway")).toBe(true);
  });

  it("SandboxDriverSettingsCard invalidates only sandbox-drivers/target summaries, not nodes or unrelated caches (180 -> 10)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.platform, "updateSandboxDriverSettings").mockResolvedValue({
      hidden_drivers: ["daytona"],
    } as components["schemas"]["SandboxDriverSettings"]);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seed180TenantQueries(client);

    render(
      <QueryClientProvider client={client}>
        <SandboxDriverSettingsForm
          settings={{ hidden_drivers: [], registered_drivers: ["e2b", "daytona"] }}
        />
      </QueryClientProvider>,
    );
    await user.click(screen.getByRole("switch", { name: "Daytona" }));
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(10));
    expect(
      invalidatedKeys(client, keys).every((k) => k[2] === "targets" && k[3] === "sandbox-drivers"),
    ).toBe(true);
  });

  it("ModelGatewaySettingsCard invalidates only detail, model-gateway, and model-virtual-keys (180 -> 30)", async () => {
    const user = userEvent.setup();
    const defaults = {
      new_tenant_allow_model_virtual_keys: false,
      personal_tokens_manage_model_keys: false,
      audit_virtual_key_requests: false,
      effort_rounding: "up",
    } as const;
    vi.spyOn(api.platform, "getModelGatewaySettings").mockResolvedValue(defaults);
    vi.spyOn(api.platform, "updateModelGatewaySettings").mockResolvedValue({
      ...defaults,
      new_tenant_allow_model_virtual_keys: true,
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seed180TenantQueries(client);

    render(
      <QueryClientProvider client={client}>
        <ModelGatewaySettingsCard />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("switch", { name: "新租户默认允许模型 API Key" }));
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(30));
    expect(
      invalidatedKeys(client, keys).every((k) =>
        ["detail", "model-gateway", "model-virtual-keys"].includes(String(k[2])),
      ),
    ).toBe(true);
  });

  it("PlatformProviderPolicyCard invalidates only detail, tenant-providers, tenant-agents, and provider-requests (180 -> 30)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.platform, "getProviderPolicy").mockResolvedValue({
      allow_personal_provider_login: false,
      allowed_personal_login_drivers: [],
    });
    vi.spyOn(api.providers, "listDefinitions").mockResolvedValue({
      items: [
        {
          driver: "claudeAgent",
          display_name: "Claude Code",
          category: "gateway",
          agent_key: "claude-code",
          supported_protocols: ["anthropic"],
          default_protocol: "anthropic",
          preinstalled_by_default: true,
          default_enabled: true,
          lock_fields: [],
          supports_personal_login: true,
          personal_login_egress_domains: ["api.anthropic.com"],
        },
      ],
    });
    vi.spyOn(api.platform, "updateProviderPolicy").mockResolvedValue({
      allow_personal_provider_login: true,
      allowed_personal_login_drivers: ["claudeAgent"],
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seed180TenantQueries(client);

    render(
      <QueryClientProvider client={client}>
        <PlatformProviderPolicyCard />
      </QueryClientProvider>,
    );
    await user.click(
      await screen.findByRole("switch", { name: i18n.t("platform:providerPolicy.masterSwitch") }),
    );
    await user.click(
      within(screen.getByTestId("platform-driver-option-claudeAgent")).getByRole("checkbox"),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(30));
    expect(
      invalidatedKeys(client, keys).every((k) =>
        ["detail", "tenant-providers", "tenant-agents", "provider-requests"].includes(String(k[2])),
      ),
    ).toBe(true);
  });

  it("PlatformT3PolicyCard invalidates only tenant t3-policy and exact instance detail summaries (180 -> 20)", async () => {
    const user = userEvent.setup();
    const policy: components["schemas"]["PlatformT3Policy"] = {
      organization: "OpenGent",
      support_url: "",
      max_runtime_mode_ceiling: "full-access",
      allowed_clients: ["desktop", "local-browser", "remote"],
      allow_webhook_tasks: false,
      allow_preview_tunnel: true,
      allow_worktree_layout_commands: true,
      allow_linked_environments: false,
      managed_settings: {},
      allowed_setting_keys: [],
    };
    vi.spyOn(api.platform, "getT3Policy").mockResolvedValue(policy);
    vi.spyOn(api.platform, "updateT3Policy").mockResolvedValue({
      ...policy,
      organization: "OpenGent 2",
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seed180TenantQueries(client);

    render(
      <QueryClientProvider client={client}>
        <PlatformT3PolicyCard />
      </QueryClientProvider>,
    );
    const org = await screen.findByLabelText(i18n.t("platform:t3Policy.organization"));
    await fillInput(user, org, " 2");
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(20));
    expect(
      invalidatedKeys(client, keys).every(
        (k) =>
          k[2] === "t3-policy" || (k[2] === "instances" && k[3] === "detail" && k.length === 5),
      ),
    ).toBe(true);
  });

  it("ImageBuildSettings invalidates only custom-images and detail (180 -> 20)", async () => {
    const user = userEvent.setup();
    const settings: components["schemas"]["ImageBuildSettings"] = {
      max_concurrent_per_tenant: 1,
      build_timeout_minutes: 30,
      total_timeout_minutes: 45,
      cpu_cores: 2,
      memory_gib: 4,
      disk_gib: 20,
      max_added_gib: 4,
      log_mib: 10,
      log_retention_days: 30,
      platforms: ["linux/amd64"],
      allow_scan_waiver: true,
      scan_min_block_severity: "CRITICAL",
      scan_block_unfixed: false,
      verification_min_mode: "first_build_per_revision",
      allow_blocked_runtime_stay: false,
      blocked_runtime_max_grace_hours: 24,
      super_admin_tenant_image_access: "full",
      audit_registry_tokens: false,
      notify_existing_k8s_warnings: false,
      node_image_gc: {
        min_idle_minutes: 60,
        max_idle_hours: 168,
        max_cache_gib: 20,
        rootfs_unreferenced_hours: 24,
      },
    };
    vi.spyOn(api.platform, "getImageBuildSettings").mockResolvedValue(settings);
    vi.spyOn(api.platform, "updateImageBuildSettings").mockResolvedValue({
      ...settings,
      allow_scan_waiver: false,
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seed180TenantQueries(client);

    render(
      <QueryClientProvider client={client}>
        <ImageBuildSettings />
      </QueryClientProvider>,
    );
    await user.click(await screen.findByRole("switch", { name: "允许租户豁免扫描阻断" }));
    await user.click(screen.getByRole("button", { name: "保存" }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(20));
    expect(
      invalidatedKeys(client, keys).every((k) => k[2] === "custom-images" || k[2] === "detail"),
    ).toBe(true);
  });
});

describe("scoped instanceKeys invalidations (71 instance queries -> exact affected subset)", () => {
  it("TenantT3PolicySection invalidates only exact instance detail summaries (71 -> 10)", async () => {
    const user = userEvent.setup();
    const policy: components["schemas"]["TenantT3Policy"] = {
      organization: "",
      support_url: "",
      max_runtime_mode: "inherit",
      allowed_clients: [],
      allow_webhook_tasks: "inherit",
      allow_preview_tunnel: "inherit",
      allow_worktree_layout_commands: "inherit",
      allow_linked_environments: "inherit",
      managed_settings: {},
      allowed_setting_keys: [],
      effective_organization: "OpenGent",
      effective_support_url: "",
      effective_max_runtime_mode: "auto",
      effective_clients: ["local-browser"],
      effective_webhook_tasks: false,
      effective_preview_tunnel: true,
      effective_worktree_layout_commands: true,
      effective_linked_environments: false,
      platform_max_runtime_mode_ceiling: "auto",
      platform_allowed_clients: ["local-browser"],
      platform_allow_webhook_tasks: false,
      platform_allow_preview_tunnel: true,
      platform_allow_worktree_layout_commands: true,
      platform_allow_linked_environments: false,
    };
    vi.spyOn(api.agents, "getTenantT3Policy").mockResolvedValue(policy);
    vi.spyOn(api.agents, "updateTenantT3Policy").mockResolvedValue({
      ...policy,
      organization: "Acme",
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seedInstanceMatrix(client, "acme");

    render(
      <QueryClientProvider client={client}>
        <TenantT3PolicySection tenant="acme" />
      </QueryClientProvider>,
    );
    await user.click(
      await screen.findByRole("button", { name: i18n.t("agents:t3Policy.orgSectionTitle") }),
    );
    const org = await screen.findByLabelText(i18n.t("agents:t3Policy.fields.organization"));
    await fillInput(user, org, "Acme");
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(10));
    expect(invalidatedKeys(client, keys).every((k) => k[3] === "detail" && k.length === 5)).toBe(
      true,
    );
  });

  it("AgentVersionsSheet invalidates only detail + agent-versions on policy update (71 -> 20) and detail + agent-versions + operations + list on upgradeAll (71 -> 31)", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.agents, "list").mockResolvedValue({
      items: [
        {
          id: "agt_1",
          key: "claude-code",
          kind: "builtin",
          display_name: "Claude Code",
          t3_provider: "claudeAgent",
          executable: "claude",
          upstream_sync_supported: true,
          env_requirements: [],
          auth_methods: ["api_key"],
          enabled_by_default: true,
        },
      ],
    });
    vi.spyOn(api.agents, "listTenant").mockResolvedValue({
      items: [
        {
          agent_key: "claude-code",
          kind: "builtin",
          display_name: "Claude Code",
          enabled: true,
          provider_available: true,
          channel: "stable",
          effective_version: "1.0.0",
          effective_source: "image",
          upgrade_policy: "keep",
        },
      ],
    });
    vi.spyOn(api.agents, "listVersions").mockResolvedValue({ items: [] });
    vi.spyOn(api.agents, "updateTenant").mockResolvedValue({} as never);
    vi.spyOn(api.agents, "upgradeTenantInstances").mockResolvedValue({
      affected_instances: 2,
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const keys = seedInstanceMatrix(client, "acme");

    render(
      <QueryClientProvider client={client}>
        <AgentVersionsSheet
          tenant="acme"
          agentKey="claude-code"
          displayName="Claude Code"
          open
          onOpenChange={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const rangeInput = await screen.findByLabelText(i18n.t("agents:tenant.versionRange"));
    await fillInput(user, rangeInput, ">=1.0.0");
    await user.click(screen.getByRole("button", { name: i18n.t("agents:tenant.saveRange") }));

    await waitFor(() => expect(invalidatedKeys(client, keys)).toHaveLength(20));
    expect(
      invalidatedKeys(client, keys).every(
        (k) => k[3] === "detail" && (k.length === 5 || k[5] === "agent-versions"),
      ),
    ).toBe(true);

    const keys2 = seedInstanceMatrix(client, "acme");
    await user.click(
      screen.getByRole("button", { name: i18n.t("agents:tenant.upgradeInstances") }),
    );
    const confirmRegion = await screen.findByTestId("upgrade-instances-confirm");
    await user.click(
      within(confirmRegion).getByRole("button", {
        name: i18n.t("agents:tenant.upgradeInstances"),
      }),
    );

    await waitFor(() => expect(invalidatedKeys(client, keys2)).toHaveLength(31));
    expect(
      invalidatedKeys(client, keys2).every(
        (k) =>
          k[3] === "list" ||
          (k[3] === "detail" &&
            (k.length === 5 || k[5] === "agent-versions" || k[5] === "operations")),
      ),
    ).toBe(true);
  });
});
