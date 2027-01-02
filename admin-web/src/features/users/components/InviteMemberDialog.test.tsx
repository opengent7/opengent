import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api, ApiError } from "~/api/client";
import { toast } from "~/components/ui/toast";
import { projectKeys } from "~/features/projects/api";
import { tenantKeys } from "~/features/tenants/api";
import { userKeys } from "~/features/users/api";
import { InviteMemberDialog } from "~/features/users/components/InviteMemberDialog";

type Project = Awaited<ReturnType<typeof api.projects.list>>["items"][number];
type InviteResult = Awaited<ReturnType<typeof api.members.inviteTenant>>;

afterEach(() => vi.restoreAllMocks());

const PROJECTS = [
  { id: "prj_web", name: "Web", status: "active" },
  { id: "prj_old", name: "Legacy", status: "archived" },
] as Project[];

function setup(result: InviteResult = { status: "joined", email_sent: false }, open = true) {
  const projects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: PROJECTS });
  const invite = vi.spyOn(api.members, "inviteTenant").mockResolvedValue(result);
  const add = vi.spyOn(toast, "add");
  const onOpenChange = vi.fn();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const invalidate = vi.spyOn(client, "invalidateQueries");
  render(
    <QueryClientProvider client={client}>
      <InviteMemberDialog tenant="acme" open={open} onOpenChange={onOpenChange} />
    </QueryClientProvider>,
  );
  return { projects, invite, add, onOpenChange, invalidate, client };
}

it("does not load projects while closed or open until project assignment is expanded", async () => {
  const { projects } = setup(undefined, false);
  expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  expect(projects).not.toHaveBeenCalled();

  const user = userEvent.setup();
  const opened = setup(undefined, true);
  expect(screen.getByRole("dialog")).toBeVisible();
  expect(opened.projects).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "加入项目" }));
  expect(await screen.findByRole("checkbox", { name: "Web" })).toBeVisible();
  expect(opened.projects).toHaveBeenCalledTimes(1);
});

it("rejects an invalid e-mail address without calling the API", async () => {
  const user = userEvent.setup();
  const { invite, onOpenChange } = setup();

  await fillInput(user, screen.getByLabelText("邮箱"), "not-an-email");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));
  expect(await screen.findByText("请输入有效的邮箱地址")).toBeVisible();
  expect(screen.getByLabelText("邮箱")).toHaveAttribute("aria-invalid", "true");
  expect(invite).not.toHaveBeenCalled();
  expect(onOpenChange).not.toHaveBeenCalled();
});

it("adds a registered account to the selected active projects and closes", async () => {
  const user = userEvent.setup();
  const { invite, add, onOpenChange, invalidate } = setup({ status: "joined", email_sent: false });

  expect(screen.getByText(/使用所属项目中的实例/)).toBeVisible();
  await user.click(screen.getByRole("combobox", { name: "租户角色" }));
  await user.click(await screen.findByRole("option", { name: "审计员" }));
  expect(screen.getByText("只读查看本租户的审计日志。")).toBeVisible();

  await user.click(screen.getByRole("button", { name: "加入项目" }));
  await user.click(await screen.findByRole("checkbox", { name: "Web" }));
  expect(screen.queryByRole("checkbox", { name: "Legacy" })).not.toBeInTheDocument();
  await fillInput(user, screen.getByLabelText("邮箱"), "dave@example.com");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));

  await waitFor(() =>
    expect(invite).toHaveBeenCalledExactlyOnceWith({
      path: { tenant: "acme" },
      body: { email: "dave@example.com", role: "auditor", project_ids: ["prj_web"] },
    }),
  );
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledExactlyOnceWith(false));
  expect(add).toHaveBeenCalledExactlyOnceWith({ type: "success", title: "已加入租户" });
  expect(invalidate).toHaveBeenCalledWith({ queryKey: userKeys.members("acme") });
  expect(invalidate).toHaveBeenCalledWith({ queryKey: userKeys.invitations("acme") });
  expect(invalidate).toHaveBeenCalledWith({ queryKey: projectKeys.list("acme"), exact: true });
  expect(invalidate).toHaveBeenCalledWith({
    queryKey: tenantKeys.activeProjectWithMemberProbe("acme"),
    exact: true,
  });
  expect(invalidate).toHaveBeenCalledWith({
    queryKey: projectKeys.detail("acme", "prj_web"),
    exact: true,
  });
  expect(invalidate).toHaveBeenCalledWith({ queryKey: projectKeys.members("acme", "prj_web") });
});

