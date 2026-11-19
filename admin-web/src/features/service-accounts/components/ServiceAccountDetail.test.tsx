import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { ServiceAccountDetail } from "~/features/service-accounts/components/ServiceAccountDetail";

type Account = components["schemas"]["ServiceAccount"];
type Token = components["schemas"]["ApiToken"];

const mocks = vi.hoisted(() => ({ link: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, ...props }: { children?: ReactNode }) => {
    mocks.link(props);
    return <a href="/">{children}</a>;
  },
}));

afterEach(() => {
  vi.restoreAllMocks();
  mocks.link.mockReset();
});

const TENANT_HEADER = { "X-OpenGent-Tenant": "acme" };

const ACCOUNT: Account = {
  id: "sa_ci",
  name: "ci-bot",
  description: "",
  role: "tenant_admin",
  project_ids: [],
  scopes: ["read"],
  status: "active",
  key_count: 1,
  created_at: "2026-10-01T08:00:00Z",
  updated_at: "2026-10-01T08:00:00Z",
};

const KEY: Token = {
  id: "tok_1",
  name: "deploy",
  prefix: "ogk_ab",
  last4: "wxyz",
  scopes: ["read"],
  expires_at: "2027-01-01T00:00:00Z",
  created_at: "2026-10-01T08:00:00Z",
};

function setup(
  account: Account = ACCOUNT,
  keys: Token[] = [KEY],
  opts: { accountError?: ApiError } = {},
) {
  const get = vi.spyOn(api.serviceAccounts, "get").mockResolvedValue(account);
  if (opts.accountError) get.mockRejectedValueOnce(opts.accountError);
  const listKeys = vi.spyOn(api.serviceAccounts, "listKeys").mockResolvedValue({ items: keys });
  const createKey = vi
    .spyOn(api.serviceAccounts, "createKey")
    .mockResolvedValue({ ...KEY, id: "tok_2", token: "ogk_one-time-secret" });
  const revokeKey = vi.spyOn(api.serviceAccounts, "revokeKey").mockResolvedValue(undefined);
  const onClose = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ServiceAccountDetail tenant="acme" id="sa_ci" onClose={onClose} />
    </QueryClientProvider>,
  );
  return { get, listKeys, createKey, revokeKey, onClose, client };
}

it("shows keys masked and links to the account's audit trail", async () => {
  const user = userEvent.setup();
  const { get, listKeys, onClose } = setup();

  expect(await screen.findByRole("heading", { name: "ci-bot" })).toBeVisible();
  // 没有描述时用 Key 的说明代替。
  expect(screen.getByText("为系统集成生成 Key。每个 Key 仅显示一次。")).toBeVisible();
  const row = (await screen.findByText("deploy")).closest("tr")!;
  expect(within(row).getByText("ogk_ab…wxyz")).toBeVisible();
  expect(within(row).getByText("从未使用")).toBeVisible();
  expect(get).toHaveBeenCalledWith(
    expect.objectContaining({ path: { service_account: "sa_ci" }, headers: TENANT_HEADER }),
  );
  expect(listKeys).toHaveBeenCalledWith(
    expect.objectContaining({ path: { service_account: "sa_ci" }, headers: TENANT_HEADER }),
  );
  expect(screen.getByRole("link", { name: "查看审计日志" })).toBeVisible();
  expect(mocks.link).toHaveBeenCalledWith(
    expect.objectContaining({
      to: "/t/$tenantSlug/audit",
      params: { tenantSlug: "acme" },
      search: { range: "7d", actor: "sa_ci" },
    }),
  );

  await user.click(screen.getByRole("button", { name: "关闭" }));
  expect(onClose).toHaveBeenCalledOnce();
});

it("does not issue or rotate keys for a disabled account but still allows revoking", async () => {
  setup({ ...ACCOUNT, status: "disabled" });

  const row = (await screen.findByText("deploy")).closest("tr")!;
  await waitFor(() => expect(screen.getByText("已停用")).toBeVisible());
  expect(screen.getByRole("button", { name: "生成 Key" })).toBeDisabled();
  expect(within(row).getByRole("button", { name: "轮换 Key" })).toBeDisabled();
  expect(within(row).getByRole("button", { name: "吊销 Key" })).toBeEnabled();
});

