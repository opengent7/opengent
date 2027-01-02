import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import {
  type GatewayAccount,
  type GatewayProvider,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { AccountsTable } from "~/features/model-gateway/components/AccountsTable";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";

afterEach(() => vi.restoreAllMocks());

const NATIVE = makeGatewayProvider({ name: "Anthropic 企业账号" });

const ACCOUNT: GatewayAccount = {
  id: "mga_1",
  provider_id: NATIVE.id,
  account_label: "主账号",
  auth_kind: "api_key",
  status: "active",
  credential_last4: "1234",
  external_account_ref: "",
  limits: {},
  created_at: "2026-10-21T08:00:00Z",
  updated_at: "2026-10-21T08:00:00Z",
};

function setup(provider: GatewayProvider = NATIVE, initial: GatewayAccount[] = []) {
  let accounts = initial;
  vi.spyOn(api.modelGateway, "listAccounts").mockImplementation(async () => ({
    items: accounts,
  }));
  const create = vi.spyOn(api.modelGateway, "createAccount").mockImplementation(async () => {
    accounts = [ACCOUNT];
    return ACCOUNT;
  });
  const update = vi
    .spyOn(api.modelGateway, "updateAccount")
    .mockImplementation(async () => ({ ...ACCOUNT, credential_last4: "9999" }));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <AccountsTable tenant="acme" provider={provider} />
    </QueryClientProvider>,
  );
  return { create, update };
}

it("validates the account form and never shows the API key after saving", async () => {
  const user = userEvent.setup();
  const { create } = setup();
  await screen.findByText("还没有账户");

  await user.click(screen.getAllByRole("button", { name: "添加账户" })[0]!);
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "保存" }));
  expect(await dialog.findByText("请输入账户名称（不超过 100 个字符）。")).toBeVisible();
  expect(dialog.getByText("请输入 API Key。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await fillInput(user, dialog.getByLabelText("名称"), "主账号");
  const key = dialog.getByLabelText("API Key");
  expect(key).toHaveAttribute("type", "password");
  await fillInput(user, key, "sk-ant-secret-1234");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: NATIVE.id },
      body: {
        account_label: "主账号",
        auth_kind: "api_key",
        api_key: "sk-ant-secret-1234",
        status: "active",
        limits: {},
      },
    }),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  expect(await screen.findByText("****1234")).toBeVisible();
  expect(screen.queryByDisplayValue("sk-ant-secret-1234")).not.toBeInTheDocument();
  expect(document.body.textContent).not.toContain("sk-ant-secret-1234");
});

it("rotates a key with a write-only input that starts empty", async () => {
  const user = userEvent.setup();
  const { update } = setup(NATIVE, [ACCOUNT]);
  await user.click(await screen.findByRole("button", { name: "轮换 Key" }));
  const dialog = within(await screen.findByRole("dialog"));
  const key = dialog.getByLabelText("API Key");
  expect(key).toHaveValue("");
  expect(key).toHaveAttribute("placeholder", "当前末 4 位 1234，输入新的 Key 替换");
  await fillInput(user, key, "sk-new-9999");
  await user.click(dialog.getByRole("button", { name: "轮换 Key" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: NATIVE.id, account: ACCOUNT.id },
      body: { api_key: "sk-new-9999" },
    }),
  );
  await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  expect(screen.queryByDisplayValue("sk-new-9999")).not.toBeInTheDocument();
});

it("keeps external connection accounts read-only", async () => {
  setup({
    ...NATIVE,
    id: "mgw_ext",
    plugin_key: "cliproxyapi",
    conversion: "opengent",
    provider_kind: "external_connector",
  });
  expect(
    (await screen.findAllByText("外部连接的账户来自外部平台，请在外部平台中管理。")).length,
  ).toBeGreaterThan(0);
  expect(screen.queryByRole("button", { name: "添加账户" })).not.toBeInTheDocument();
});

it("sets account limits, validates them and shows them in the list", async () => {
  const user = userEvent.setup();
  const { create } = setup();
  await screen.findByText("还没有账户");
  await user.click(screen.getAllByRole("button", { name: "添加账户" })[0]!);
  const dialog = within(await screen.findByRole("dialog"));
  await fillInput(user, dialog.getByLabelText("名称"), "主账号");
  await fillInput(user, dialog.getByLabelText("API Key"), "sk-ant-secret-1234");
  await fillInput(user, dialog.getByLabelText("同时请求数上限"), "1001");
  await fillInput(user, dialog.getByLabelText("每分钟请求数上限"), "-1");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  expect(await dialog.findByText("请输入 0–1000 的整数，或留空使用平台默认值。")).toBeVisible();
  expect(dialog.getByText("请输入 0–10000 的整数，或留空使用平台默认值。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await user.clear(dialog.getByLabelText("同时请求数上限"));
  await fillInput(user, dialog.getByLabelText("同时请求数上限"), "4");
  await user.clear(dialog.getByLabelText("每分钟请求数上限"));
  await fillInput(user, dialog.getByLabelText("每分钟请求数上限"), "0");
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: NATIVE.id },
      body: {
        account_label: "主账号",
        auth_kind: "api_key",
        api_key: "sk-ant-secret-1234",
        status: "active",
        limits: { max_concurrency: 4, max_rpm: 0 },
      },
    }),
  );
});

