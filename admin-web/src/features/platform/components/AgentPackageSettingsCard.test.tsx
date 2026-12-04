import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { AgentPackageSettingsForm } from "~/features/platform/components/AgentPackageSettingsCard";
import { i18n } from "~/i18n";

type Settings = components["schemas"]["AgentPackageSettings"];

afterEach(() => vi.restoreAllMocks());

function renderForm(settings: Settings) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <AgentPackageSettingsForm settings={settings} />
    </QueryClientProvider>,
  );
}

it("warns when packages are selected but object storage is not configured", () => {
  renderForm({
    cli_source: "package",
    auto_fetch_on_publish: false,
    effective: false,
    ineffective_reason: "object_storage_not_configured",
  });
  expect(screen.getByTestId("agent-packages-ineffective")).toHaveTextContent(
    i18n.t("platform:agentPackages.ineffective.object_storage_not_configured"),
  );
});

const DEFAULTS = {
  allow_tenant_override: false,
  start_wait: "bounded",
  start_wait_seconds: 180,
  compatible_fallback: false,
  gc_unreferenced_objects: false,
  fetch_verified_only: false,
  fail_on_noncompliant_image: false,
} as const;

it("shows no warning when the setting is effective and keeps the switches at their defaults", async () => {
  const update = vi.spyOn(api.platform, "updateAgentPackageSettings").mockResolvedValue({
    cli_source: "image",
    auto_fetch_on_publish: true,
    effective: true,
  } as Settings);
  const user = userEvent.setup();
  // 旧服务端的响应没有新开关：默认在 image 模式下折叠高级制品策略，展开后按默认值显示与保存。
  renderForm({ cli_source: "image", auto_fetch_on_publish: false, effective: true });
  expect(screen.queryByTestId("agent-packages-ineffective")).toBeNull();
  expect(screen.queryAllByRole("switch")).toHaveLength(0);
  await user.click(
    screen.getByRole("button", { name: i18n.t("platform:agentPackages.advancedToggle") }),
  );
  for (const sw of screen.getAllByRole("switch")) expect(sw).not.toBeChecked();
  await user.click(
    screen.getByRole("switch", { name: i18n.t("platform:agentPackages.switches.autoFetch.label") }),
  );
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      body: { cli_source: "image", auto_fetch_on_publish: true, ...DEFAULTS },
    }),
  );
});

it("turns on the switches for items 243, 250–252 and 262 and changes the start wait", async () => {
  const update = vi
    .spyOn(api.platform, "updateAgentPackageSettings")
    .mockResolvedValue({ cli_source: "package", auto_fetch_on_publish: false } as Settings);
  const user = userEvent.setup();
  renderForm({ cli_source: "package", auto_fetch_on_publish: false, effective: true, ...DEFAULTS });
  for (const key of [
    "fetchVerifiedOnly",
    "allowTenantOverride",
    "compatibleFallback",
    "failOnNoncompliantImage",
    "gcUnreferencedObjects",
  ] as const) {
    await user.click(
      screen.getByRole("switch", { name: i18n.t(`platform:agentPackages.switches.${key}.label`) }),
    );
  }
  const seconds = screen.getByRole("spinbutton", {
    name: i18n.t("platform:agentPackages.startWait.seconds"),
  });
  await user.clear(seconds);
  await user.type(seconds, "5");
  expect(
    screen.getByText(
      i18n.t("platform:agentPackages.startWait.invalidSeconds", { min: 10, max: 1800 }),
    ),
  ).toBeInTheDocument();
  const save = screen.getByRole("button", { name: i18n.t("common:actions.save") });
  expect(save).toBeDisabled();
  await user.type(seconds, "0");
  await user.click(save);
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      body: {
        cli_source: "package",
        auto_fetch_on_publish: false,
        allow_tenant_override: true,
        start_wait: "bounded",
        start_wait_seconds: 50,
        compatible_fallback: true,
        gc_unreferenced_objects: true,
        fetch_verified_only: true,
        fail_on_noncompliant_image: true,
      },
    }),
  );
});
