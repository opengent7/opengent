import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SandboxTargetSettingsEditor } from "~/features/machines/components/SandboxTargetSettingsEditor";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

function wrap(node: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

const vercelDefaults = {
  strict_account_checks: false,
  custom_images: true,
  snapshot_retention: 1,
  snapshot_expiration_days: 0,
  resource_shape: "round_up" as const,
};

describe("SandboxTargetSettingsEditor", () => {
  it("sends only the changed Vercel settings and validates the ranges", async () => {
    const update = vi
      .spyOn(api.targets, "update")
      .mockResolvedValue({} as components["schemas"]["Target"]);
    const user = userEvent.setup();
    wrap(
      <SandboxTargetSettingsEditor
        tenant="acme"
        targetId="tgt_vcl"
        driver="vercel"
        settings={vercelDefaults}
        driverCustomImage
      />,
    );
    const strictSwitch = screen.getByRole("switch", {
      name: i18n.t("machines:targetSettings.strictAccountChecks"),
    });
    await user.click(strictSwitch);
    const strictField = strictSwitch.closest('[data-slot="field"]') as HTMLElement;
    await user.click(
      within(strictField).getByRole("button", { name: i18n.t("common:actions.helpTip") }),
    );
    expect(
      await screen.findByText(i18n.t("machines:targetSettings.strictAccountChecksHelp.on")),
    ).toBeVisible();
    const retention = screen.getByLabelText(i18n.t("machines:targetSettings.snapshotRetention"));
    await user.clear(retention);
    await user.type(retention, "0");
    expect(screen.getByRole("button", { name: i18n.t("common:actions.save") })).toBeDisabled();
    await user.clear(retention);
    await user.type(retention, "10");
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { target: "tgt_vcl" },
        headers: { "X-OpenGent-Tenant": "acme" },
        body: { sandbox_settings: { strict_account_checks: true, snapshot_retention: 10 } },
      }),
    );
  });

  it("warns when snapshots expire", async () => {
    const user = userEvent.setup();
    wrap(
      <SandboxTargetSettingsEditor
        tenant="acme"
        targetId="tgt_vcl"
        driver="vercel"
        settings={vercelDefaults}
        driverCustomImage={false}
      />,
    );
    expect(
      screen.queryByText(i18n.t("machines:targetSettings.snapshotExpiryRisk.title")),
    ).toBeNull();
    const exp = screen.getByLabelText(i18n.t("machines:targetSettings.snapshotExpirationDays"));
    await user.clear(exp);
    await user.type(exp, "30");
    expect(
      screen.getByText(i18n.t("machines:targetSettings.snapshotExpiryRisk.title")),
    ).toBeVisible();
    expect(
      screen.queryByRole("switch", { name: i18n.t("machines:targetSettings.customImages") }),
    ).toBeNull();
  });
});
