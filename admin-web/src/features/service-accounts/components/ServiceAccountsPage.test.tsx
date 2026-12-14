import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { ServiceAccountsPage } from "~/features/service-accounts/components/ServiceAccountsPage";

type Account = components["schemas"]["ServiceAccount"];
type Project = Awaited<ReturnType<typeof api.projects.list>>["items"][number];

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));

afterEach(() => vi.restoreAllMocks());

const TENANT_HEADER = { "X-OpenGent-Tenant": "acme" };

const account = (over: Partial<Account>): Account => ({
  id: "sa_ci",
  name: "ci-bot",
  description: "",
  role: "tenant_admin",
  project_ids: [],
  scopes: ["read"],
  status: "active",
  key_count: 0,
  created_at: "2026-10-01T08:00:00Z",
  updated_at: "2026-10-01T08:00:00Z",
  ...over,
});

const PROJECTS = [{ id: "prj_web", name: "Web" }] as Project[];

function setup(accounts: Account[], opts: { listError?: ApiError } = {}) {
  let items = accounts;
  const list = vi.spyOn(api.serviceAccounts, "list").mockImplementation(async () => ({ items }));
  if (opts.listError) list.mockRejectedValueOnce(opts.listError);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: PROJECTS });
  const update = vi
    .spyOn(api.serviceAccounts, "update")
    .mockImplementation(async ({ path, body }) => {
      const next = { ...items.find((a) => a.id === path.service_account)!, ...body } as Account;
      items = items.map((a) => (a.id === next.id ? next : a));
      return next;
    });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ServiceAccountsPage tenant="acme" />
    </QueryClientProvider>,
  );
  return { list, update };
}

const rowOf = async (name: string) =>
  (await screen.findByRole("button", { name })).closest("tr") as HTMLTableRowElement;

it("lists accounts with their project scope, permissions and usage", async () => {
  const { list } = setup([
    account({ id: "sa_admin", name: "ci-bot", scopes: ["read", "write"], key_count: 2 }),
    account({
      id: "sa_proj",
      name: "deploy-bot",
      role: "project_member",
      project_ids: ["prj_web", "prj_gone"],
      created_by: "alice@example.com",
      status: "disabled",
    }),
  ]);

  const admin = within(await rowOf("ci-bot"));
  expect(list).toHaveBeenCalledWith(expect.objectContaining({ headers: TENANT_HEADER }));
  expect(admin.getByText("租户管理员")).toBeVisible();
  expect(admin.getByText("全部项目")).toBeVisible();
  expect(admin.getByText("读取、写入")).toBeVisible();
  expect(admin.getByText("从未使用")).toBeVisible();
  expect(admin.getByText("未知")).toBeVisible();
  expect(admin.getByText("正常")).toBeVisible();

  const project = within(await rowOf("deploy-bot"));
  expect(project.getByText("项目成员")).toBeVisible();
  expect(project.getByText("Web")).toBeVisible();
  expect(project.getByText("prj_gone")).toBeVisible();
  expect(project.queryByText("全部项目")).not.toBeInTheDocument();
  expect(project.getByText("alice@example.com")).toBeVisible();
  expect(project.getByText("已停用")).toBeVisible();
});

