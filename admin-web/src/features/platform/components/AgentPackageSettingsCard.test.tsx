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

it("shows no warning when the setting is effective and sends only the editable fields", async () => {
  const update = vi.spyOn(api.platform, "updateAgentPackageSettings").mockResolvedValue({
    cli_source: "image",
    auto_fetch_on_publish: true,
    effective: true,
  } as Settings);
  const user = userEvent.setup();
  renderForm({ cli_source: "image", auto_fetch_on_publish: false, effective: true });
  expect(screen.queryByTestId("agent-packages-ineffective")).toBeNull();
  await user.click(screen.getByRole("switch"));
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      body: { cli_source: "image", auto_fetch_on_publish: true },
    }),
  );
});