it("invalidates the checklist probe and target project queries without invalidating unrelated project sub-queries on join", async () => {
  const user = userEvent.setup();
  const { client, onOpenChange } = setup({ status: "joined", email_sent: false });
  client.setQueryData(tenantKeys.activeProjectWithMemberProbe("acme"), false);
  client.setQueryData(projectKeys.detail("acme", "prj_web"), { id: "prj_web" });
  client.setQueryData([...projectKeys.members("acme", "prj_web"), "page", "", ""], { items: [] });
  client.setQueryData(projectKeys.llmBudget("acme", "prj_web"), {});
  client.setQueryData(projectKeys.detail("acme", "prj_other"), { id: "prj_other" });
  client.setQueryData([...projectKeys.members("acme", "prj_other"), "page", "", ""], {
    items: [],
  });

  await user.click(screen.getByRole("button", { name: "加入项目" }));
  await user.click(await screen.findByRole("checkbox", { name: "Web" }));
  await fillInput(user, screen.getByLabelText("邮箱"), "dave@example.com");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledExactlyOnceWith(false));

  expect(client.getQueryState(tenantKeys.activeProjectWithMemberProbe("acme"))?.isInvalidated).toBe(
    true,
  );
  expect(client.getQueryState(projectKeys.detail("acme", "prj_web"))?.isInvalidated).toBe(true);
  expect(
    client.getQueryState([...projectKeys.members("acme", "prj_web"), "page", "", ""])
      ?.isInvalidated,
  ).toBe(true);
  expect(client.getQueryState(projectKeys.llmBudget("acme", "prj_web"))?.isInvalidated).toBe(false);
  expect(client.getQueryState(projectKeys.detail("acme", "prj_other"))?.isInvalidated).toBe(false);
  expect(
    client.getQueryState([...projectKeys.members("acme", "prj_other"), "page", "", ""])
      ?.isInvalidated,
  ).toBe(false);
});

it("skips project and probe invalidation when a joined member has no selected projects", async () => {
  const user = userEvent.setup();
  const { client, invalidate, onOpenChange } = setup({ status: "joined", email_sent: false });
  client.setQueryData(tenantKeys.activeProjectWithMemberProbe("acme"), false);

  await fillInput(user, screen.getByLabelText("邮箱"), "dave@example.com");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledExactlyOnceWith(false));

  expect(invalidate).toHaveBeenCalledTimes(2);
  expect(invalidate).toHaveBeenCalledWith({ queryKey: userKeys.members("acme") });
  expect(invalidate).toHaveBeenCalledWith({ queryKey: userKeys.invitations("acme") });
  expect(client.getQueryState(tenantKeys.activeProjectWithMemberProbe("acme"))?.isInvalidated).toBe(
    false,
  );
});

it("skips project and probe invalidation when status is invited even if projects were selected", async () => {
  const user = userEvent.setup();
  const { client, invalidate, onOpenChange } = setup({ status: "invited", email_sent: true });
  client.setQueryData(tenantKeys.activeProjectWithMemberProbe("acme"), false);

  await user.click(screen.getByRole("button", { name: "加入项目" }));
  await user.click(await screen.findByRole("checkbox", { name: "Web" }));
  await fillInput(user, screen.getByLabelText("邮箱"), "dave@example.com");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledExactlyOnceWith(false));

  expect(invalidate).toHaveBeenCalledTimes(2);
  expect(invalidate).toHaveBeenCalledWith({ queryKey: userKeys.members("acme") });
  expect(invalidate).toHaveBeenCalledWith({ queryKey: userKeys.invitations("acme") });
  expect(client.getQueryState(tenantKeys.activeProjectWithMemberProbe("acme"))?.isInvalidated).toBe(
    false,
  );
});

it("confirms an invitation that was e-mailed", async () => {
  const user = userEvent.setup();
  const { add, onOpenChange } = setup({ status: "invited", email_sent: true });

  await fillInput(user, screen.getByLabelText("邮箱"), "dave@example.com");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledExactlyOnceWith(false));
  expect(add).toHaveBeenCalledExactlyOnceWith({ type: "success", title: "邀请已创建" });
});

it("stays open to warn that the invitation e-mail was not delivered", async () => {
  const user = userEvent.setup();
  const { add, onOpenChange } = setup({ status: "invited", email_sent: false });

  await fillInput(user, screen.getByLabelText("邮箱"), "dave@example.com");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));

  expect(await screen.findByRole("alert")).toHaveTextContent("邀请邮件未发出");
  expect(screen.getByRole("alert")).toHaveTextContent("请检查邮件服务后撤销并重新邀请。");
  expect(add).not.toHaveBeenCalled();
  expect(onOpenChange).not.toHaveBeenCalled();
  expect(screen.queryByLabelText("邮箱")).not.toBeInTheDocument();

  await user.click(screen.getByRole("button", { name: "完成" }));
  expect(onOpenChange).toHaveBeenCalledExactlyOnceWith(false);
  expect(await screen.findByLabelText("邮箱")).toHaveValue("");
});

it("keeps the form open with its values when the invitation fails", async () => {
  const user = userEvent.setup();
  const { invite, add, onOpenChange } = setup();
  invite.mockRejectedValue(
    new ApiError(409, "CONFLICT", "Untranslated server error", {}, "req_invite"),
  );

  await fillInput(user, screen.getByLabelText("邮箱"), "dave@example.com");
  await user.click(screen.getByRole("button", { name: "发送邀请" }));
  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("请求 ID：req_invite");
  expect(alert).not.toHaveTextContent("Untranslated server error");
  expect(add).not.toHaveBeenCalled();
  expect(onOpenChange).not.toHaveBeenCalled();
  expect(screen.getByLabelText("邮箱")).toHaveValue("dave@example.com");
  await waitFor(() => expect(screen.getByRole("button", { name: "发送邀请" })).toBeEnabled());
});