it("edits limits as a whole: an empty field goes back to the platform default", async () => {
  const user = userEvent.setup();
  const { update } = setup(NATIVE, [{ ...ACCOUNT, limits: { max_concurrency: 2, max_rpm: 0 } }]);
  expect(await screen.findByText("并发 2，每分钟 不限")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "编辑" }));
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByLabelText("同时请求数上限")).toHaveValue("2");
  expect(dialog.getByLabelText("每分钟请求数上限")).toHaveValue("0");
  await user.clear(dialog.getByLabelText("同时请求数上限"));
  await user.click(dialog.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      path: { provider: NATIVE.id, account: ACCOUNT.id },
      body: { account_label: "主账号", status: "active", limits: { max_rpm: 0 } },
    }),
  );
});

it("renders subscription quota windows, refresh usage, and re-login action for chatgpt providers", async () => {
  const user = userEvent.setup();
  const subProvider: GatewayProvider = {
    ...NATIVE,
    id: "mgw_chatgpt",
    name: "ChatGPT 订阅",
    upstream_provider: "chatgpt",
  };
  const subAccount: GatewayAccount = {
    ...ACCOUNT,
    id: "mga_sub",
    provider_id: subProvider.id,
    account_label: "u***@example.com",
    auth_kind: "oauth_subscription",
    status: "error",
    plan_type: "plus",
    last_error_code: "UPSTREAM_ACCOUNT_REVOKED",
    quota_snapshot: {
      plan_type: "plus",
      windows: [{ name: "5h", used_percent: 42, window_seconds: 18000 }],
    },
  };
  const refreshSpy = vi
    .spyOn(api.modelGateway, "refreshAccountUsage")
    .mockResolvedValue({ ...subAccount, status: "active", last_error_code: "" });
  setup(subProvider, [subAccount]);

  expect(await screen.findByText("plus")).toBeVisible();
  expect(screen.getByRole("button", { name: "登录订阅账户" })).toBeVisible();
  expect(screen.queryByRole("button", { name: "添加账户" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "轮换 Key" })).not.toBeInTheDocument();
  expect(screen.getByText("已用 42%")).toBeVisible();
  expect(screen.getByText("上游授权已失效，请重新登录")).toBeVisible();
  expect(screen.getByRole("button", { name: "重新登录" })).toBeVisible();

  await user.click(screen.getByRole("button", { name: "刷新额度" }));
  await waitFor(() =>
    expect(refreshSpy).toHaveBeenCalledWith(
      expect.objectContaining({ path: { account: "mga_sub" } }),
    ),
  );
});

it("scopes deleteAccount route-group invalidations via catalogRouteFilters and preserves immutable revision details", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.modelGateway, "listAccounts").mockResolvedValue({ items: [ACCOUNT] });
  vi.spyOn(api.modelGateway, "deleteAccount").mockResolvedValue(undefined as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  client.setQueryData(modelGatewayKeys.routeGroup("acme", "mrg_hit"), {
    id: "mrg_hit",
    managed_mode: "manual",
    members: [{ provider_id: NATIVE.id }],
  });
  client.setQueryData(modelGatewayKeys.routeGroup("acme", "mrg_other"), {
    id: "mrg_other",
    managed_mode: "manual",
    members: [{ provider_id: "mgw_other" }],
  });
  client.setQueryData([...modelGatewayKeys.revisions("acme", "mrg_hit"), "page", ""], {
    items: [],
  });
  client.setQueryData([...modelGatewayKeys.revisions("acme", "mrg_hit"), "detail", "rev_1"], {
    id: "rev_1",
  });

  render(
    <QueryClientProvider client={client}>
      <AccountsTable tenant="acme" provider={NATIVE} />
    </QueryClientProvider>,
  );

  await user.click(await screen.findByRole("button", { name: "删除" }));
  const confirm = within(await screen.findByRole("alertdialog"));
  await user.click(confirm.getByRole("button", { name: "删除" }));

  await waitFor(() =>
    expect(
      client.getQueryState(modelGatewayKeys.routeGroup("acme", "mrg_hit"))?.isInvalidated,
    ).toBe(true),
  );
  expect(
    client.getQueryState(modelGatewayKeys.routeGroup("acme", "mrg_other"))?.isInvalidated,
  ).toBe(false);
  expect(
    client.getQueryState([...modelGatewayKeys.revisions("acme", "mrg_hit"), "page", ""])
      ?.isInvalidated,
  ).toBe(true);
  expect(
    client.getQueryState([...modelGatewayKeys.revisions("acme", "mrg_hit"), "detail", "rev_1"])
      ?.isInvalidated,
  ).toBe(false);
});
