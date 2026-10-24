import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SecretEnvSettingsCard } from "~/features/platform/components/SecretEnvSettingsCard";

afterEach(() => vi.restoreAllMocks());

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <SecretEnvSettingsCard />
    </QueryClientProvider>,
  );
}

it("allows a reviewed T3CODE_ variable name", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.platform, "getSecretEnvSettings").mockResolvedValue({
    bindable_t3code_env_names: [],
    candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
  });
  const save = vi
    .spyOn(api.platform, "updateSecretEnvSettings")
    .mockImplementation(async ({ body }) => ({
      ...body,
      candidates: ["T3CODE_CODEX_LAUNCH_ARGS"],
    }));
  setup();
  const toggle = await screen.findByRole("switch", { name: "T3CODE_CODEX_LAUNCH_ARGS" });
  expect(toggle).not.toBeChecked();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      body: { bindable_t3code_env_names: ["T3CODE_CODEX_LAUNCH_ARGS"] },
    }),
  );
});

it("shows the error state", async () => {
  vi.spyOn(api.platform, "getSecretEnvSettings").mockRejectedValue(new Error("boom"));
  setup();
  expect(await screen.findByRole("alert")).toBeVisible();
});
