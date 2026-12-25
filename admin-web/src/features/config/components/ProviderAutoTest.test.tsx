import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ProviderAutoTestCard } from "~/features/config/components/ProviderAutoTest";

afterEach(() => vi.restoreAllMocks());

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
