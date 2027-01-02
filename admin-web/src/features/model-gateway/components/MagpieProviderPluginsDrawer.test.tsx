import { OpenGentApiError } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import * as access from "~/features/access/useCan";
import { modelGatewayKeys, type ProviderPlugin } from "~/features/model-gateway/api";
import { MagpieProviderPluginsDrawerButton } from "~/features/model-gateway/components/MagpieProviderPluginsDrawer";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: vi.fn(() => true),
}));

afterEach(() => {
  vi.restoreAllMocks();
  vi.mocked(access.useCan).mockReset().mockReturnValue(true);
});

describe("MagpieProviderPluginsDrawerButton", () => {
  it("renders safe https external website links in marketplace and drops unsafe protocols", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockResolvedValue({
      items: [],
      d129_platform_enabled: true,
      d129_tenant_enabled: true,
      d129_effective: true,
    });
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPluginCatalog").mockResolvedValue({
      remote_loaded: false,
      d129_platform_enabled: true,
      d129_tenant_enabled: true,
      d129_effective: true,
      items: [
        {
          spec: "@magpie-community/opencode-copilot-auth",
          package: "@magpie-community/opencode-copilot-auth",
          repo: "magpie-community/opencode-copilot-auth",
          name: "GitHub Copilot",
          provider_id: "github-copilot",
          description: "Copilot plugin",
          website: "https://github.com/features/copilot",
          installed: false,
          allowed: true,
        },
        {
          spec: "@magpie-community/xss",
          package: "@magpie-community/xss",
          repo: "magpie-community/xss",
          name: "Unsafe JS Plugin",
          provider_id: "xss-plugin",
          description: "Bad javascript URL",
          website: "javascript:alert(1)",
          installed: false,
          allowed: false,
        },
        {
          spec: "@magpie-community/http",
          package: "@magpie-community/http",
          repo: "magpie-community/http",
          name: "Plain HTTP Plugin",
          provider_id: "http-plugin",
          description: "Insecure http URL",
          website: "http://example.com/plugin",
          installed: false,
          allowed: false,
        },
      ],
    });

    renderWithQueryClient(<MagpieProviderPluginsDrawerButton tenant="acme" />);

    await user.click(screen.getByRole("button", { name: "Magpie 插件供应商" }));
    await user.click(await screen.findByRole("tab", { name: "社区插件市场" }));

    const copilotLink = await screen.findByRole("link", { name: "打开 GitHub Copilot 官网" });
    expect(copilotLink).toHaveAttribute("href", "https://github.com/features/copilot");
    expect(copilotLink).toHaveAttribute("target", "_blank");
    expect(copilotLink).toHaveAttribute("rel", "noopener noreferrer");

    await waitFor(() => {
      expect(screen.getByText("Unsafe JS Plugin")).toBeVisible();
      expect(screen.getByText("Plain HTTP Plugin")).toBeVisible();
    });
    expect(screen.queryByRole("link", { name: /Unsafe JS Plugin/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Plain HTTP Plugin/ })).not.toBeInTheDocument();
  });

  it("supports approving and revoking Magpie plugin AgentEval approvals inline without nested dialogs", async () => {
    const user = userEvent.setup();
    const basePlugin = {
      id: "mpp_1",
      tenant_id: "tnt_acme",
      spec: "@magpie-community/opencode-copilot-auth@0.2.0",
      package_name: "@magpie-community/opencode-copilot-auth",
      resolved_version: "0.2.0",
      package_digest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      provider_id: "github-copilot",
      display_name: "GitHub Copilot",
      website: "",
      default_npm: "",
      default_api_url: "",
      status: "ready" as const,
      last_error: "",
      auth_methods: [],
      plugin_options_schema: [],
      plugin_options: {},
      discovered_models: [],
      capabilities: {},
      installed_at: "2026-12-10T00:00:00Z",
      updated_at: "2026-12-10T00:00:00Z",
    };
    const approval = {
      id: "pea_01j9example0000000000000001",
      tenant_id: "tnt_acme",
      plugin_id: "mpp_1",
      spec: basePlugin.spec,
      version: "0.2.0",
      integrity_digest: basePlugin.package_digest,
      tos_ack_actor: "usr_1",
      approved_by: "usr_1",
      approved_at: "2026-12-10T01:00:00Z",
      revoked_by: "",
      revoke_reason: "",
    };
    const listSpy = vi
      .spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins")
      .mockResolvedValueOnce({
        items: [basePlugin],
        d129_platform_enabled: true,
        d129_tenant_enabled: true,
        d129_effective: true,
      })
      .mockResolvedValueOnce({
        items: [{ ...basePlugin, active_eval_approval: approval }],
        d129_platform_enabled: true,
        d129_tenant_enabled: true,
        d129_effective: true,
      })
      .mockResolvedValueOnce({
        items: [basePlugin],
        d129_platform_enabled: true,
        d129_tenant_enabled: true,
        d129_effective: true,
      });
    const approveSpy = vi
      .spyOn(api.modelGatewayPlugins, "approveModelGatewayProviderPluginEval")
      .mockResolvedValue(approval);
    const revokeSpy = vi
      .spyOn(api.modelGatewayPlugins, "revokeModelGatewayProviderPluginEval")
      .mockResolvedValue({ revoked_approvals: 1, blocked_trials: 0 });

    renderWithQueryClient(<MagpieProviderPluginsDrawerButton tenant="acme" />);

    await user.click(screen.getByRole("button", { name: "Magpie 插件供应商" }));
    await user.click(await screen.findByRole("button", { name: "批准用于 AgentEval" }));

    expect(screen.queryByRole("alertdialog")).toBeNull();
    const cancelApproveBtn = screen.getByRole("button", { name: "取消" });
    expect(cancelApproveBtn).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(await screen.findByRole("button", { name: "批准用于 AgentEval" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "批准用于 AgentEval" }));
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(await screen.findByRole("button", { name: "批准用于 AgentEval" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "批准用于 AgentEval" }));
    const confirmApprove = screen.getByRole("button", { name: "确认批准" });
    expect(confirmApprove).toBeDisabled();
    await user.click(screen.getByRole("checkbox"));
    expect(confirmApprove).toBeEnabled();
    await user.click(confirmApprove);

    await waitFor(() =>
      expect(approveSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { plugin: "mpp_1" },
        body: { tos_ack: true },
      }),
    );

    expect(await screen.findByText("pea_01j9example0000000000000001")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "撤销 Eval 审批" }));
    expect(screen.getByRole("button", { name: "取消" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(await screen.findByRole("button", { name: "撤销 Eval 审批" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "撤销 Eval 审批" }));
    await user.click(screen.getByRole("button", { name: "取消" }));
    expect(await screen.findByRole("button", { name: "撤销 Eval 审批" })).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "撤销 Eval 审批" }));
    await fillInput(user, screen.getByLabelText("撤销原因（可选）"), "policy change");
    await user.click(screen.getByRole("button", { name: "确认撤销" }));

    await waitFor(() =>
      expect(revokeSpy).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { plugin: "mpp_1" },
        body: { reason: "policy change" },
      }),
    );
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(3));
  });

  it("handles uninstall inline with focus restoration on Escape/Cancel, error isolation, and return to list on success", async () => {
    const makePlugin = (id: string, name: string): ProviderPlugin =>
      ({
        id,
        spec: `@example/${id}@1.0.0`,
        display_name: name,
        provider_id: id,
        status: "ready",
        resolved_version: "1.0.0",
        package_digest: `sha256:${id}`,
        discovered_models: [],
        auth_methods: [],
        plugin_options_schema: [],
        plugin_options: {},
      }) as unknown as ProviderPlugin;

    const pluginA = makePlugin("alpha", "Alpha Plugin");
    const pluginB = makePlugin("beta", "Beta Plugin");
    let items = [pluginA, pluginB];

    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockImplementation(
      async () =>
        ({
          items,
          d129_platform_enabled: true,
          d129_tenant_enabled: true,
          d129_effective: true,
        }) as never,
    );
    const remove = vi
      .spyOn(api.modelGatewayPlugins, "deleteModelGatewayProviderPlugin")
      .mockRejectedValueOnce(
        new OpenGentApiError(500, "INTERNAL", "uninstall boom", {}, "req_uninst_1"),
      )
      .mockImplementationOnce(async () => {
        items = [pluginA];
        return undefined as never;
      });

    const user = userEvent.setup();
    renderWithQueryClient(<MagpieProviderPluginsDrawerButton tenant="acme" open />);

    expect(await screen.findByText("Alpha Plugin")).toBeVisible();
    const uninstallButtons = screen.getAllByRole("button", {
      name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
    });
    await user.click(uninstallButtons[0]!);

    const cancelBtn = await screen.findByRole("button", { name: i18n.t("common:actions.cancel") });
    expect(cancelBtn).toHaveFocus();
    expect(screen.queryByRole("alertdialog")).toBeNull();

    await user.click(
      screen.getByRole("button", {
        name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
      }),
    );
    expect(await screen.findByText(/req_uninst_1/)).toBeVisible();

    await user.keyboard("{Escape}");
    expect(await screen.findByText("Beta Plugin")).toBeVisible();
    const restoredAfterEscape = screen.getAllByRole("button", {
      name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
    })[0]!;
    expect(restoredAfterEscape).toHaveFocus();

    await user.click(restoredAfterEscape);
    await user.click(await screen.findByRole("button", { name: i18n.t("common:actions.cancel") }));
    const restoredAfterCancel = screen.getAllByRole("button", {
      name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
    })[0]!;
    expect(restoredAfterCancel).toHaveFocus();

    const secondPluginUninstall = screen.getAllByRole("button", {
      name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
    })[1]!;
    await user.click(secondPluginUninstall);
    expect(screen.queryByText(/req_uninst_1/)).toBeNull();

    await user.click(
      screen.getByRole("button", {
        name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
      }),
    );
    await waitFor(() => expect(remove).toHaveBeenCalledTimes(2));
    expect(await screen.findByText("Alpha Plugin")).toBeVisible();
    expect(screen.queryByText("Beta Plugin")).toBeNull();
  });

  it("scopes plugin uninstall invalidations and never wipes immutable revision details", async () => {
    const user = userEvent.setup();
    const pluginA = {
      id: "mpp_a",
      spec: "@example/a@1.0.0",
      display_name: "Alpha Plugin",
      provider_id: "alpha",
      status: "ready",
      resolved_version: "1.0.0",
      package_digest: "sha256:a",
      discovered_models: [],
      auth_methods: [],
      plugin_options_schema: [],
      plugin_options: {},
    } as unknown as ProviderPlugin;
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockResolvedValue({
      items: [pluginA],
      d129_platform_enabled: true,
      d129_tenant_enabled: true,
      d129_effective: true,
    } as never);
    vi.spyOn(api.modelGatewayPlugins, "deleteModelGatewayProviderPlugin").mockResolvedValue(
      undefined as never,
    );

    const { queryClient } = renderWithQueryClient(
      <MagpieProviderPluginsDrawerButton tenant="acme" open />,
    );
    queryClient.setQueryData(
      [...modelGatewayKeys.providers("acme"), "all"],
      [
        { id: "mgw_plugin_a", upstream_config: { plugin_id: "mpp_a" } },
        { id: "mgw_other", upstream_config: {} },
      ],
    );
    queryClient.setQueryData(modelGatewayKeys.routeGroup("acme", "mrg_hit"), {
      id: "mrg_hit",
      managed_mode: "manual",
      members: [{ provider_id: "mgw_plugin_a" }],
    });
    queryClient.setQueryData(modelGatewayKeys.routeGroup("acme", "mrg_other"), {
      id: "mrg_other",
      managed_mode: "manual",
      members: [{ provider_id: "mgw_other" }],
    });
    queryClient.setQueryData([...modelGatewayKeys.revisions("acme", "mrg_hit"), "page", ""], {
      items: [],
    });
    queryClient.setQueryData(
      [...modelGatewayKeys.revisions("acme", "mrg_hit"), "detail", "rev_1"],
      { id: "rev_1" },
    );

    await user.click(
      await screen.findByRole("button", {
        name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
      }),
    );
    await user.click(
      await screen.findByRole("button", {
        name: i18n.t("modelGateway:magpiePlugins.installed.uninstall"),
      }),
    );

    await waitFor(() =>
      expect(
        queryClient.getQueryState(modelGatewayKeys.routeGroup("acme", "mrg_hit"))?.isInvalidated,
      ).toBe(true),
    );
    expect(
      queryClient.getQueryState(modelGatewayKeys.routeGroup("acme", "mrg_other"))?.isInvalidated,
    ).toBe(false);
    expect(
      queryClient.getQueryState([...modelGatewayKeys.revisions("acme", "mrg_hit"), "page", ""])
        ?.isInvalidated,
    ).toBe(true);
    expect(
      queryClient.getQueryState([
        ...modelGatewayKeys.revisions("acme", "mrg_hit"),
        "detail",
        "rev_1",
      ])?.isInvalidated,
    ).toBe(false);
  });

  it("paginates 200 installed and catalog plugins at 20 initially and expands with Show more", async () => {
    const user = userEvent.setup();
    const installed = Array.from({ length: 200 }, (_, i) => ({
      id: `mpp_${i}`,
      tenant_id: "tnt_acme",
      spec: `@magpie/plugin-${i}@1.0.0`,
      package_name: `@magpie/plugin-${i}`,
      resolved_version: "1.0.0",
      package_digest: `sha256:${String(i).padStart(64, "0")}`,
      provider_id: `prov-${i}`,
      display_name: `Installed Plugin ${String(i).padStart(3, "0")}`,
      website: "",
      default_npm: "",
      default_api_url: "",
      status: "ready" as const,
      last_error: "",
      auth_methods: [],
      plugin_options_schema: [],
      plugin_options: {},
      discovered_models: [],
      capabilities: {},
      installed_at: "2026-12-10T00:00:00Z",
      updated_at: "2026-12-10T00:00:00Z",
    }));
    const catalog = Array.from({ length: 200 }, (_, i) => ({
      spec: `@magpie/cat-${i}@1.0.0`,
      package: `@magpie/cat-${i}`,
      repo: `magpie/cat-${i}`,
      name: `Catalog Plugin ${String(i).padStart(3, "0")}`,
      provider_id: `cat-${i}`,
      description: `Description ${i}`,
      website: "",
      installed: false,
      allowed: true,
    }));
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPlugins").mockResolvedValue({
      items: installed,
      d129_platform_enabled: true,
      d129_tenant_enabled: true,
      d129_effective: true,
    });
    vi.spyOn(api.modelGatewayPlugins, "listModelGatewayProviderPluginCatalog").mockResolvedValue({
      remote_loaded: true,
      d129_platform_enabled: true,
      d129_tenant_enabled: true,
      d129_effective: true,
      items: catalog,
    });

    renderWithQueryClient(<MagpieProviderPluginsDrawerButton tenant="acme" open />);

    expect(await screen.findByText("Installed Plugin 000")).toBeVisible();
    expect(screen.queryByText("Installed Plugin 020")).toBeNull();
    const installedMore = screen.getByTestId("magpie-installed-more");
    expect(installedMore).toHaveTextContent("20");
    expect(installedMore).toHaveTextContent("200");

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(screen.getByText("Installed Plugin 020")).toBeVisible();
    expect(screen.queryByText("Installed Plugin 040")).toBeNull();

    await user.click(screen.getByRole("tab", { name: "社区插件市场" }));
    expect(await screen.findByText("Catalog Plugin 000")).toBeVisible();
    expect(screen.queryByText("Catalog Plugin 020")).toBeNull();
    const catalogMore = screen.getByTestId("magpie-catalog-more");
    expect(catalogMore).toHaveTextContent("20");
    expect(catalogMore).toHaveTextContent("200");

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(screen.getByText("Catalog Plugin 020")).toBeVisible();
  });
});
