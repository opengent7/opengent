import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider } from "~/features/model-gateway/api";
import {
  ReconcileOptions,
  RotationOriginalKeyOption,
} from "~/features/model-gateway/components/ConnectionOptions";

afterEach(() => vi.restoreAllMocks());

const PROVIDER: GatewayProvider = {
  id: "mgw_napi",
  plugin_key: "new-api",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "1.4.0",
  name: "napi-self",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "",
  inference_base_url: "https://napi.example.com",
  inference_key_last4: "abcd",
  management_base_url: "https://napi.example.com",
  management_key_last4: "mgmt",
  external_scope_ref: "42",
  management_scope: "self",
  management_identity: "42",
  management_result: "ok",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  reconcile_quota_per_unit: false,
  reconcile_scope: "backend_user",
  rotation_delete_original_key: true,
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
};

function wrap(ui: React.ReactNode) {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      {ui}
    </QueryClientProvider>,
  );
}

it("shows the reconciliation options with their defaults and saves a change", async () => {
  const user = userEvent.setup();
  const update = vi
    .spyOn(api.modelGateway, "updateProvider")
    .mockResolvedValue({ ...PROVIDER, reconcile_quota_per_unit: true } as never);
  wrap(<ReconcileOptions tenant="acme" provider={PROVIDER} />);
  const quota = screen.getByRole("switch", { name: "按 QuotaPerUnit 换算后比较费用" });
  expect(quota).not.toBeChecked();
  const scopeField = screen.getByRole("combobox").closest('[data-slot="field"]') as HTMLElement;
  await user.click(within(scopeField).getByRole("button", { name: "查看说明" }));
  expect(
    await screen.findByText(/同一用户其他令牌的请求会显示为“OpenGent 缺失”/),
  ).toBeInTheDocument();
  await user.click(quota);
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: "mgw_napi" },
      body: { reconcile_quota_per_unit: true },
    }),
  );
});

it("explains the current-token scope", async () => {
  const user = userEvent.setup();
  wrap(
    <ReconcileOptions tenant="acme" provider={{ ...PROVIDER, reconcile_scope: "current_token" }} />,
  );
  const scopeField = screen.getByRole("combobox").closest('[data-slot="field"]') as HTMLElement;
  await user.click(within(scopeField).getByRole("button", { name: "查看说明" }));
  expect(
    await screen.findByText(/托管轮换之前旧令牌发出的请求会显示为“后端缺失”/),
  ).toBeInTheDocument();
});

it("hides the reconciliation options for other backends", () => {
  wrap(<ReconcileOptions tenant="acme" provider={{ ...PROVIDER, plugin_key: "sub2api" }} />);
  expect(screen.queryByTestId("reconcile-options")).not.toBeInTheDocument();
});

it("turns off deleting the original key on the first rotation", async () => {
  const user = userEvent.setup();
  const update = vi
    .spyOn(api.modelGateway, "updateProvider")
    .mockResolvedValue({ ...PROVIDER, rotation_delete_original_key: false } as never);
  wrap(<RotationOriginalKeyOption tenant="acme" provider={PROVIDER} />);
  const sw = screen.getByRole("switch", { name: "第一次轮换后删除原有的推理 Key" });
  expect(sw).toBeChecked();
  await user.click(screen.getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/默认开/)).toBeInTheDocument();
  await user.click(sw);
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: "mgw_napi" },
      body: { rotation_delete_original_key: false },
    }),
  );
});
