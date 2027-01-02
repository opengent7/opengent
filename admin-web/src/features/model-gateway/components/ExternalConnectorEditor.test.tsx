import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { type GatewayProvider, modelGatewayKeys } from "~/features/model-gateway/api";
import { ExternalConnectorEditor } from "~/features/model-gateway/components/ExternalConnectorEditor";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";

const renderCounts = vi.hoisted(() => ({
  projectScopePicker: 0,
  compatNotice: 0,
}));

vi.mock("~/features/projects/components/ProjectScopePicker", async (importOriginal) => {
  const actual =
    await importOriginal<typeof import("~/features/projects/components/ProjectScopePicker")>();
  return {
    ...actual,
    ProjectScopePicker: (props: Parameters<typeof actual.ProjectScopePicker>[0]) => {
      renderCounts.projectScopePicker += 1;
      return actual.ProjectScopePicker(props);
    },
  };
});

vi.mock("~/features/model-gateway/components/ConnectorCompatNotice", async (importOriginal) => {
  const actual =
    await importOriginal<
      typeof import("~/features/model-gateway/components/ConnectorCompatNotice")
    >();
  return {
    ...actual,
    ConnectorCompatNotice: (props: Parameters<typeof actual.ConnectorCompatNotice>[0]) => {
      renderCounts.compatNotice += 1;
      return actual.ConnectorCompatNotice(props);
    },
  };
});

afterEach(() => vi.restoreAllMocks());

const EXTERNAL = makeGatewayProvider({
  id: "mgw_ext",
  plugin_key: "cliproxyapi",
  provider_kind: "external_connector",
  name: "CLIProxy 研发",
  upstream_provider: "",
  inference_base_url: "https://cpa.example.com",
  inference_key_last4: "e-key",
});

function setup(initial: GatewayProvider | null = null, allowDedicated: string[] = []) {
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.modelGatewayPlugins, "list").mockResolvedValue({
    items: allowDedicated.map((k) => ({
      plugin_key: k,
      allow_dedicated_management: true,
    })) as never,
  });
  const create = vi
    .spyOn(api.modelGateway, "createProvider")
    .mockImplementation(async ({ body }) => ({ ...EXTERNAL, ...body, id: "mgw_new" }) as never);
  const update = vi.spyOn(api.modelGateway, "updateProvider").mockResolvedValue(EXTERNAL);
  const onClose = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ExternalConnectorEditor tenant="acme" initial={initial} onClose={onClose} />
    </QueryClientProvider>,
  );
  return { create, update, onClose, client };
}

it("requires the inference URL and credential for an external connection and hides management fields when scope is none", async () => {
  const user = userEvent.setup();
  const { create, onClose } = setup();
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "CLIProxyAPI" }));
  expect(dialog.queryByLabelText("管理地址")).toBeNull();
  expect(dialog.queryByLabelText("管理凭据")).toBeNull();
  expect(dialog.queryByLabelText("隔离范围")).toBeNull();

  await fillInput(user, dialog.getByLabelText("名称"), "CLIProxy 研发");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  expect(await dialog.findByText("请填写推理地址。")).toBeVisible();
  expect(dialog.getByText("请填写推理凭据。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await fillInput(user, dialog.getByLabelText("推理地址"), "https://cpa.example.com");
  await fillInput(user, dialog.getByLabelText("推理凭据"), "cpa-inference-key");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        plugin_key: "cliproxyapi",
        conversion: "opengent",
        name: "CLIProxy 研发",
        status: "active",
        allowed_project_ids: [],
        model_sync: "off",
        auto_disable_missing: false,
        disable_on_empty_list: false,
        notify_email: false,
        inference_base_url: "https://cpa.example.com",
        inference_api_key: "cpa-inference-key",
        management_base_url: undefined,
        management_api_key: undefined,
        backend_version: undefined,
        external_scope_ref: undefined,
      },
    }),
  );
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
});