it("generates a key, shows the secret once and keeps it out of the query cache", async () => {
  const user = userEvent.setup();
  const { createKey, listKeys, client } = setup(ACCOUNT, []);

  expect(await screen.findByText("暂无 API Key")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "生成 Key" }));
  await user.type(await screen.findByLabelText("名称"), "release");
  await user.click(screen.getByRole("button", { name: "创建" }));

  expect(await screen.findByDisplayValue("ogk_one-time-secret")).toHaveAttribute("readonly");
  expect(createKey).toHaveBeenCalledExactlyOnceWith({
    path: { service_account: "sa_ci" },
    headers: TENANT_HEADER,
    body: { name: "release", expires_in_days: 90 },
  });
  // Key 数量与列表都要刷新。
  await waitFor(() => expect(listKeys).toHaveBeenCalledTimes(2));
  expect(
    JSON.stringify(
      client
        .getQueryCache()
        .getAll()
        .map((q) => q.state.data),
    ),
  ).not.toContain("ogk_one-time-secret");
  expect(client.getMutationCache().getAll()).toHaveLength(0);
});

it("rotates a key with the default 24 hour overlap", async () => {
  const user = userEvent.setup();
  const { createKey } = setup();

  const row = (await screen.findByText("deploy")).closest("tr")!;
  await waitFor(() => expect(within(row).getByRole("button", { name: "轮换 Key" })).toBeEnabled());
  await user.click(within(row).getByRole("button", { name: "轮换 Key" }));
  expect(await screen.findByText("替换 deploy。旧 Key 将在并存时间内保持有效。")).toBeVisible();
  await user.type(screen.getByLabelText("名称"), "deploy-2");
  await user.click(screen.getByRole("button", { name: "创建" }));

  await waitFor(() =>
    expect(createKey).toHaveBeenCalledExactlyOnceWith({
      path: { service_account: "sa_ci" },
      headers: TENANT_HEADER,
      body: { name: "deploy-2", expires_in_days: 90, rotate_from: "tok_1", overlap_hours: 24 },
    }),
  );
});

it("revokes a key only after confirmation", async () => {
  const user = userEvent.setup();
  const { revokeKey } = setup();

  const row = (await screen.findByText("deploy")).closest("tr")!;
  await user.click(within(row).getByRole("button", { name: "吊销 Key" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("确定吊销 deploy？使用此 Key 的请求将立即失效。");
  expect(revokeKey).not.toHaveBeenCalled();
  await user.click(within(dialog).getByRole("button", { name: "吊销 Key" }));
  await waitFor(() =>
    expect(revokeKey).toHaveBeenCalledExactlyOnceWith({
      path: { service_account: "sa_ci", key: "tok_1" },
      headers: TENANT_HEADER,
    }),
  );
  await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
});

it("offers a retry when the account fails to load and keeps key issuing disabled meanwhile", async () => {
  const user = userEvent.setup();
  const { get } = setup(ACCOUNT, [KEY], {
    accountError: new ApiError(500, "INTERNAL", "Untranslated server error", {}, "req_sa"),
  });

  expect(await screen.findByRole("alert")).toHaveTextContent("req_sa");
  expect(screen.queryByText("Untranslated server error")).not.toBeInTheDocument();
  // 账号状态未知时不发新 Key。
  expect(screen.getByRole("heading", { name: "服务账号详情" })).toBeVisible();
  expect(screen.getByRole("button", { name: "生成 Key" })).toBeDisabled();

  await user.click(screen.getByRole("button", { name: "重试" }));
  expect(await screen.findByRole("heading", { name: "ci-bot" })).toBeVisible();
  expect(screen.getByRole("button", { name: "生成 Key" })).toBeEnabled();
  expect(get).toHaveBeenCalledTimes(2);
});
