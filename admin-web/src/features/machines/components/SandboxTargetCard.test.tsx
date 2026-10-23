import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SandboxCheckResult } from "~/features/machines/components/SandboxCredentialForm";
import { PlatformEntryEditor } from "~/features/machines/components/SandboxTargetCard";
import { i18n } from "~/i18n";

type Target = components["schemas"]["Target"];

function wrap(node: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

afterEach(() => vi.restoreAllMocks());

const relayLabel = () => i18n.t("machines:sandbox.platformEntries.relay");
const saveLabel = () => i18n.t("common:actions.save");

it("switches a sandbox target to the public relay", async () => {
  const update = vi.spyOn(api.targets, "update").mockResolvedValue({} as Target);
  const user = userEvent.setup();
  wrap(
    <PlatformEntryEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="direct"
      relayAvailable
      onOtherEntry={0}
    />,
  );
  expect(screen.getByText(i18n.t("machines:sandbox.platformEntryHelp.direct"))).toBeVisible();
  expect(screen.queryByRole("button", { name: saveLabel() })).toBeNull();
  await user.click(screen.getByRole("button", { name: relayLabel() }));
  expect(screen.getByText(i18n.t("machines:sandbox.platformEntryHelp.relay"))).toBeVisible();
  expect(screen.getByText(i18n.t("machines:sandbox.platformEntryEffect"))).toBeVisible();
  await user.click(screen.getByRole("button", { name: saveLabel() }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_e2b" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { platform_entry: "relay" },
    }),
  );
});

it("disables the relay when the deployment has none and counts instances on the old entry", () => {
  wrap(
    <PlatformEntryEditor
      tenant="acme"
      targetId="tgt_e2b"
      current="direct"
      relayAvailable={false}
      onOtherEntry={3}
    />,
  );
  expect(screen.getByRole("button", { name: relayLabel() })).toBeDisabled();
  expect(screen.getByText(i18n.t("machines:sandbox.relayNotConfigured"))).toBeVisible();
  expect(
    screen.getByText(i18n.t("machines:sandbox.instancesOnOtherEntry", { count: 3 })),
  ).toBeVisible();
});

it("shows the private platform address warning without failing the check", () => {
  wrap(
    <SandboxCheckResult
      check={{
        ok: true,
        reachable: true,
        authorized: true,
        checked_at: "2026-10-23T08:00:00Z",
        warnings: ["platform_entry_private"],
      }}
    />,
  );
  expect(screen.getByText(i18n.t("machines:sandbox.checkOk"))).toBeVisible();
  expect(
    screen.getByText(i18n.t("machines:sandbox.checkWarnings.platform_entry_private.title")),
  ).toBeVisible();
});