it("does not send unchanged URLs or empty credentials when editing", async () => {
  const user = userEvent.setup();
  const { update } = setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));
  const key = dialog.getByLabelText("推理凭据");
  expect(key).toHaveValue("");
  expect(key).toHaveAttribute("placeholder", "留空保持不变（末 4 位 e-key）");
  expect(dialog.getByRole("combobox", { name: "类型" })).not.toHaveAttribute("data-disabled");

  await user.clear(dialog.getByLabelText("名称"));
  await fillInput(user, dialog.getByLabelText("名称"), "CLIProxy 生产");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: EXTERNAL.id },
      body: {
        plugin_key: undefined,
        name: "CLIProxy 生产",
        conversion: undefined,
        status: "active",
        allowed_project_ids: [],
        model_sync: "off",
        auto_disable_missing: false,
        inference_base_url: undefined,
        inference_api_key: undefined,
        management_base_url: undefined,
        management_api_key: undefined,
        backend_version: undefined,
        external_scope_ref: undefined,
      },
    }),
  );
});

it("requires fresh credentials when switching plugin_key on an external connector (D-150)", async () => {
  const user = userEvent.setup();
  const { update } = setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "LiteLLM Proxy" }));
  await user.click(dialog.getByRole("button", { name: "保存" }));
  expect(update).not.toHaveBeenCalled();

  await fillInput(user, dialog.getByLabelText("推理凭据"), "sk-litellm-rebound-key");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        path: { provider: EXTERNAL.id },
        body: expect.objectContaining({
          plugin_key: "litellm",
          inference_api_key: "sk-litellm-rebound-key",
        }),
      }),
    ),
  );
});

it("lets an external connection delegate protocol conversion to the backend", async () => {
  const user = userEvent.setup();
  const { create } = setup();
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "CLIProxyAPI" }));
  await user.click(dialog.getByRole("button", { name: "高级" }));
  await user.click(dialog.getByRole("combobox", { name: "协议转换由谁执行" }));
  await user.click(await screen.findByRole("option", { name: "由后端转换" }));
  await fillInput(user, dialog.getByLabelText("名称"), "CLIProxy 后端转换");
  await fillInput(user, dialog.getByLabelText("推理地址"), "https://cpa.example.com");
  await fillInput(user, dialog.getByLabelText("推理凭据"), "cpa-inference-key");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({ body: expect.objectContaining({ conversion: "backend" }) }),
    ),
  );
});

it("changes the conversion location of an existing connection", async () => {
  const user = userEvent.setup();
  const { update } = setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("button", { name: "高级" }));
  await user.click(dialog.getByRole("combobox", { name: "协议转换由谁执行" }));
  await user.click(await screen.findByRole("option", { name: "由后端转换" }));
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({ body: expect.objectContaining({ conversion: "backend" }) }),
    ),
  );
});

it("blocks saving when the selected external plugin is disabled and offers one-click enable", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const listPlugins = vi.spyOn(api.modelGatewayPlugins, "list").mockResolvedValue({
    items: [
      {
        id: "mgp_litellm",
        plugin_key: "litellm",
        status: "disabled",
        platform_status: "allowed",
        available: false,
        unavailable_reason: "tenant_disabled",
        allow_dedicated_management: false,
      },
    ] as never,
  });
  const enable = vi.spyOn(api.modelGatewayPlugins, "enable").mockResolvedValue({} as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ExternalConnectorEditor
        tenant="acme"
        initial={null}
        initialPluginKey="litellm"
        onClose={vi.fn()}
      />
    </QueryClientProvider>,
  );
  const dialog = within(await screen.findByRole("dialog"));
  expect(await dialog.findByTestId("external-plugin-disabled")).toBeVisible();
  expect(dialog.getByRole("button", { name: "保存" })).toBeDisabled();

  listPlugins.mockResolvedValue({
    items: [
      {
        id: "mgp_litellm",
        plugin_key: "litellm",
        status: "enabled",
        platform_status: "allowed",
        available: true,
        allow_dedicated_management: false,
      },
    ] as never,
  });
  await user.click(dialog.getByRole("button", { name: "启用插件" }));
  await waitFor(() =>
    expect(enable).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { plugin: "mgp_litellm" },
    }),
  );
  await waitFor(() => expect(dialog.getByRole("button", { name: "保存" })).toBeEnabled());
});

