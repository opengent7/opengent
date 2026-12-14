import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import type { GatewayProvider } from "~/features/model-gateway/api";
import { ConnectionTestButton } from "~/features/model-gateway/components/ConnectionTestButton";

afterEach(() => vi.restoreAllMocks());

const CPA: GatewayProvider = {
  id: "mgw_cpa",
  plugin_key: "cliproxyapi",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "",
  name: "CLIProxy 研发",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "v8.0.36",
  inference_base_url: "https://cpa.example.com",
  inference_key_last4: "-key",
  management_base_url: "",
  management_key_last4: "",
  external_scope_ref: "",
  management_scope: "none",
  management_identity: "",
  management_result: "",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-10-21T08:00:00Z",
  updated_at: "2026-10-21T08:00:00Z",
};

function setup(result: () => Promise<unknown>) {
  const test = vi
    .spyOn(api.modelGateway, "testProvider")
    .mockImplementation(result as typeof api.modelGateway.testProvider);
  const add = vi.spyOn(toast, "add");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ConnectionTestButton tenant="acme" provider={CPA} showResult />
    </QueryClientProvider>,
  );
  return { test, add };
}

it("tests the connection and shows a passing result", async () => {
  const user = userEvent.setup();
  const { test, add } = setup(async () => ({
    ok: true,
    latency_ms: 182,
    checked_at: "2026-10-22T08:00:00Z",
  }));
  await user.click(screen.getByRole("button", { name: "测试连接" }));
  expect(test).toHaveBeenCalledWith({
    path: { provider: "mgw_cpa" },
    headers: { "X-OpenGent-Tenant": "acme" },
  });
  expect(await screen.findByTestId("connection-test-result")).toHaveTextContent(
    "连接正常（182 毫秒）",
  );
  expect(add).toHaveBeenCalledWith(
    expect.objectContaining({ type: "success", title: "CLIProxy 研发：连接正常" }),
  );
});

it("shows the failure class of a failed test", async () => {
  const user = userEvent.setup();
  const { add } = setup(async () => ({
    ok: false,
    error_class: "auth",
    latency_ms: 95,
    checked_at: "2026-10-22T08:00:00Z",
  }));
  await user.click(screen.getByRole("button", { name: "测试连接" }));
  expect(await screen.findByTestId("connection-test-result")).toHaveTextContent(
    "凭据被拒绝（401 / 403），请检查 Key 是否有效",
  );
  expect(add).toHaveBeenCalledWith(
    expect.objectContaining({ type: "error", title: "CLIProxy 研发：连接测试未通过" }),
  );
});

it("explains UNAVAILABLE when the model gateway cannot run the test", async () => {
  const user = userEvent.setup();
  const { add } = setup(async () => {
    throw new OpenGentApiError(503, "UNAVAILABLE", "untrusted message", {}, "req_1");
  });
  await user.click(screen.getByRole("button", { name: "测试连接" }));
  await waitFor(() =>
    expect(add).toHaveBeenCalledWith(
      expect.objectContaining({
        type: "error",
        title: "部署未开启模型网关，或 Gateway 暂时不可达，无法测试连接。",
        description: "请求 ID：req_1",
      }),
    ),
  );
  expect(screen.queryByTestId("connection-test-result")).toBeNull();
});
