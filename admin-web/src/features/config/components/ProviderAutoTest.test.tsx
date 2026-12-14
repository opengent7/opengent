import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import {
  ProviderAutoTestCard,
  ProviderStatus,
} from "~/features/config/components/ProviderAutoTest";

afterEach(() => vi.restoreAllMocks());

type Provider = components["schemas"]["ModelProvider"];
const provider = {
  id: "mdp_1",
  type: "anthropic",
  name: "Claude",
  base_url: "",
  api_key_last4: "abcd",
  models: [{ slug: "m1" }],
  allowed_project_ids: [],
  credential_mode: "substitute",
} as unknown as Provider;

function wrap(node: React.ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

it("is off by default and turns on remembering results", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelProviders, "getSettings").mockResolvedValue({
    auto_test: false,
    auto_test_interval_minutes: 360,
  });
  const save = vi
    .spyOn(api.modelProviders, "updateSettings")
    .mockImplementation(async ({ body }) => ({ ...body, auto_test_interval_minutes: 360 }));
  wrap(<ProviderAutoTestCard tenant="acme" />);
  const toggle = await screen.findByRole("switch", { name: "记住测试结果并定期自动测试" });
  expect(toggle).not.toBeChecked();
  expect(screen.queryByText(/每 6 小时/)).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/每 6 小时/)).toBeVisible();
  await user.click(toggle);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: { auto_test: true },
    }),
  );
});

it("shows the error state", async () => {
  vi.spyOn(api.modelProviders, "getSettings").mockRejectedValue(new Error("boom"));
  wrap(<ProviderAutoTestCard tenant="acme" />);
  expect(await screen.findByRole("alert")).toBeVisible();
});

it("shows the stored status", () => {
  const { rerender } = wrap(<ProviderStatus provider={provider} />);
  expect(screen.getByText("未测试")).toBeVisible();
  rerender(
    <ProviderStatus
      provider={{
        ...provider,
        last_test: {
          ok: false,
          error_class: "auth",
          latency_ms: 42,
          checked_at: "2026-10-25T08:00:00Z",
          automatic: true,
        },
      }}
    />,
  );
  expect(screen.getByText("失败")).toBeVisible();
  expect(screen.getByText(/42 ms/)).toHaveAttribute("title", "自动测试");
});