it("explains a name conflict by error code", async () => {
  const user = userEvent.setup();
  const { update, onClose } = setup(EXTERNAL);
  update.mockRejectedValue(new OpenGentApiError(409, "CONFLICT", "conflict", { field: "name" }));
  const dialog = within(await screen.findByRole("dialog"));
  await user.clear(dialog.getByLabelText("名称"));
  await fillInput(user, dialog.getByLabelText("名称"), "Existing Connector");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  expect(await dialog.findByText("该名称已被占用，请更换一个名称。")).toBeVisible();
  expect(onClose).not.toHaveBeenCalled();
});

it("turns on periodic model sync and auto-disable for a connection", async () => {
  const user = userEvent.setup();
  const { update } = setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "高级" }));
  const periodic = dialog.getByRole("switch", { name: "定期同步上游模型列表" });
  const autoDisable = dialog.getByRole("switch", { name: "上游下线的模型自动停用" });
  expect(periodic).not.toBeChecked();
  expect(autoDisable).not.toBeChecked();
  await user.click(periodic);
  await user.click(autoDisable);
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
  expect(update.mock.calls[0]![0].body).toEqual(
    expect.objectContaining({ model_sync: "on", auto_disable_missing: true }),
  );
});

it("omits empty-list disable and email notification toggles on edit to preserve existing server values", async () => {
  const user = userEvent.setup();
  const { update } = setup({
    ...EXTERNAL,
    auto_disable_missing: true,
    disable_on_empty_list: true,
    notify_email: true,
  });
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByRole("switch", { name: "上游下线的模型自动停用" })).toBeChecked();
  expect(dialog.queryByRole("switch", { name: "上游列表为空时也停用" })).toBeNull();
  expect(dialog.queryByRole("switch", { name: "自动停用时发送邮件" })).toBeNull();
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
  const body = update.mock.calls[0]![0].body as Record<string, unknown>;
  expect(body).toEqual(expect.objectContaining({ auto_disable_missing: true }));
  expect(body.disable_on_empty_list).toBeUndefined();
  expect(body.notify_email).toBeUndefined();
});

it("overrides the reasoning effort rounding of a connection only when changed", async () => {
  const user = userEvent.setup();
  const { update } = setup({ ...EXTERNAL, effort_rounding: "inherit" });
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "高级" }));
  const select = dialog.getByRole("combobox", { name: "推理强度取舍方向" });
  expect(select).toHaveTextContent("跟随平台设置");
  await user.click(select);
  await user.click(await screen.findByRole("option", { name: "取较低的" }));
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({ body: expect.objectContaining({ effort_rounding: "down" }) }),
    ),
  );
});

it("keeps the effort rounding out of the request when unchanged", async () => {
  const user = userEvent.setup();
  const { update } = setup({ ...EXTERNAL, effort_rounding: "up" });
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByRole("combobox", { name: "推理强度取舍方向" })).toHaveTextContent("取较高的");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalled());
  expect(update.mock.calls[0]?.[0].body.effort_rounding).toBeUndefined();
});

