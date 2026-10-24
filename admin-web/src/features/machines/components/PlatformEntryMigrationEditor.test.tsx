import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { PlatformEntryMigrationEditor } from "~/features/machines/components/PlatformEntryMigrationEditor";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

it("saves rebuild-on-next-wake for existing instances", async () => {
  const update = vi
    .spyOn(api.targets, "update")
    .mockResolvedValue({} as components["schemas"]["Target"]);
  const user = userEvent.setup();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <PlatformEntryMigrationEditor tenant="acme" targetId="tgt_e2b" current="keep_until_rebuild" />
    </QueryClientProvider>,
  );
  expect(
    screen.getByText(i18n.t("machines:sandbox.platformEntryMigrationHelp.keep_until_rebuild")),
  ).toBeVisible();
  expect(screen.queryByRole("button", { name: i18n.t("common:actions.save") })).toBeNull();
  await user.click(
    screen.getByRole("combobox", { name: i18n.t("machines:sandbox.platformEntryMigration") }),
  );
  await user.click(
    await screen.findByRole("option", {
      name: i18n.t("machines:sandbox.platformEntryMigrations.rebuild_on_next_wake"),
    }),
  );
  await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      path: { target: "tgt_e2b" },
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { platform_entry_migration: "rebuild_on_next_wake" },
    }),
  );
});
