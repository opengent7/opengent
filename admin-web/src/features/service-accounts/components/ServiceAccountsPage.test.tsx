import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api, ApiError } from "~/api/client";
import { serviceAccountKeys } from "~/features/service-accounts/api";
import { ServiceAccountsPage } from "~/features/service-accounts/components/ServiceAccountsPage";
import { setLocale } from "~/i18n";
import { Profile, trackSearchRenders } from "~/test/searchRenders";

type Account = components["schemas"]["ServiceAccount"];
type Project = Awaited<ReturnType<typeof api.projects.list>>["items"][number];

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));

afterEach(async () => {
  vi.restoreAllMocks();
  await setLocale("zh-CN", false);
});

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

function setup(
  accounts: Account[],
  opts: { listError?: ApiError; projects?: Project[]; profile?: boolean } = {},
) {
  let items = accounts;
  const list = vi.spyOn(api.serviceAccounts, "list").mockImplementation(async () => ({ items }));
  if (opts.listError) list.mockRejectedValueOnce(opts.listError);
  const projectsList = vi.spyOn(api.projects, "list").mockResolvedValue({
    items: opts.projects ?? PROJECTS,
  });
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
  const page = <ServiceAccountsPage tenant="acme" />;
  render(
    <QueryClientProvider client={client}>
      {opts.profile ? <Profile>{page}</Profile> : page}
    </QueryClientProvider>,
  );
  return { list, update, projectsList, client };
}

const rowOf = async (name: string) =>
  (await screen.findByRole("button", { name }, { timeout: 5000 })).closest(
    "tr",
  ) as HTMLTableRowElement;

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
  const nameInput = await screen.findByLabelText("名称");
  const dialog = screen.getByRole("dialog");
  await fillInput(user, nameInput, "release-bot");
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

it("filters service accounts by name, id, description, and localized role via cached haystacks", async () => {
  const user = userEvent.setup();
  setup([
    account({
      id: "sa_deploy",
      name: "deploy-bot",
      description: "Nightly release runner",
      role: "tenant_admin",
    }),
    account({
      id: "sa_audit",
      name: "compliance-bot",
      description: "Read-only observer",
      role: "project_admin",
    }),
  ]);

  expect(await screen.findByRole("button", { name: "deploy-bot" })).toBeVisible();
  expect(screen.getByRole("button", { name: "compliance-bot" })).toBeVisible();

  const search = screen.getByLabelText("按名称、描述或角色搜索…");
  await fillInput(user, search, "Nightly");
  await waitFor(() => {
    expect(screen.getByRole("button", { name: "deploy-bot" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "compliance-bot" })).not.toBeInTheDocument();
  });

  await user.clear(search);
  await fillInput(user, search, "项目管理员");
  await waitFor(() => {
    expect(screen.getByRole("button", { name: "compliance-bot" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "deploy-bot" })).not.toBeInTheDocument();
  });

  await user.clear(search);
  await fillInput(user, search, "sa_deploy");
  await waitFor(() => {
    expect(screen.getByRole("button", { name: "deploy-bot" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "compliance-bot" })).not.toBeInTheDocument();
  });

  await user.click(screen.getByRole("button", { name: "重置筛选" }));
  await waitFor(() => {
    expect(screen.getByRole("button", { name: "deploy-bot" })).toBeVisible();
    expect(screen.getByRole("button", { name: "compliance-bot" })).toBeVisible();
  });

  await setLocale("en-US", false);
  const enSearch = await screen.findByLabelText("Search by name, description, or role…");
  await fillInput(user, enSearch, "Project admin");
  await waitFor(() => {
    expect(screen.getByRole("button", { name: "compliance-bot" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "deploy-bot" })).not.toBeInTheDocument();
  });

  await user.clear(enSearch);
  await fillInput(user, enSearch, "项目管理员");
  await waitFor(() => {
    expect(screen.queryByRole("button", { name: "compliance-bot" })).not.toBeInTheDocument();
  });

  await setLocale("zh-CN", false);
  await waitFor(() => {
    expect(screen.getByRole("button", { name: "compliance-bot" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "deploy-bot" })).not.toBeInTheDocument();
  });
});

it.each([
  { count: 0, expectedOverflow: null },
  { count: 1, expectedOverflow: null },
  { count: 3, expectedOverflow: null },
  { count: 4, expectedOverflow: "+1" },
  { count: 1000, expectedOverflow: "+997" },
])(
  "caps service account project badges at 3 with overflow badge for $count projects",
  async ({ count, expectedOverflow }) => {
    const projectIds = Array.from({ length: count }, (_, i) => `prj_${i}`);
    const projects = projectIds.map((id, i) => ({ id, name: `Proj ${i}` }) as Project);
    setup(
      [
        account({
          id: `sa_${count}`,
          name: `sa-bulk-${count}`,
          role: "project_member",
          project_ids: projectIds,
        }),
      ],
      { projects },
    );

    const row = await rowOf(`sa-bulk-${count}`);
    const projectsCell = within(row).getAllByRole("cell")[2]!;

    if (count === 0) {
      expect(within(projectsCell).getByText("—")).toBeVisible();
      expect(projectsCell.querySelectorAll('[data-slot="badge"]')).toHaveLength(0);
      return;
    }

    expect(await within(projectsCell).findByText("Proj 0")).toBeVisible();
    const badges = projectsCell.querySelectorAll('[data-slot="badge"]');
    if (expectedOverflow === null) {
      expect(badges).toHaveLength(count);
      expect(within(projectsCell).queryByText(/^\+/)).toBeNull();
    } else {
      expect(badges).toHaveLength(4);
      const overflow = within(projectsCell).getByText(expectedOverflow);
      expect(overflow).toBeVisible();
      expect(overflow.getAttribute("title")).toContain("Proj 3");
      if (count === 1000) {
        expect(overflow.getAttribute("title")).toContain("+977");
      }
    }
  },
);

it("skips tenantProjectsQuery when no service account needs project names and narrows status toggle invalidation", async () => {
  const user = userEvent.setup();
  const { projectsList, client } = setup([
    account({ id: "sa_admin", name: "admin-bot", role: "tenant_admin", project_ids: ["prj_web"] }),
    account({ id: "sa_empty", name: "empty-bot", role: "project_member", project_ids: [] }),
  ]);

  expect(await screen.findByRole("button", { name: "admin-bot" })).toBeVisible();
  expect(projectsList).not.toHaveBeenCalled();

  const keysKey = serviceAccountKeys.keys("acme", "sa_admin");
  const otherDetailKey = serviceAccountKeys.detail("acme", "sa_empty");
  client.setQueryData(keysKey, { items: [] });
  client.setQueryData(otherDetailKey, account({ id: "sa_empty", name: "empty-bot" }));

  await user.click(within(await rowOf("admin-bot")).getByRole("button", { name: "停用" }));
  const dialog = await screen.findByRole("alertdialog");
  await user.click(within(dialog).getByRole("button", { name: "停用" }));
  await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());

  expect(client.getQueryState(keysKey)?.isInvalidated).toBe(false);
  expect(client.getQueryState(otherDetailKey)?.isInvalidated).toBe(false);
});

it("isolates six keystrokes from service account table rows", async () => {
  const checkSearchRenders = trackSearchRenders();
  setup([account({ id: "sa_1", name: "alpha-bot" })], { profile: true });
  await rowOf("alpha-bot");
  checkSearchRenders();
});