it("offers the single-user management level for New API only and requires the backend user", async () => {
  const user = userEvent.setup();
  const { create } = setup();
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "CLIProxyAPI" }));
  await user.click(dialog.getByRole("combobox", { name: "管理级别" }));
  expect(screen.queryByRole("option", { name: /单用户凭据/ })).toBeNull();
  expect(await screen.findByRole("option", { name: "专属后端" })).toHaveAttribute(
    "aria-disabled",
    "true",
  );
  await user.keyboard("{Escape}");
  expect(dialog.getByTestId("dedicated-not-allowed")).toBeVisible();

  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "New API" }));
  await user.click(dialog.getByRole("combobox", { name: "管理级别" }));
  await user.click(
    await screen.findByRole("option", { name: "单用户凭据（New API 普通用户 PAT）" }),
  );
  expect(dialog.queryByRole("option", { name: "专属后端" })).toBeNull();
  const scopeField = dialog
    .getByRole("combobox", { name: "管理级别" })
    .closest('[data-slot="field"]') as HTMLElement;
  await user.click(within(scopeField).getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/个人访问令牌/)).toBeVisible();
  await user.click(within(scopeField).getByRole("button", { name: "查看说明" }));
  await fillInput(user, dialog.getByLabelText("名称"), "New API 研发");
  await fillInput(user, dialog.getByLabelText("推理地址"), "https://napi.example.com");
  await fillInput(user, dialog.getByLabelText("推理凭据"), "sk-napi");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  expect(await dialog.findByText("单用户凭据需要管理地址与管理凭据")).toBeVisible();
  expect(dialog.getByText("单用户凭据需要填写管理凭据所属的后端用户 ID 或用户名")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await fillInput(user, dialog.getByLabelText("管理地址"), "ftp://bad");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  expect(
    await dialog.findByText(
      "请输入以 http:// 或 https:// 开头的地址，最长 512 个字符，不能包含 ?、# 或用户名密码。",
    ),
  ).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await user.clear(dialog.getByLabelText("管理地址"));
  await fillInput(user, dialog.getByLabelText("管理地址"), "https://napi.example.com");
  await fillInput(user, dialog.getByLabelText("管理凭据"), "nap_personal");
  await fillInput(user, dialog.getByLabelText("隔离范围"), "42");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          plugin_key: "new-api",
          management_base_url: "https://napi.example.com",
          management_api_key: "nap_personal",
          external_scope_ref: "42",
          management_scope: "self",
        }),
      }),
    ),
  );
});

it("sends the management level only when it changes", async () => {
  const user = userEvent.setup();
  const selfConn: GatewayProvider = {
    ...EXTERNAL,
    plugin_key: "new-api",
    management_base_url: "https://napi.example.com",
    management_key_last4: "nal1",
    external_scope_ref: "42",
    management_scope: "self",
    management_identity: "42",
    management_result: "ok",
  };
  const { update } = setup(selfConn);
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByRole("combobox", { name: "管理级别" })).toHaveTextContent("单用户凭据");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({ body: expect.objectContaining({ management_scope: undefined }) }),
    ),
  );
  await user.click(dialog.getByRole("combobox", { name: "管理级别" }));
  await user.click(await screen.findByRole("option", { name: "仅推理凭据" }));
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenLastCalledWith(
      expect.objectContaining({ body: expect.objectContaining({ management_scope: "none" }) }),
    ),
  );
});

it("gates the dedicated level on the platform switch and requires the typed connection name", async () => {
  const user = userEvent.setup();
  const { create } = setup(null, ["cliproxyapi"]);
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "CLIProxyAPI" }));
  await fillInput(user, dialog.getByLabelText("名称"), "cpa-dedicated");
  await fillInput(user, dialog.getByLabelText("推理地址"), "https://cpa.example.com");
  await fillInput(user, dialog.getByLabelText("推理凭据"), "cpa-inference-key");
  await user.click(dialog.getByRole("combobox", { name: "管理级别" }));
  await user.click(await screen.findByRole("option", { name: "专属后端" }));
  expect(dialog.queryByTestId("dedicated-not-allowed")).toBeNull();
  expect(dialog.getByTestId("dedicated-warning")).toHaveTextContent("全局管理凭据可控制整个后端");
  const save = dialog.getByRole("button", { name: "保存" });
  expect(save).toBeDisabled();
  await fillInput(user, dialog.getByLabelText("管理地址"), "https://cpa.example.com");
  await fillInput(user, dialog.getByLabelText("管理凭据"), "cpa-management-key");
  await fillInput(user, dialog.getByLabelText("输入连接名确认"), "cpa-other");
  expect(dialog.getByText("输入与连接名「cpa-dedicated」不一致")).toBeVisible();
  expect(save).toBeDisabled();
  await user.clear(dialog.getByLabelText("输入连接名确认"));
  await fillInput(user, dialog.getByLabelText("输入连接名确认"), "cpa-dedicated");
  expect(dialog.queryByText("输入与连接名「cpa-dedicated」不一致")).toBeNull();
  expect(save).toBeEnabled();
  await user.click(save);
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          plugin_key: "cliproxyapi",
          management_scope: "dedicated",
          dedicated_attestation: "cpa-dedicated",
          management_api_key: "cpa-management-key",
        }),
      }),
    ),
  );
});

