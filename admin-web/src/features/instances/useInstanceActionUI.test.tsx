import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import type { InstanceAction } from "~/features/instances/actions";
import { useInstanceActionUI } from "~/features/instances/useInstanceActionUI";
import { i18n } from "~/i18n";

beforeAll(() => {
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
  target_id: "tgt_1",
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
      <Button onClick={() => open("rebuild")}>打开重建</Button>
      <Button onClick={() => request("rebuild", INSTANCE, { snapshotId: "snp_1" })}>
        打开快照重建
      </Button>
      <Button onClick={() => open("restore")}>打开恢复</Button>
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
  vi.spyOn(api.me, "get").mockResolvedValue({
    user: {
      id: "usr_admin",
      email: "admin@example.com",
      name: "当前管理员",
      is_super_admin: false,
      must_change_password: false,
    },
    tenants: [],
  });
});

afterEach(() => vi.restoreAllMocks());

describe("useInstanceActionUI reclaim dialogs", () => {
  it("requires and trims the archive reason before submitting", async () => {
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开归档" }));
    const dialog = await screen.findByRole("dialog", { name: "归档实例？" });
    expect(within(dialog).getByText(/快照/)).toHaveTextContent(/保留期/);
    const reason = within(dialog).getByRole("textbox", { name: "归档原因" });
    const submit = within(dialog).getByRole("button", { name: "归档" });

    await user.click(submit);
    expect(await within(dialog).findByText("请输入归档原因")).toBeVisible();
    expect(mocks.run).not.toHaveBeenCalled();

    await fillInput(user, reason, "   ");
    await user.click(submit);
    expect(await within(dialog).findByText("请输入归档原因")).toBeVisible();
    expect(mocks.run).not.toHaveBeenCalled();

    fireEvent.change(reason, { target: { value: "a".repeat(501) } });
    await user.click(submit);
    expect(await within(dialog).findByText("归档原因不能超过 500 个字符")).toBeVisible();
    expect(mocks.run).not.toHaveBeenCalled();

    await user.clear(reason);
    await fillInput(user, reason, "  到期回收  ");
    await user.click(submit);

    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("archive", INSTANCE, { reason: "到期回收" }),
    );
  });

  it("loads project members, excludes the current owner and acting admin, warns on active owner, and submits the new owner", async () => {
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
          user_id: "usr_admin",
          email: "admin@example.com",
          name: "当前管理员",
          role: "project_admin",
          added_at: "2026-10-18T08:30:00Z",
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
    const dialog = await screen.findByRole("dialog", { name: "转移实例？" });
    expect(await within(dialog).findByText(/原所有者仍在项目中/)).toBeVisible();
    const submit = within(dialog).getByRole("button", { name: "转移所有者" });
    expect(submit).toBeDisabled();

    const owner = await within(dialog).findByRole("combobox", { name: "新所有者" });
    expect(owner).toHaveTextContent("选择项目成员");
    await user.click(owner);
    const option = await screen.findByRole("option", { name: /新所有者.*new@example\.com/ });
    expect(screen.queryByRole("option", { name: /当前所有者/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("option", { name: /当前管理员/ })).not.toBeInTheDocument();
    await user.click(option);
    expect(submit).toBeEnabled();
    await user.click(submit);

    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("transfer", INSTANCE, { ownerId: "usr_new" }),
    );
  });

  it("shows an empty state when only the current owner and acting admin are in the project", async () => {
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
          user_id: "usr_admin",
          email: "admin@example.com",
          name: "当前管理员",
          role: "project_admin",
          added_at: "2026-10-18T08:30:00Z",
        },
      ],
    });
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开转移" }));
    expect(await screen.findByText("暂无可接收此实例的项目成员")).toBeVisible();
    expect(screen.getByRole("button", { name: "转移所有者" })).toBeDisabled();
  });

  it("shows localized AUTHZ-03 reason when transfer is rejected for an active owner", async () => {
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [
        {
          user_id: "usr_new",
          email: "new@example.com",
          name: "新所有者",
          role: "project_member",
          added_at: "2026-10-18T09:00:00Z",
        },
      ],
    });
    mocks.run.mockRejectedValueOnce(
      new OpenGentApiError(403, "PERMISSION_DENIED", "forbidden", {
        reason: "active_owner_transfer_forbidden",
      }),
    );
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开转移" }));
    const dialog = await screen.findByRole("dialog", { name: "转移实例？" });
    const owner = await within(dialog).findByRole("combobox", { name: "新所有者" });
    await user.click(owner);
    await user.click(await screen.findByRole("option", { name: /新所有者/ }));
    await user.click(within(dialog).getByRole("button", { name: "转移所有者" }));

    expect(await within(dialog).findByText(/原所有者仍是项目成员，不能转移实例/)).toBeVisible();
  });
});

