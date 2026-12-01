import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import type { InstanceAction } from "~/features/instances/actions";
import { useInstanceActionUI } from "~/features/instances/useInstanceActionUI";

beforeAll(() => {
  // 转移对话框的成员搜索列表（cmdk）依赖 ResizeObserver，jsdom 没有。
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  Element.prototype.scrollIntoView ??= () => {};
});

const mocks = vi.hoisted(() => ({ run: vi.fn() }));

vi.mock("~/features/instances/useInstanceAction", () => ({
  useInstanceAction: () => mocks.run,
}));

type Instance = components["schemas"]["Instance"];

const INSTANCE: Instance = {
  id: "ins_test",
  project_id: "prj_test",
  owner_id: "usr_owner",
  name: "dev-box",
  environment_id: "ea59a095-3a71-56f1-bba3-3f5fb120672c",
  environment_id_status: "confirming",
  environment_id_pending: true,
  state: "stopped",
  desired_state: "stopped",
  instance_class: "standard",
  resources: { cpu_millis: 2000, memory_bytes: 4_294_967_296, disk_bytes: 42_949_672_960 },
  runtime_version_id: "rtv_test",
  status_reason: "",
  status_message: "",
  pinned: false,
  created_at: "2026-10-19T08:00:00Z",
  updated_at: "2026-10-19T08:00:00Z",
};

function Harness() {
  const { request, dialog } = useInstanceActionUI("acme");
  const open = (action: InstanceAction) => request(action, INSTANCE);

  return (
    <>
      <Button onClick={() => open("archive")}>打开归档</Button>
      <Button onClick={() => open("transfer")}>打开转移</Button>
      {dialog}
    </>
  );
}

function setup() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  mocks.run.mockReset();
  mocks.run.mockResolvedValue(undefined);
});

afterEach(() => vi.restoreAllMocks());

describe("useInstanceActionUI reclaim dialogs", () => {
  it("requires and trims the archive reason before submitting", async () => {
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开归档" }));
    const dialog = screen.getByRole("dialog", { name: "归档实例？" });
    expect(within(dialog).getByText(/快照/)).toHaveTextContent(/保留期/);
    const reason = within(dialog).getByRole("textbox", { name: "归档原因" });
    const submit = within(dialog).getByRole("button", { name: "归档" });

    await user.click(submit);
    expect(await within(dialog).findByText("请输入归档原因")).toBeVisible();
    expect(mocks.run).not.toHaveBeenCalled();

    await user.type(reason, "   ");
    await user.click(submit);
    expect(await within(dialog).findByText("请输入归档原因")).toBeVisible();
    expect(mocks.run).not.toHaveBeenCalled();

    fireEvent.change(reason, { target: { value: "a".repeat(501) } });
    await user.click(submit);
    expect(await within(dialog).findByText("归档原因不能超过 500 个字符")).toBeVisible();
    expect(mocks.run).not.toHaveBeenCalled();

    await user.clear(reason);
    await user.type(reason, "  到期回收  ");
    await user.click(submit);

    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("archive", INSTANCE, { reason: "到期回收" }),
    );
  });

  it("loads project members, excludes the current owner, and submits the new owner", async () => {
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [
        {
          user_id: "usr_owner",
          email: "owner@example.com",
          name: "当前所有者",
          role: "project_admin",
          added_at: "2026-10-18T08:00:00Z",
        },
        {
          user_id: "usr_new",
          email: "new@example.com",
          name: "新所有者",
          role: "project_member",
          added_at: "2026-10-18T09:00:00Z",
        },
      ],
    });
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开转移" }));
    const dialog = screen.getByRole("dialog", { name: "转移实例？" });
    const submit = within(dialog).getByRole("button", { name: "转移所有者" });
    expect(submit).toBeDisabled();

    const owner = await within(dialog).findByRole("combobox", { name: "新所有者" });
    expect(owner).toHaveTextContent("选择项目成员");
    await user.click(owner);
    const option = await screen.findByRole("option", { name: /新所有者.*new@example\.com/ });
    expect(screen.queryByRole("option", { name: /当前所有者/ })).not.toBeInTheDocument();
    await user.click(option);
    expect(submit).toBeEnabled();
    await user.click(submit);

    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("transfer", INSTANCE, { ownerId: "usr_new" }),
    );
  });

  it("shows an empty state when no other project member can receive the instance", async () => {
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [
        {
          user_id: "usr_owner",
          email: "owner@example.com",
          name: "当前所有者",
          role: "project_admin",
          added_at: "2026-10-18T08:00:00Z",
        },
      ],
    });
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开转移" }));
    expect(await screen.findByText("暂无可接收此实例的项目成员")).toBeVisible();
    expect(screen.getByRole("button", { name: "转移所有者" })).toBeDisabled();
  });
});