it("needs the numeric group of a dedicated Sub2API connection", async () => {
  const user = userEvent.setup();
  const { create } = setup(null, ["sub2api"]);
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "Sub2API" }));
  await fillInput(user, dialog.getByLabelText("名称"), "s2a");
  await fillInput(user, dialog.getByLabelText("推理地址"), "https://s2a.example.com");
  await fillInput(user, dialog.getByLabelText("推理凭据"), "sk-s2a");
  await user.click(dialog.getByRole("combobox", { name: "管理级别" }));
  await user.click(await screen.findByRole("option", { name: "专属后端" }));
  await fillInput(user, dialog.getByLabelText("管理地址"), "https://s2a.example.com");
  await fillInput(user, dialog.getByLabelText("管理凭据"), "admin-key");
  const refField = dialog.getByLabelText("隔离范围").closest('[data-slot="field"]') as HTMLElement;
  await user.click(within(refField).getByRole("button", { name: "查看说明" }));
  expect(await screen.findByText(/推理 Key 所属的 Sub2API 分组的数字 ID/)).toBeVisible();
  await user.click(within(refField).getByRole("button", { name: "查看说明" }));
  await fillInput(user, dialog.getByLabelText("隔离范围"), "acme");
  await fillInput(user, dialog.getByLabelText("输入连接名确认"), "s2a");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  expect(await dialog.findByText("请填写 Sub2API 分组的数字 ID")).toBeVisible();
  expect(create).not.toHaveBeenCalled();
  await user.clear(dialog.getByLabelText("隔离范围"));
  await fillInput(user, dialog.getByLabelText("隔离范围"), "7");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({ external_scope_ref: "7", management_scope: "dedicated" }),
      }),
    ),
  );
});

it("asks for the connection name again when a dedicated connection moves", async () => {
  const user = userEvent.setup();
  const dedicatedConn: GatewayProvider = {
    ...EXTERNAL,
    management_base_url: "https://cpa.example.com",
    management_key_last4: "mgmt",
    management_scope: "dedicated",
    management_result: "ok",
    dedicated_attested_at: "2026-10-25T08:00:00Z",
    dedicated_attested_by: "usr_admin",
  };
  const { update } = setup(dedicatedConn, ["cliproxyapi"]);
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.queryByLabelText("输入连接名确认")).toBeNull();
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalledOnce());
  expect(update.mock.calls[0]?.[0].body.dedicated_attestation).toBeUndefined();
  expect(update.mock.calls[0]?.[0].body.management_scope).toBeUndefined();

  await user.clear(dialog.getByLabelText("推理地址"));
  await fillInput(user, dialog.getByLabelText("推理地址"), "https://cpa2.example.com");
  const save = dialog.getByRole("button", { name: "保存" });
  expect(save).toBeDisabled();
  await user.type(dialog.getByLabelText("输入连接名确认"), EXTERNAL.name);
  await fillInput(user, dialog.getByLabelText("推理凭据"), "sk-cpa2-rebound-key");
  await user.click(save);
  await waitFor(() =>
    expect(update).toHaveBeenLastCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          inference_base_url: "https://cpa2.example.com",
          inference_api_key: "sk-cpa2-rebound-key",
          dedicated_attestation: EXTERNAL.name,
        }),
      }),
    ),
  );
});

