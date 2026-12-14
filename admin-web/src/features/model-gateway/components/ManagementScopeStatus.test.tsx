import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider } from "~/features/model-gateway/api";
import { ManagementScopeStatus } from "~/features/model-gateway/components/ManagementScopeStatus";

afterEach(() => vi.restoreAllMocks());

const BASE: GatewayProvider = {
  id: "mgw_napi",
  plugin_key: "new-api",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "1.2.0",
  name: "New API 研发",
  upstream_provider: "",
  upstream_base_url: "",
  backend_version: "",
  inference_base_url: "https://napi.example.com",
  inference_key_last4: "napi",
  management_base_url: "https://napi.example.com",
  management_key_last4: "nal1",
  external_scope_ref: "42",
  management_scope: "self",
  management_identity: "42",
  management_result: "ok",
  management_checked_at: "2026-10-25T08:00:00Z",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  auto_disable_missing: false,
  disable_on_empty_list: false,
  notify_email: false,
  created_at: "2026-10-25T07:00:00Z",
  updated_at: "2026-10-25T07:00:00Z",
};

function renderStatus(p: GatewayProvider) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ManagementScopeStatus tenant="acme" provider={p} />
    </QueryClientProvider>,
  );
}

it("shows a confirmed single-user level with the backend identity", () => {
  renderStatus(BASE);
  expect(screen.getByText("单用户凭据（New API 普通用户 PAT）")).toBeVisible();
  expect(screen.getByText("已确认")).toBeVisible();
  expect(screen.getByText(/连接已具备单用户级别/)).toBeVisible();
  expect(screen.getByText(/后端身份：用户 42/)).toBeVisible();
});

it("explains a mismatch, an administrator credential and a failed check", () => {
  const { unmount } = renderStatus({
    ...BASE,
    management_identity: "43",
    management_result: "identity_mismatch",
  });
  expect(screen.getByText("身份不一致")).toBeVisible();
  expect(screen.getByText(/令牌属于另一个用户（43）/)).toBeVisible();
  unmount();
  const r2 = renderStatus({
    ...BASE,
    management_identity: "1",
    management_result: "privileged_credential",
  });
  expect(screen.getByText("管理员凭据")).toBeVisible();
  r2.unmount();
  renderStatus({ ...BASE, management_identity: "", management_result: "management_forbidden" });
  expect(screen.getByText("探测失败")).toBeVisible();
  expect(screen.getByText(/原因：后端拒绝了凭据/)).toBeVisible();
});

it("shows only the inference level without a requested scope", () => {
  renderStatus({
    ...BASE,
    management_scope: "none",
    management_result: "",
    management_identity: "",
  });
  expect(screen.getByText("只用推理凭据")).toBeVisible();
  expect(screen.queryByRole("button", { name: "重新核对" })).toBeNull();
});

it("checks again on request (an unavailable Gateway leaves the result)", async () => {
  const user = userEvent.setup();
  const check = vi
    .spyOn(api.modelGateway, "checkProviderManagement")
    .mockResolvedValueOnce(BASE)
    .mockRejectedValueOnce(new OpenGentApiError(503, "UNAVAILABLE", "x", {}));
  renderStatus({ ...BASE, management_result: "unavailable", management_identity: "" });
  expect(screen.getByText("无法探测")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "重新核对" }));
  await waitFor(() =>
    expect(check).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: "mgw_napi" },
    }),
  );
  await user.click(screen.getByRole("button", { name: "重新核对" }));
  await waitFor(() => expect(check).toHaveBeenCalledTimes(2));
  expect(screen.getByText("无法探测")).toBeVisible();
});

it("explains the dedicated results and shows who attested the backend", () => {
  const dedicated: GatewayProvider = {
    ...BASE,
    plugin_key: "cliproxyapi",
    management_scope: "dedicated",
    management_identity: "",
    dedicated_attested_at: "2026-10-25T08:00:00Z",
    dedicated_attested_by: "usr_admin",
  };
  const { unmount } = renderStatus({ ...dedicated, management_result: "shared_backend" });
  expect(screen.getByText("专属后端")).toBeVisible();
  expect(screen.getByText("后端被共享")).toBeVisible();
  expect(screen.getByText(/其他租户的连接指向同一后端/)).toBeVisible();
  expect(screen.getByTestId("dedicated-attestation")).toHaveTextContent(/usr_admin/);
  unmount();
  const { unmount: u2 } = renderStatus({ ...dedicated, management_result: "not_privileged" });
  expect(screen.getByText("非全局凭据")).toBeVisible();
  expect(screen.getByText(/不是后端的全局管理凭据/)).toBeVisible();
  u2();
  renderStatus({ ...dedicated, management_result: "bundled_backend" });
  expect(screen.getByText("平台自带后端")).toBeVisible();
  expect(screen.getByText(/平台自带的 Sub2API/)).toBeVisible();
});
