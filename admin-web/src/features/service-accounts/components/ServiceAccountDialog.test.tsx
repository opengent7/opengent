import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api, ApiError } from "~/api/client";
import { ServiceAccountDialog } from "~/features/service-accounts/components/ServiceAccountDialog";

type Account = components["schemas"]["ServiceAccount"];
type Project = Awaited<ReturnType<typeof api.projects.list>>["items"][number];

afterEach(() => vi.restoreAllMocks());

const TENANT_HEADER = { "X-OpenGent-Tenant": "acme" };
const PROJECTS = [
  { id: "prj_web", name: "Web" },
  { id: "prj_api", name: "API" },
] as Project[];

const account = (over: Partial<Account>): Account => ({
  id: "sa_ci",
  name: "ci-bot",
  description: "CI",
  role: "tenant_admin",
  project_ids: [],
  scopes: ["read"],
  status: "active",
  key_count: 0,
  created_at: "2026-10-01T08:00:00Z",
  updated_at: "2026-10-01T08:00:00Z",
  ...over,
});

function setup(
  existing?: Account,
  opts: { projectsError?: ApiError; projectsList?: Project[] } = {},
) {
  const projects = vi
    .spyOn(api.projects, "list")
    .mockResolvedValue({ items: opts.projectsList ?? PROJECTS });
  if (opts.projectsError) projects.mockRejectedValueOnce(opts.projectsError);
  const create = vi
    .spyOn(api.serviceAccounts, "create")
    .mockImplementation(async ({ body }) => account({ ...body, id: "sa_new" }));
  const update = vi
    .spyOn(api.serviceAccounts, "update")
    .mockImplementation(async ({ body }) => account({ ...existing, ...body }));
  const onClose = vi.fn();
  const onSaved = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <ServiceAccountDialog tenant="acme" account={existing} onClose={onClose} onSaved={onSaved} />
    </QueryClientProvider>,
  );
  return { projects, create, update, onClose, onSaved };
}

it("requires a name and at least one permission scope", async () => {
  const user = userEvent.setup();
  const { create, onClose } = setup();

  await user.click(screen.getByRole("checkbox", { name: "读取" }));
  await user.click(screen.getByRole("button", { name: "创建服务账号" }));
  expect(await screen.findByText("请输入 1–100 个字符的名称。")).toBeVisible();
  expect(screen.getByText("请选择至少一个权限范围。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();
  expect(onClose).not.toHaveBeenCalled();
});

it("requires a project for project roles and sends the selected projects", async () => {
  const user = userEvent.setup();
  const { create, onClose, onSaved } = setup();

  await fillInput(user, screen.getByLabelText("名称"), "  deploy-bot ");
  expect(screen.queryByRole("checkbox", { name: "Web" })).not.toBeInTheDocument();
  await user.click(screen.getByRole("combobox", { name: "角色" }));
  await user.click(await screen.findByRole("option", { name: "项目管理员" }));
  await user.click(screen.getByRole("button", { name: "创建服务账号" }));
  expect(await screen.findByText("请选择至少一个项目。")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await user.click(await screen.findByRole("checkbox", { name: "API" }));
  await user.click(screen.getByRole("checkbox", { name: "写入" }));
  await user.click(screen.getByRole("button", { name: "创建服务账号" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledExactlyOnceWith({
      headers: TENANT_HEADER,
      body: {
        name: "deploy-bot",
        description: "",
        role: "project_admin",
        project_ids: ["prj_api"],
        scopes: ["read", "write"],
      },
    }),
  );
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
  expect(onSaved).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: "sa_new" }));
});

it("filters projects without submitting the form when Enter is pressed in the search box", async () => {
  const user = userEvent.setup();
  const { create } = setup();

  await fillInput(user, screen.getByLabelText("名称"), "deploy-bot");
  await user.click(screen.getByRole("combobox", { name: "角色" }));
  await user.click(await screen.findByRole("option", { name: "项目管理员" }));
  const search = await screen.findByRole("textbox", { name: "搜索项目…" });
  await user.type(search, "api{Enter}");
  expect(screen.getByRole("checkbox", { name: "API" })).toBeVisible();
  expect(screen.queryByRole("checkbox", { name: "Web" })).not.toBeInTheDocument();
  expect(create).not.toHaveBeenCalled();
});

it("drops the project list when an account becomes a tenant administrator", async () => {
  const user = userEvent.setup();
  const existing = account({
    role: "project_member",
    project_ids: ["prj_web"],
    scopes: ["read", "write"],
  });
  const { update, create } = setup(existing);

  expect(screen.getByLabelText("名称")).toHaveValue("ci-bot");
  expect(await screen.findByRole("checkbox", { name: "Web" })).toBeChecked();
  expect(screen.getByRole("checkbox", { name: "API" })).not.toBeChecked();
  await user.click(screen.getByRole("combobox", { name: "角色" }));
  await user.click(await screen.findByRole("option", { name: "租户管理员" }));
  await user.click(screen.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(update).toHaveBeenCalledExactlyOnceWith({
      path: { service_account: "sa_ci" },
      headers: TENANT_HEADER,
      body: {
        name: "ci-bot",
        description: "CI",
        role: "tenant_admin",
        project_ids: [],
        scopes: ["read", "write"],
      },
    }),
  );
  expect(create).not.toHaveBeenCalled();
});

it("blocks saving a project role until the project list has loaded", async () => {
  const user = userEvent.setup();
  const { projects, update } = setup(account({ role: "project_admin", project_ids: ["prj_web"] }), {
    projectsError: new ApiError(500, "INTERNAL", "Untranslated server error", {}, "req_projects"),
  });

  expect(await screen.findByRole("alert")).toHaveTextContent("req_projects");
  expect(screen.queryByText("Untranslated server error")).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "保存" })).toBeDisabled();

  await user.click(screen.getByRole("button", { name: "重试" }));
  expect(await screen.findByRole("checkbox", { name: "Web" })).toBeChecked();
  expect(projects).toHaveBeenCalledTimes(2);
  await user.click(screen.getByRole("button", { name: "保存" }));
  await waitFor(() =>
    expect(update).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        body: expect.objectContaining({ role: "project_admin", project_ids: ["prj_web"] }),
      }),
    ),
  );
});