it("offers the single-upstream-account confirmation for New API and Sub2API only (item 195)", async () => {
  const user = userEvent.setup();
  const { update } = setup({ ...EXTERNAL, plugin_key: "new-api" });
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "高级" }));
  const single = dialog.getByRole("switch", { name: "后端只有一个上游账户" });
  expect(single).not.toBeChecked();
  expect(dialog.queryByTestId("single-account-warning")).toBeNull();
  await user.click(single);
  expect(dialog.getByTestId("single-account-warning")).toBeVisible();
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({ body: expect.objectContaining({ single_upstream_account: true }) }),
    ),
  );
});

it("keeps the single-upstream-account confirmation out of the request when unchanged", async () => {
  const user = userEvent.setup();
  const { update } = setup({ ...EXTERNAL, plugin_key: "sub2api", single_upstream_account: true });
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByRole("switch", { name: "后端只有一个上游账户" })).toBeChecked();
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalled());
  expect(update.mock.calls[0]?.[0].body.single_upstream_account).toBeUndefined();
});

it("does not offer the confirmation for CLIProxyAPI", async () => {
  const user = userEvent.setup();
  setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "高级" }));
  expect(dialog.queryByRole("switch", { name: "后端只有一个上游账户" })).toBeNull();
});

it("hides management fields for LiteLLM and clears prior management inputs on plugin switch", async () => {
  const user = userEvent.setup();
  const { create } = setup(null);
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "New API" }));
  await user.click(dialog.getByRole("combobox", { name: "管理级别" }));
  await user.click(
    await screen.findByRole("option", { name: "单用户凭据（New API 普通用户 PAT）" }),
  );
  await fillInput(user, dialog.getByLabelText("管理地址"), "https://mgmt.example.com");

  await user.click(dialog.getByRole("combobox", { name: "类型" }));
  await user.click(await screen.findByRole("option", { name: "LiteLLM Proxy" }));
  expect(dialog.queryByLabelText("管理地址")).toBeNull();
  expect(dialog.queryByLabelText("管理凭据")).toBeNull();
  expect(dialog.queryByLabelText("隔离范围")).toBeNull();
  expect(dialog.getByTestId("management-not-offered")).toBeVisible();

  await fillInput(user, dialog.getByLabelText("名称"), "LiteLLM Corp");
  await fillInput(user, dialog.getByLabelText("推理地址"), "https://litellm.example.com/v1");
  await fillInput(user, dialog.getByLabelText("推理凭据"), "sk-litellm-12345678");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          plugin_key: "litellm",
          name: "LiteLLM Corp",
          inference_base_url: "https://litellm.example.com/v1",
          inference_api_key: "sk-litellm-12345678",
          management_base_url: undefined,
          management_api_key: undefined,
        }),
      }),
    ),
  );
});

it("closes an untouched connection editor without asking", async () => {
  const user = userEvent.setup();
  const { onClose } = setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "取消" }));
  expect(onClose).toHaveBeenCalledOnce();
});

it("asks before discarding an edited connection and bypasses the prompt on save", async () => {
  const user = userEvent.setup();
  const { update, onClose } = setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));
  await user.clear(dialog.getByLabelText("推理地址"));
  await fillInput(user, dialog.getByLabelText("推理地址"), "https://other.example.com");
  await user.click(dialog.getByRole("button", { name: "取消" }));
  expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "取消" }));
  await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
  expect(onClose).not.toHaveBeenCalled();

  await fillInput(user, dialog.getByLabelText("推理凭据"), "sk-other-rebound-key");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalledOnce());
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
});

