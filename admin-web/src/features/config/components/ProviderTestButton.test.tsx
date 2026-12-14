import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { ProviderTestButton } from "~/features/config/components/ProviderTestButton";

afterEach(() => vi.restoreAllMocks());

const provider = {
  id: "mdp_1",
  type: "anthropic",
  name: "Claude",
  base_url: "",
  api_key_last4: "abcd",
  models: [{ slug: "m1" }],
  allowed_project_ids: [],
  credential_mode: "substitute",
} as unknown as components["schemas"]["ModelProvider"];

function setup(result: () => Promise<unknown>) {
  const test = vi
    .spyOn(api.modelProviders, "test")
    .mockImplementation(result as typeof api.modelProviders.test);
  const add = vi.spyOn(toast, "add");
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <ProviderTestButton tenant="acme" provider={provider} />
    </QueryClientProvider>,
  );
  return { test, add };
}

it("reports a successful test with its latency", async () => {
  const user = userEvent.setup();
  const { test, add } = setup(async () => ({
    ok: true,
    latency_ms: 120,
    checked_at: "2026-10-25T08:00:00Z",
  }));
  await user.click(screen.getByRole("button", { name: "测试" }));
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith({
      type: "success",
      title: "Claude：连接正常",
      description: "耗时 120 毫秒",
    }),
  );
  expect(test).toHaveBeenCalledWith({
    path: { provider: "mdp_1" },
    headers: { "X-OpenGent-Tenant": "acme" },
  });
});

it("explains a failed test by its class", async () => {
  const user = userEvent.setup();
  const { add } = setup(async () => ({
    ok: false,
    error_class: "auth",
    latency_ms: 90,
    checked_at: "2026-10-25T08:00:00Z",
  }));
  await user.click(screen.getByRole("button", { name: "测试" }));
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "error",
        title: "Claude：连通性测试未通过",
        description: expect.stringContaining("凭据被拒绝"),
      }),
    ),
  );
});

it("shows an error when the Gateway is unavailable", async () => {
  const user = userEvent.setup();
  const { add } = setup(async () => {
    throw new OpenGentApiError(503, "UNAVAILABLE", "untrusted message", {}, "req_1");
  });
  await user.click(screen.getByRole("button", { name: "测试" }));
  await waitFor(() => expect(add).toHaveBeenCalledWith(expect.objectContaining({ type: "error" })));
});