describe("useInstanceActionUI rebuild and restore target selector", () => {
  const TARGETS = [
    {
      id: "tgt_1",
      name: "docker-a",
      type: "docker" as const,
      access_mode: "agent" as const,
      visibility: "tenant" as const,
      project_ids: [],
      min_sandbox_level: "standard" as const,
      labels: {},
      status: "ready" as const,
      nodes_total: 1,
      nodes_ready: 1,
      pool: false,
      created_at: "2026-10-18T08:00:00Z",
    },
    {
      id: "tgt_2",
      name: "k8s-b",
      type: "kubernetes" as const,
      access_mode: "agent" as const,
      visibility: "projects" as const,
      project_ids: ["prj_test"],
      min_sandbox_level: "standard" as const,
      labels: {},
      status: "ready" as const,
      nodes_total: 2,
      nodes_ready: 2,
      pool: false,
      created_at: "2026-10-18T08:00:00Z",
    },
    {
      id: "tgt_down",
      name: "offline-c",
      type: "ssh" as const,
      access_mode: "agent" as const,
      visibility: "tenant" as const,
      project_ids: [],
      min_sandbox_level: "standard" as const,
      labels: {},
      status: "not_ready" as const,
      nodes_total: 1,
      nodes_ready: 0,
      pool: false,
      created_at: "2026-10-18T08:00:00Z",
    },
    {
      id: "tgt_builder",
      name: "img-builder",
      type: "docker" as const,
      access_mode: "agent" as const,
      visibility: "tenant" as const,
      project_ids: [],
      min_sandbox_level: "standard" as const,
      labels: {},
      status: "ready" as const,
      nodes_total: 1,
      nodes_ready: 1,
      pool: false,
      role: "builder" as const,
      created_at: "2026-10-18T08:00:00Z",
    },
  ];

  it("keeps alertdialog role, defaults to keeping current target, and submits explicit cross-target rebuild", async () => {
    const listTargets = vi.spyOn(api.targets, "list").mockResolvedValue({ items: TARGETS });
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开快照重建" }));
    const dialog = screen.getByRole("alertdialog", { name: "重建实例？" });
    await waitFor(() =>
      expect(listTargets).toHaveBeenCalledWith(
        expect.objectContaining({ query: { project_id: "prj_test" } }),
      ),
    );
    const select = within(dialog).getByRole("combobox", { name: "机器" });
    expect(select).toHaveTextContent("保持当前机器");

    await user.click(within(dialog).getByRole("button", { name: "重建" }));
    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("rebuild", INSTANCE, { snapshotId: "snp_1" }),
    );

    await user.click(screen.getByRole("button", { name: "打开重建" }));
    const dialog2 = screen.getByRole("alertdialog", { name: "重建实例？" });
    const select2 = within(dialog2).getByRole("combobox", { name: "机器" });
    await user.click(select2);
    expect(
      await screen.findByRole("option", { name: /docker-a.*Docker 主机.*当前/ }),
    ).toBeVisible();
    expect(screen.queryByRole("option", { name: /offline-c/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("option", { name: /img-builder/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: /k8s-b.*Kubernetes \/ K3s/ }));
    await user.click(within(dialog2).getByRole("button", { name: "重建" }));
    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("rebuild", INSTANCE, { targetId: "tgt_2" }),
    );
  });

  it("resets target selection when cancelled and supports default and cross-target restore", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: TARGETS });
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开恢复" }));
    const dialog = screen.getByRole("alertdialog", { name: "恢复归档实例？" });
    const select = within(dialog).getByRole("combobox", { name: "机器" });
    expect(select).toHaveTextContent("使用原机器或自动调度");
    await user.click(select);
    await user.click(await screen.findByRole("option", { name: /k8s-b/ }));
    await user.click(within(dialog).getByRole("button", { name: "取消" }));

    await user.click(screen.getByRole("button", { name: "打开恢复" }));
    const reopened = screen.getByRole("alertdialog", { name: "恢复归档实例？" });
    expect(within(reopened).getByRole("combobox", { name: "机器" })).toHaveTextContent(
      "使用原机器或自动调度",
    );
    await user.click(within(reopened).getByRole("button", { name: "恢复归档" }));
    await waitFor(() => expect(mocks.run).toHaveBeenCalledWith("restore", INSTANCE, {}));

    await user.click(screen.getByRole("button", { name: "打开恢复" }));
    const dialog3 = screen.getByRole("alertdialog", { name: "恢复归档实例？" });
    await user.click(within(dialog3).getByRole("combobox", { name: "机器" }));
    await user.click(await screen.findByRole("option", { name: /k8s-b/ }));
    await user.click(within(dialog3).getByRole("button", { name: "恢复归档" }));
    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("restore", INSTANCE, { targetId: "tgt_2" }),
    );
  });

  it("caps and filters large target lists via OptionSelect SearchableSelect when >60 targets exist", async () => {
    const manyTargets = Array.from({ length: 120 }, (_, i) => ({
      id: `tgt_${String(i).padStart(3, "0")}`,
      name: `host-${String(i).padStart(3, "0")}`,
      type: "docker" as const,
      access_mode: "agent" as const,
      visibility: "tenant" as const,
      project_ids: [],
      min_sandbox_level: "standard" as const,
      labels: {},
      status: "ready" as const,
      nodes_total: 1,
      nodes_ready: 1,
      pool: false,
      created_at: "2026-10-18T08:00:00Z",
    }));
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: manyTargets });
    const user = userEvent.setup();
    setup();

    await user.click(screen.getByRole("button", { name: "打开重建" }));
    const dialog = screen.getByRole("alertdialog", { name: "重建实例？" });
    const combo = await within(dialog).findByRole("combobox", { name: "机器" });
    await user.click(combo);

    const listbox = await screen.findByRole("listbox", { name: "机器" });
    expect(within(listbox).getAllByRole("option")).toHaveLength(60);

    const search = screen.getByPlaceholderText("输入关键词搜索…");
    await fillInput(user, search, "host-115");
    await user.click(await within(listbox).findByRole("option", { name: /host-115/ }));
    await user.click(within(dialog).getByRole("button", { name: "重建" }));
    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("rebuild", INSTANCE, { targetId: "tgt_115" }),
    );
  });

  it("blocks rebuild and restore confirm with an inline error when a selected machine disappears or becomes unready on refresh", async () => {
    const makeManyTargets = (override115?: "remove" | "not_ready") =>
      Array.from({ length: 120 }, (_, i) => ({
        id: `tgt_${String(i).padStart(3, "0")}`,
        name: `host-${String(i).padStart(3, "0")}`,
        type: "docker" as const,
        access_mode: "agent" as const,
        visibility: "tenant" as const,
        project_ids: [],
        min_sandbox_level: "standard" as const,
        labels: {},
        status: (i === 115 && override115 === "not_ready" ? "not_ready" : "ready") as
          | "ready"
          | "not_ready",
        nodes_total: 1,
        nodes_ready: i === 115 && override115 === "not_ready" ? 0 : 1,
        pool: false,
        created_at: "2026-10-18T08:00:00Z",
      })).filter((t) => !(override115 === "remove" && t.id === "tgt_115"));

    const listTargets = vi
      .spyOn(api.targets, "list")
      .mockResolvedValue({ items: makeManyTargets() });
    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: "打开重建" }));
    const dialog = screen.getByRole("alertdialog", { name: "重建实例？" });
    const combo = await within(dialog).findByRole("combobox", { name: "机器" });
    await user.click(combo);
    const listbox = await screen.findByRole("listbox", { name: "机器" });
    await fillInput(user, screen.getByPlaceholderText("输入关键词搜索…"), "host-115");
    await user.click(await within(listbox).findByRole("option", { name: /host-115/ }));

    const confirmBtn = within(dialog).getByRole("button", { name: "重建" });
    expect(confirmBtn).toBeEnabled();

    listTargets.mockResolvedValue({ items: makeManyTargets("remove") });
    await client.invalidateQueries();

    const alert = await within(dialog).findByRole("alert");
    expect(alert).toHaveTextContent(i18n.t("instances:create.selectionUnavailable"));
    expect(confirmBtn).toBeDisabled();
    fireEvent.click(confirmBtn);
    expect(mocks.run).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "保持当前机器" }));
    expect(within(dialog).queryByRole("alert")).toBeNull();
    expect(confirmBtn).toBeEnabled();
    await user.click(confirmBtn);
    await waitFor(() => expect(mocks.run).toHaveBeenCalledWith("rebuild", INSTANCE, {}));

    listTargets.mockResolvedValue({ items: makeManyTargets() });
    await client.invalidateQueries();

    await user.click(screen.getByRole("button", { name: "打开恢复" }));
    const restoreDialog = screen.getByRole("alertdialog", { name: "恢复归档实例？" });
    await user.click(await within(restoreDialog).findByRole("combobox", { name: "机器" }));
    const restoreList = await screen.findByRole("listbox", { name: "机器" });
    await fillInput(user, screen.getByPlaceholderText("输入关键词搜索…"), "host-115");
    await user.click(await within(restoreList).findByRole("option", { name: /host-115/ }));

    listTargets.mockResolvedValue({ items: makeManyTargets("not_ready") });
    await client.invalidateQueries();

    const restoreConfirm = within(restoreDialog).getByRole("button", { name: "恢复归档" });
    expect(await within(restoreDialog).findByRole("alert")).toHaveTextContent(
      i18n.t("instances:create.selectionUnavailable"),
    );
    expect(restoreConfirm).toBeDisabled();

    await user.click(within(restoreDialog).getByRole("combobox", { name: "机器" }));
    const restoreList2 = await screen.findByRole("listbox", { name: "机器" });
    await fillInput(user, screen.getByPlaceholderText("输入关键词搜索…"), "host-002");
    await user.click(await within(restoreList2).findByRole("option", { name: /host-002/ }));
    expect(within(restoreDialog).queryByRole("alert")).toBeNull();
    expect(restoreConfirm).toBeEnabled();
    await user.click(restoreConfirm);
    await waitFor(() =>
      expect(mocks.run).toHaveBeenCalledWith("restore", INSTANCE, { targetId: "tgt_002" }),
    );
  });
});
