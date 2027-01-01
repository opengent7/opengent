import { OpenGentApiError } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { advanceSessionEpoch } from "~/features/auth/session";
import {
  type GatewayOperation,
  type GatewayProvider,
  modelGatewayKeys,
  type ProviderCapabilities,
} from "~/features/model-gateway/api";
import { KeyRotationCard } from "~/features/model-gateway/components/KeyRotationCard";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const PROVIDER = makeGatewayProvider({
  id: "mgw_napi",
  plugin_key: "new-api",
  provider_kind: "external_connector",
  plugin_version: "1.2.0",
  name: "napi-self",
  upstream_provider: "",
  inference_base_url: "https://napi.example.com",
  inference_key_last4: "abcd",
  management_base_url: "https://napi.example.com",
  management_key_last4: "mgmt",
  external_scope_ref: "42",
  management_scope: "self",
  management_identity: "42",
  management_result: "ok",
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
});

function caps(reason?: "credential_scope_missing"): ProviderCapabilities {
  return {
    provider_id: PROVIDER.id,
    plugin_key: "new-api",
    plugin_version: "1.2.0",
    available_tiers: ["inference", "self"],
    items: [
      reason
        ? { capability: "tokens.issue", tier: "self", status: "unsupported", reason }
        : { capability: "tokens.issue", tier: "self", status: "supported" },
    ],
  };
}

function op(over: Partial<GatewayOperation> = {}): GatewayOperation {
  return {
    id: "mgo_1",
    provider_id: PROVIDER.id,
    type: "rotate_inference_key",
    status: "pending",
    error_code: "",
    warnings: [],
    created_at: "2026-10-25T08:00:00Z",
    ...over,
  };
}

function renderCard(provider: GatewayProvider = PROVIDER) {
  renderWithQueryClient(<KeyRotationCard tenant="acme" provider={provider} />);
}

async function confirmRotation(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: "轮换推理 Key" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("用新 Key 发送测试请求验证");
  expect(dialog).toHaveTextContent("旧 Key 都继续可用");
  await user.click(within(dialog).getByRole("button", { name: "轮换推理 Key" }));
}

it("rotates after confirmation, polls the operation and shows the result", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({ items: [] } as never);
  const rotate = vi
    .spyOn(api.modelGateway, "rotateProviderInferenceKey")
    .mockResolvedValue(op() as never);
  const get = vi
    .spyOn(api.modelGateway, "getOperation")
    .mockResolvedValueOnce(op({ status: "running", started_at: "2026-10-25T08:00:01Z" }) as never)
    .mockResolvedValue(
      op({
        status: "succeeded",
        started_at: "2026-10-25T08:00:01Z",
        finished_at: "2026-10-25T08:00:05Z",
        warnings: ["old_key_not_revoked"],
      }) as never,
    );
  vi.spyOn(api.modelGateway, "getProvider").mockResolvedValue(PROVIDER as never);
  renderCard();
  expect(await screen.findByTestId("key-rotation-empty")).toHaveTextContent("还没有轮换过");

  await confirmRotation(user);
  expect(rotate).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { provider: "mgw_napi" },
  });
  const latest = await screen.findByTestId("key-rotation-latest");
  expect(within(latest).getByText(/排队中|进行中/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "轮换推理 Key" })).toBeDisabled();

  await vi.advanceTimersByTimeAsync(2_100);
  await waitFor(() => expect(within(latest).getByText("成功")).toBeInTheDocument());
  expect(get).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { operation: "mgo_1" },
    signal: expect.any(AbortSignal),
  });
  expect(get.mock.calls.length).toBeGreaterThanOrEqual(2);
  expect(latest).toHaveTextContent("新 Key 已生效");
  expect(latest).toHaveTextContent("旧 Key 未能删除");
  expect(screen.getByRole("button", { name: "轮换推理 Key" })).toBeEnabled();
  expect(document.body.textContent).not.toMatch(/sk-/);
});

it("shows a failed rotation with the error code text", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({
    items: [
      op({
        status: "failed",
        error_code: "verification_failed",
        warnings: ["cleanup_pending"],
        finished_at: "2026-10-25T08:00:05Z",
      }),
    ],
  } as never);
  const get = vi.spyOn(api.modelGateway, "getOperation");
  renderCard();
  const latest = await screen.findByTestId("key-rotation-latest");
  expect(latest).toHaveTextContent("失败");
  expect(latest).toHaveTextContent("轮换失败：新 Key 未通过测试请求。旧 Key 照常可用。");
  expect(latest).toHaveTextContent("失败遗留的 Key 未清理，下次轮换时会重试。");
  expect(get).not.toHaveBeenCalled();
});

