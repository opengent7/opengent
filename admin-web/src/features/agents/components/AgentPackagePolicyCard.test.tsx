import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  AgentPackagePolicyCard,
  AgentPackagePolicyFields,
} from "~/features/agents/components/AgentPackagePolicyCard";
import { i18n } from "~/i18n";

type Policy = components["schemas"]["TenantAgentPackagePolicy"];

const DEFAULT_POLICY: Policy = {
  cli_source: "inherit",
  member_version_choice: false,
  compatible_fallback: "inherit",
  platform_cli_source: "image",
  tenant_override_allowed: false,
  effective_cli_source: "image",
  effective_compatible_fallback: false,
  effective: true,
};

afterEach(() => vi.restoreAllMocks());

function renderFields(policy: Policy) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <AgentPackagePolicyFields tenant="acme" policy={policy} />
    </QueryClientProvider>,
  );
}

it("shows the defaults and explains that only the platform setting applies", async () => {
  const user = userEvent.setup();
  renderFields(DEFAULT_POLICY);
  expect(
    screen.getByRole("switch", { name: i18n.t("agents:policy.memberChoice.label") }),
  ).not.toBeChecked();
  const cliSourceField = screen
    .getByRole("combobox", { name: i18n.t("agents:policy.cliSource.label") })
    .closest('[data-slot="field"]') as HTMLElement;
  await user.click(
    within(cliSourceField).getByRole("button", { name: i18n.t("common:actions.helpTip") }),
  );
  expect(
    await screen.findByText(i18n.t("agents:policy.cliSource.notAllowed"), { exact: false }),
  ).toBeInTheDocument();
  expect(screen.queryByTestId("agent-package-policy-ineffective")).toBeNull();
});

it("lets the tenant admin allow members to choose versions", async () => {
  const update = vi
    .spyOn(api.agents, "updateTenantPackagePolicy")
    .mockResolvedValue({ ...DEFAULT_POLICY, member_version_choice: true });
  const user = userEvent.setup();
  renderFields(DEFAULT_POLICY);
  await user.click(
    screen.getByRole("switch", { name: i18n.t("agents:policy.memberChoice.label") }),
  );
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({ body: { member_version_choice: true } }),
  );
});

it("warns when packages are in use but object storage is missing", async () => {
  const user = userEvent.setup();
  renderFields({
    ...DEFAULT_POLICY,
    cli_source: "package",
    tenant_override_allowed: true,
    effective_cli_source: "package",
    effective: false,
  });
  expect(screen.getByTestId("agent-package-policy-ineffective")).toHaveTextContent(
    i18n.t("agents:policy.ineffective"),
  );
  const cliSourceField = screen
    .getByRole("combobox", { name: i18n.t("agents:policy.cliSource.label") })
    .closest('[data-slot="field"]') as HTMLElement;
  await user.click(
    within(cliSourceField).getByRole("button", { name: i18n.t("common:actions.helpTip") }),
  );
  expect(
    await screen.findByText(i18n.t("agents:policy.cliSource.help"), { exact: false }),
  ).toBeInTheDocument();
});

function renderCard() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <AgentPackagePolicyCard tenant="acme" />
    </QueryClientProvider>,
  );
}

it("collapses AgentPackagePolicyCard by default in image mode and expands on demand", async () => {
  vi.spyOn(api.agents, "getTenantPackagePolicy").mockResolvedValue(DEFAULT_POLICY);
  const user = userEvent.setup();
  renderCard();

  expect(await screen.findByText(i18n.t("agents:policy.deprecatedBadge"))).toBeVisible();
  const expand = await screen.findByRole("button", { name: i18n.t("agents:policy.title") });
  await waitFor(() => expect(expand).toHaveAttribute("aria-expanded", "false"));
  expect(screen.queryByRole("switch")).toBeNull();
  await user.click(expand);
  expect(
    await screen.findByRole("switch", { name: i18n.t("agents:policy.memberChoice.label") }),
  ).toBeVisible();
});

it("auto-expands the legacy package policy when it has a non-default configuration", async () => {
  vi.spyOn(api.agents, "getTenantPackagePolicy").mockResolvedValue({
    ...DEFAULT_POLICY,
    member_version_choice: true,
  });
  renderCard();
  expect(
    await screen.findByRole("switch", { name: i18n.t("agents:policy.memberChoice.label") }),
  ).toBeChecked();
  expect(screen.getByRole("button", { name: i18n.t("agents:policy.title") })).toHaveAttribute(
    "aria-expanded",
    "true",
  );
});