it("D-150: prompts for inference key rebind when adding management URL for the first time on New API", async () => {
  const user = userEvent.setup();
  const newApiWithoutMgmt: GatewayProvider = {
    ...EXTERNAL,
    plugin_key: "new-api",
    management_base_url: "",
    management_key_last4: "",
  };
  const { update } = setup(newApiWithoutMgmt);
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("combobox", { name: "管理级别" }));
  await user.click(
    await screen.findByRole("option", { name: "单用户凭据（New API 普通用户 PAT）" }),
  );
  await fillInput(user, dialog.getByLabelText("管理地址"), "https://mgmt-new.example.com");
  await fillInput(user, dialog.getByLabelText("管理凭据"), "mgmt-new-token-1234");
  await fillInput(user, dialog.getByLabelText("隔离范围"), "42");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).not.toHaveBeenCalled());

  await fillInput(user, dialog.getByLabelText("推理凭据"), "sk-newapi-rebound-5678");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalledOnce());
});

it("tracks dirty state cleanly across edit -> revert -> clean and isolates sibling sections on keystrokes", async () => {
  renderCounts.projectScopePicker = 0;
  renderCounts.compatNotice = 0;
  const user = userEvent.setup();
  const { onClose } = setup(EXTERNAL);
  const dialog = within(await screen.findByRole("dialog"));
  const nameInput = dialog.getByLabelText("名称");
  await waitFor(() => expect(api.modelGatewayPlugins.list).toHaveBeenCalled());
  await user.click(dialog.getByRole("button", { name: "高级" }));

  const pickerAfterMount = renderCounts.projectScopePicker;
  const compatAfterMount = renderCounts.compatNotice;

  let val = EXTERNAL.name;
  for (const ch of "0123456789") {
    val += ch;
    fireEvent.change(nameInput, { target: { value: val } });
  }
  expect(renderCounts.projectScopePicker).toBe(pickerAfterMount);
  expect(renderCounts.compatNotice).toBe(compatAfterMount);

  await user.click(dialog.getByRole("button", { name: "取消" }));
  expect(await screen.findByText("放弃未保存的修改？")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "取消" }));
  await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());

  fireEvent.change(nameInput, { target: { value: EXTERNAL.name } });
  await user.click(dialog.getByRole("button", { name: "取消" }));
  expect(onClose).toHaveBeenCalledTimes(1);
});

it("scopes save invalidations via catalogRouteFilters and preserves immutable revision details", async () => {
  const user = userEvent.setup();
  const { update, onClose, client } = setup(EXTERNAL);
  const affectedGroupKey = modelGatewayKeys.routeGroup("acme", "mrg_ext_affected");
  const unrelatedGroupKey = modelGatewayKeys.routeGroup("acme", "mrg_ext_unrelated");
  const revDetailKey = [
    ...modelGatewayKeys.revisions("acme", "mrg_ext_affected"),
    "detail",
    "mrr_9",
  ] as const;
  const revPageKey = [
    ...modelGatewayKeys.revisions("acme", "mrg_ext_affected"),
    "page",
    "",
  ] as const;

  client.setQueryData(affectedGroupKey, {
    id: "mrg_ext_affected",
    managed_mode: "manual",
    members: [{ provider_id: EXTERNAL.id }],
  });
  client.setQueryData(unrelatedGroupKey, {
    id: "mrg_ext_unrelated",
    managed_mode: "manual",
    members: [{ provider_id: "mgw_other" }],
  });
  client.setQueryData(revDetailKey, { id: "mrr_9" });
  client.setQueryData(revPageKey, { items: [] });

  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() => expect(update).toHaveBeenCalledOnce());
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());

  expect(client.getQueryState(revDetailKey)?.isInvalidated).toBe(false);
  expect(client.getQueryState(unrelatedGroupKey)?.isInvalidated).toBe(false);
  expect(client.getQueryState(affectedGroupKey)?.isInvalidated).toBe(true);
  expect(client.getQueryState(revPageKey)?.isInvalidated).toBe(true);
});