it("keeps watching a rotation still running when the page opens", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({
    items: [op({ status: "running" })],
  } as never);
  const get = vi
    .spyOn(api.modelGateway, "getOperation")
    .mockResolvedValue(op({ status: "failed", error_code: "mystery" }) as never);
  renderCard();
  expect(await screen.findByText(/未知原因（mystery）/)).toBeInTheDocument();
  expect(get).toHaveBeenCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    path: { operation: "mgo_1" },
    signal: expect.any(AbortSignal),
  });
});

it("shows why the capability is unavailable on a 409", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.modelGateway, "rotateProviderInferenceKey").mockRejectedValue(
    new OpenGentApiError(409, "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE", "x", {
      reason: "credential_scope_missing",
    }),
  );
  renderCard();
  await confirmRotation(user);
  const dialog = screen.getByRole("alertdialog");
  expect(await within(dialog).findByText(/管理凭据缺少所需权限/)).toBeInTheDocument();
});

it("disables the button and explains why when tokens.issue is unsupported without rendering a live switch", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps("credential_scope_missing") as never,
  );
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({ items: [] } as never);
  const rotate = vi.spyOn(api.modelGateway, "rotateProviderInferenceKey");
  renderCard();
  expect(await screen.findByTestId("key-rotation-unavailable")).toHaveTextContent("api_key:reveal");
  expect(screen.queryByRole("switch", { name: "首次轮换后删除原有推理 Key" })).toBeNull();
  expect(screen.queryByRole("checkbox", { name: "首次轮换后删除原有推理 Key" })).toBeNull();
  const button = screen.getByRole("button", { name: "轮换推理 Key" });
  expect(button).toBeDisabled();
  expect(button).toHaveAccessibleDescription(/不能轮换推理 Key/);
  expect(rotate).not.toHaveBeenCalled();
});

it("keeps delete-original-key checkbox inside the rotation confirm dialog and updates it on confirm", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({
    items: [
      op({
        status: "succeeded",
        warnings: ["original_key_kept"],
        finished_at: "2026-10-25T08:00:05Z",
      }),
    ],
  } as never);
  const update = vi
    .spyOn(api.modelGateway, "updateProvider")
    .mockResolvedValue({ ...PROVIDER, rotation_delete_original_key: true });
  const rotate = vi
    .spyOn(api.modelGateway, "rotateProviderInferenceKey")
    .mockResolvedValue(op() as never);
  renderCard({ ...PROVIDER, rotation_delete_original_key: false });
  expect(await screen.findByTestId("key-rotation-latest")).toHaveTextContent("原有 Key 被保留");
  expect(screen.queryByRole("switch", { name: "首次轮换后删除原有推理 Key" })).toBeNull();
  await user.click(await screen.findByRole("button", { name: "轮换推理 Key" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("保留原有 Key（按连接设置不删除）");
  const checkbox = within(dialog).getByRole("checkbox", { name: "首次轮换后删除原有推理 Key" });
  expect(checkbox).not.toBeChecked();
  await user.click(checkbox);
  expect(checkbox).toBeChecked();
  expect(dialog).not.toHaveTextContent("保留原有 Key（按连接设置不删除）");
  await user.click(within(dialog).getByRole("button", { name: "轮换推理 Key" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: PROVIDER.id },
      body: { rotation_delete_original_key: true },
    }),
  );
  await waitFor(() => expect(rotate).toHaveBeenCalledTimes(1));
});

it("aborts cache writes and key rotation if session epoch advances while updateProvider is pending", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({ items: [] } as never);
  let resolveUpdate!: (val: GatewayProvider) => void;
  const update = vi.spyOn(api.modelGateway, "updateProvider").mockImplementation(
    () =>
      new Promise((resolve) => {
        resolveUpdate = resolve;
      }),
  );
  const rotate = vi
    .spyOn(api.modelGateway, "rotateProviderInferenceKey")
    .mockResolvedValue(op() as never);

  const { queryClient } = renderWithQueryClient(
    <KeyRotationCard
      tenant="acme"
      provider={{ ...PROVIDER, rotation_delete_original_key: false }}
    />,
  );

  await user.click(await screen.findByRole("button", { name: "轮换推理 Key" }));
  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("checkbox", { name: "首次轮换后删除原有推理 Key" }));
  await user.click(within(dialog).getByRole("button", { name: "轮换推理 Key" }));
  await waitFor(() => expect(update).toHaveBeenCalledTimes(1));

  advanceSessionEpoch();
  queryClient.clear();
  resolveUpdate({ ...PROVIDER, rotation_delete_original_key: true });
  await Promise.resolve();
  await Promise.resolve();

  expect(rotate).not.toHaveBeenCalled();
  expect(queryClient.getQueryData(modelGatewayKeys.provider("acme", PROVIDER.id))).toBeUndefined();
});