it("asks for confirmation before disabling an account and enables one directly", async () => {
  const user = userEvent.setup();
  const { update } = setup([
    account({ id: "sa_on", name: "ci-bot" }),
    account({ id: "sa_off", name: "old-bot", status: "disabled" }),
  ]);

  await user.click(within(await rowOf("ci-bot")).getByRole("button", { name: "停用" }));
  const dialog = await screen.findByRole("alertdialog");
  expect(dialog).toHaveTextContent("确定停用 ci-bot？");
  expect(update).not.toHaveBeenCalled();
  await user.click(within(dialog).getByRole("button", { name: "停用" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledExactlyOnceWith({
      path: { service_account: "sa_on" },
      body: { status: "disabled" },
      headers: TENANT_HEADER,
    }),
  );
  await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());

  await user.click(within(await rowOf("old-bot")).getByRole("button", { name: "启用" }));
  await waitFor(() =>
    expect(update).toHaveBeenLastCalledWith({
      path: { service_account: "sa_off" },
      body: { status: "active" },
      headers: TENANT_HEADER,
    }),
  );
  expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
});

it("keeps the confirmation open when disabling fails", async () => {
  const user = userEvent.setup();
  const { update } = setup([account({ id: "sa_on", name: "ci-bot" })]);
  update.mockRejectedValue(new ApiError(403, "PERMISSION_DENIED", "denied", {}, "req_1"));

  await user.click(within(await rowOf("ci-bot")).getByRole("button", { name: "停用" }));
  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("button", { name: "停用" }));
  await waitFor(() => expect(update).toHaveBeenCalledOnce());
  await waitFor(() => expect(within(dialog).getByRole("button", { name: "停用" })).toBeEnabled());
  expect(screen.getByRole("alertdialog")).toBeVisible();
});

it("opens the new account's keys right after creating it", async () => {
  const user = userEvent.setup();
  setup([]);
  const created = account({ id: "sa_new", name: "release-bot" });
  const create = vi.spyOn(api.serviceAccounts, "create").mockResolvedValue(created);
  const get = vi.spyOn(api.serviceAccounts, "get").mockResolvedValue(created);
  const listKeys = vi.spyOn(api.serviceAccounts, "listKeys").mockResolvedValue({ items: [] });

  expect(await screen.findByText("暂无服务账号")).toBeVisible();
  await user.click(screen.getAllByRole("button", { name: "创建服务账号" })[0]!);
  const dialog = await screen.findByRole("dialog");
  await user.type(within(dialog).getByLabelText("名称"), "release-bot");
  await user.click(within(dialog).getByRole("button", { name: "创建服务账号" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledExactlyOnceWith({
      headers: TENANT_HEADER,
      body: {
        name: "release-bot",
        description: "",
        role: "tenant_admin",
        project_ids: [],
        scopes: ["read"],
      },
    }),
  );
  expect(await screen.findByRole("heading", { name: "release-bot" })).toBeVisible();
  expect(await screen.findByText("暂无 API Key")).toBeVisible();
  expect(get).toHaveBeenCalledWith(
    expect.objectContaining({ path: { service_account: "sa_new" }, headers: TENANT_HEADER }),
  );
  expect(listKeys).toHaveBeenCalledWith(
    expect.objectContaining({ path: { service_account: "sa_new" }, headers: TENANT_HEADER }),
  );
});

it("offers a retry when the list fails to load", async () => {
  const user = userEvent.setup();
  const { list } = setup([account({ name: "ci-bot" })], {
    listError: new ApiError(500, "INTERNAL", "Untranslated server error", {}, "req_list"),
  });

  expect(await screen.findByText("加载失败")).toBeVisible();
  expect(screen.getByText(/req_list/)).toBeVisible();
  expect(screen.queryByText("Untranslated server error")).not.toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "重试" }));
  expect(await screen.findByRole("button", { name: "ci-bot" })).toBeVisible();
  expect(list).toHaveBeenCalledTimes(2);
});

it("syncs status and search filters via onSearchChange when URL-controlled", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.serviceAccounts, "list").mockResolvedValue({
    items: [
      account({ id: "sa_1", name: "ci-bot", status: "active" }),
      account({ id: "sa_2", name: "old-bot", status: "disabled" }),
    ],
  });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: PROJECTS });
  const onSearchChange = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ServiceAccountsPage
        tenant="acme"
        search={{ status: "disabled" }}
        onSearchChange={onSearchChange}
      />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("button", { name: "old-bot" })).toBeVisible();
  expect(screen.queryByRole("button", { name: "ci-bot" })).not.toBeInTheDocument();

  await user.click(screen.getByRole("button", { name: "重置筛选" }));
  expect(onSearchChange).toHaveBeenCalledWith({ status: undefined });
});
