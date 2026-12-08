import type { components } from "@opengent/sdk";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { AgentCatalogPage } from "~/features/platform/components/AgentCatalogPage";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

type Agent = components["schemas"]["AgentDefinition"];
type Runtime = components["schemas"]["RuntimeVersion"];

const CLAUDE: Agent = {
  id: "agt_claude",
  key: "claude-code",
  kind: "builtin",
  display_name: "Claude Code",
  t3_provider: "claudeAgent",
  executable: "claude",
  env_requirements: [],
  auth_methods: ["api_key"],
  enabled_by_default: true,
};

const QWEN: Agent = {
  id: "agt_qwen",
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

const DEFAULT_RUNTIME: Runtime = {
  id: "rtv_1",
  version: "v0.1.15",
  image: `registry.example.com/opengent/runtime@sha256:${"a".repeat(64)}`,
  t3_version: "0.1.15",
  runtime_agent_version: "",
  min_client_version: "",
  agent_constraints: {},
  features: ["trusted_issuer"],
  installed_clis: { "claude-code": "2.1.300", codex: "0.162.1" },
  manifest_source: "image_labels",
  status: "published",
  is_default: true,
  blocked_reason: "",
  created_at: "2026-12-08T08:00:00Z",
};

afterEach(() => vi.restoreAllMocks());

function mockCatalog(overrides?: {
  runtimes?: Runtime[];
  cliSource?: "image" | "package";
  claudeVersions?: components["schemas"]["AgentVersion"][];
}) {
  vi.spyOn(api.agents, "list").mockResolvedValue({ items: [CLAUDE, QWEN] });
  vi.spyOn(api.runtimes, "list").mockResolvedValue({
    items: overrides?.runtimes ?? [DEFAULT_RUNTIME],
  });
  vi.spyOn(api.platform, "getAgentPackageSettings").mockResolvedValue({
    cli_source: overrides?.cliSource ?? "image",
    auto_fetch_on_publish: false,
    allow_tenant_override: false,
    start_wait: "bounded",
    start_wait_seconds: 180,
    compatible_fallback: false,
    gc_unreferenced_objects: false,
    fetch_verified_only: false,
    fail_on_noncompliant_image: false,
    effective: true,
  });
  vi.spyOn(api.platform, "getProviderPolicy").mockResolvedValue({
    allow_personal_provider_login: false,
    allowed_personal_login_drivers: [],
  });
  vi.spyOn(api.providers, "listDefinitions").mockResolvedValue({ items: [] });
  vi.spyOn(api.agents, "listVersions").mockImplementation((async (opts: {
    path: { agent: string };
  }) => ({
    items: opts.path.agent === "claude-code" ? (overrides?.claudeVersions ?? []) : [],
  })) as unknown as typeof api.agents.listVersions);
}

describe("AgentCatalogPage", () => {
  it("removes the dead enabled_by_default switch, shows default Runtime preinstalled CLI versions, and collapses legacy tables", async () => {
    mockCatalog();
    const user = userEvent.setup();
    renderWithQueryClient(<AgentCatalogPage />);

    expect(
      await screen.findByText(
        i18n.t("platform:agents.preinstalledFromDefault", {
          runtime: "v0.1.15",
          version: "2.1.300",
        }),
      ),
    ).toBeVisible();
    // Dead enabled_by_default switch and deprecated Channel B switches are absent; only the D-129 master switch is shown.
    expect(await screen.findByTestId("platform-provider-policy-card")).toBeVisible();
    const switches = screen.getAllByRole("switch");
    expect(switches).toHaveLength(1);
    expect(
      screen.getByRole("switch", { name: i18n.t("platform:providerPolicy.masterSwitch") }),
    ).toBeVisible();
    // ACP agent (qwen-code) keeps its Add version button visible; builtin (claude-code) collapses its empty legacy table.
    expect(
      screen.getAllByRole("button", { name: i18n.t("platform:agents.addVersion") }),
    ).toHaveLength(1);
    expect(screen.getByText(i18n.t("platform:agentPackages.deprecatedBadge"))).toBeVisible();

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:agents.legacyVersionsToggle") }),
    );
    expect(
      screen.getAllByRole("button", { name: i18n.t("platform:agents.addVersion") }),
    ).toHaveLength(2);
  });
});
