import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type {
  GatewayOperation,
  GatewayProvider,
  ProviderCapabilities,
} from "~/features/model-gateway/api";
import { KeyRotationCard } from "~/features/model-gateway/components/KeyRotationCard";

afterEach(() => vi.restoreAllMocks());

const PROVIDER: GatewayProvider = {
  id: "mgw_napi",
  plugin_key: "new-api",
  conversion: "opengent",
  provider_kind: "external_connector",
  plugin_version: "1.2.0",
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
  created_at: "2026-10-25T08:00:00Z",
  updated_at: "2026-10-25T08:00:00Z",
};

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

function renderCard() {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <KeyRotationCard tenant="acme" provider={PROVIDER} />
    </QueryClientProvider>,
  );
}

async function confirmRotation(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: "轮换推理 Key" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("用新 Key 发起推理探测验证");
  expect(dialog).toHaveTextContent("旧 Key 照常可用");
  await user.click(within(dialog).getByRole("button", { name: "轮换推理 Key" }));
}

it("rotates after confirmation, polls the operation and shows the result", async () => {
  const user = userEvent.setup();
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
  expect(rotate).toHaveBeenCalledWith({ path: { provider: "mgw_napi" } });
  const latest = await screen.findByTestId("key-rotation-latest");
  expect(within(latest).getByText(/排队中|进行中/)).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "轮换推理 Key" })).toBeDisabled();

  // polled every 2 s until it finishes
  await waitFor(() => expect(within(latest).getByText("成功")).toBeInTheDocument(), {
    timeout: 5000,
  });
  expect(get).toHaveBeenCalledWith({ path: { operation: "mgo_1" } });
  expect(get.mock.calls.length).toBeGreaterThanOrEqual(2);
  expect(latest).toHaveTextContent("新 Key 已生效");
  expect(latest).toHaveTextContent("旧 Key 没能删除");
  expect(screen.getByRole("button", { name: "轮换推理 Key" })).toBeEnabled();
  // never shows a key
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
  expect(latest).toHaveTextContent("轮换失败：新 Key 没有通过推理探测。旧 Key 照常可用。");
  expect(latest).toHaveTextContent("下次轮换时重试清理");
  // a finished operation is not polled
  expect(get).not.toHaveBeenCalled();
});

it("falls back to the management class or a generic text for other codes", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({
    items: [op({ status: "failed", error_code: "timeout" })],
  } as never);
  renderCard();
  expect(await screen.findByTestId("key-rotation-latest")).toHaveTextContent("读取超时（10 秒）");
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
  expect(get).toHaveBeenCalledWith({ path: { operation: "mgo_1" } });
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
  expect(await within(dialog).findByText(/管理令牌缺少该能力需要的权限/)).toBeInTheDocument();
});

it("disables the button and explains why when tokens.issue is unsupported", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(
    caps("credential_scope_missing") as never,
  );
  vi.spyOn(api.modelGateway, "listProviderOperations").mockResolvedValue({ items: [] } as never);
  const rotate = vi.spyOn(api.modelGateway, "rotateProviderInferenceKey");
  renderCard();
  expect(await screen.findByTestId("key-rotation-unavailable")).toHaveTextContent("api_key:reveal");
  const button = screen.getByRole("button", { name: "轮换推理 Key" });
  expect(button).toBeDisabled();
  expect(button).toHaveAccessibleDescription(/不能轮换推理 Key/);
  expect(rotate).not.toHaveBeenCalled();
});

it("shows the loading and error states of the operation list", async () => {
  vi.spyOn(api.modelGateway, "getProviderCapabilities").mockResolvedValue(caps() as never);
  vi.spyOn(api.modelGateway, "listProviderOperations").mockRejectedValue(new Error("boom"));
  renderCard();
  expect(screen.getByTestId("key-rotation-loading")).toBeInTheDocument();
  expect(await screen.findByRole("alert")).toBeInTheDocument();
});

it("tells that the original key is kept when the connection says so", async () => {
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
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <KeyRotationCard
        tenant="acme"
        provider={{ ...PROVIDER, rotation_delete_original_key: false }}
      />
    </QueryClientProvider>,
  );
  expect(await screen.findByTestId("key-rotation-latest")).toHaveTextContent(
    "保留了原有的推理 Key",
  );
  expect(screen.getByRole("switch", { name: "第一次轮换后删除原有的推理 Key" })).not.toBeChecked();
  await user.click(await screen.findByRole("button", { name: "轮换推理 Key" }));
  expect(await screen.findByRole("alertdialog")).toHaveTextContent(
    "保留原有的推理 Key（按连接设置，不删除）",
  );
});
