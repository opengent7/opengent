import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstanceLogSettingsCard } from "~/features/platform/components/InstanceLogSettingsCard";

afterEach(() => vi.restoreAllMocks());

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <InstanceLogSettingsCard />
    </QueryClientProvider>,
  );
}

it("defaults to returning logs as is and turns on redaction", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getInstanceLogSettings").mockResolvedValue({ redact_secrets: false });
  const save = vi
    .spyOn(api.platform, "updateInstanceLogSettings")
    .mockImplementation(async ({ body }) => body);
  setup();
  const toggle = await screen.findByRole("switch", { name: "替换日志中的 Key 与令牌" });
  expect(toggle).not.toBeChecked();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(save).toHaveBeenCalledWith({ body: { redact_secrets: true } }));
});

it("shows the error state", async () => {
  vi.spyOn(api.platform, "getInstanceLogSettings").mockRejectedValue(new Error("boom"));
  setup();
  expect(await screen.findByRole("alert")).toBeVisible();
});