it("keeps the dialog open and reports the error when saving fails", async () => {
  const user = userEvent.setup();
  const { create, onClose, onSaved } = setup();
  create.mockRejectedValue(new ApiError(409, "CONFLICT", "duplicate", {}, "req_dup"));

  await fillInput(user, screen.getByLabelText("名称"), "ci-bot");
  await user.click(screen.getByRole("button", { name: "创建服务账号" }));
  await waitFor(() => expect(create).toHaveBeenCalledOnce());
  await waitFor(() => expect(screen.getByRole("button", { name: "创建服务账号" })).toBeEnabled());
  expect(onClose).not.toHaveBeenCalled();
  expect(onSaved).not.toHaveBeenCalled();
  expect(screen.getByLabelText("名称")).toHaveValue("ci-bot");
});

it("does not fetch projects when creating or editing a tenant_admin account, and fetches on demand when switching to a project role", async () => {
  const user = userEvent.setup();
  const { projects } = setup();
  expect(projects).not.toHaveBeenCalled();

  await user.click(screen.getByRole("combobox", { name: "角色" }));
  await user.click(await screen.findByRole("option", { name: "项目管理员" }));
  expect(await screen.findByRole("checkbox", { name: "Web" })).toBeVisible();
  expect(projects).toHaveBeenCalledTimes(1);
});

it("does not fetch projects when editing an existing tenant_admin account", () => {
  const { projects } = setup(account({ role: "tenant_admin", project_ids: [] }));
  expect(projects).not.toHaveBeenCalled();
});

it("retains assigned archived projects while hiding unassigned archived projects", async () => {
  const projectsList = [
    { id: "prj_active", name: "Active", status: "active" },
    { id: "prj_arch_assigned", name: "Archived Assigned", status: "archived" },
    { id: "prj_arch_unassigned", name: "Archived Unassigned", status: "archived" },
  ] as Project[];

  setup(account({ role: "project_admin", project_ids: ["prj_arch_assigned"] }), { projectsList });

  expect(await screen.findByRole("checkbox", { name: "Active" })).not.toBeChecked();
  expect(screen.getByRole("checkbox", { name: "Archived Assigned" })).toBeChecked();
  expect(screen.queryByRole("checkbox", { name: "Archived Unassigned" })).not.toBeInTheDocument();
});
