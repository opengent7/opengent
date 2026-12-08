import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  SandboxTargetSettingsEditor,
  strictCheckReason,
} from "~/features/machines/components/SandboxTargetSettingsEditor";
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
  it("shows only the settings that apply to the driver", () => {
    wrap(
      <SandboxTargetSettingsEditor
        tenant="acme"
        targetId="tgt_osb"
        driver="opensandbox"
        settings={{ strict_account_checks: false, custom_images: true }}
        driverCustomImage
      />,
    );
    expect(
      screen.queryByRole("switch", { name: i18n.t("machines:targetSettings.strictAccountChecks") }),
    ).toBeNull();
    expect(
      screen.getByRole("switch", { name: i18n.t("machines:targetSettings.customImages") }),
    ).toBeChecked();
    expect(screen.queryByLabelText(i18n.t("machines:targetSettings.snapshotRetention"))).toBeNull();
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.save") })).toBeNull();
  });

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

  it("renders nothing when no setting applies to the driver (SPACE)", () => {
    const { container } = wrap(
      <SandboxTargetSettingsEditor
        tenant="acme"
        targetId="tgt_space"
        driver="space"
        settings={{ strict_account_checks: false, custom_images: true }}
        driverCustomImage={false}
      />,
    );
    expect(container).toBeEmptyDOMElement();
  });
});

describe("strictCheckReason", () => {
  it("recognises strict-check failures but not regular reasons", () => {
    expect(strictCheckReason("vercel_plan_unknown: strict account checks are on: x")).toBe(
      "vercel_plan_unknown",
    );
    expect(strictCheckReason("daytona_network_tier: Tier 1")).toBeNull();
    expect(strictCheckReason(undefined)).toBeNull();
  });
});
