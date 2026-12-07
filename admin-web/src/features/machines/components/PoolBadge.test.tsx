import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TooltipProvider } from "~/components/ui/tooltip";
import { NodesPage } from "~/features/machines/components/NodesPage";
import { TargetDetailPage } from "~/features/machines/components/TargetDetailPage";
import { TargetsPage } from "~/features/machines/components/TargetsPage";
import { isReadOnlyPool, poolSandboxLevel } from "~/features/machines/pool";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => mocks.navigate,
  // 不在租户路由中（访问上下文为空）：构建机设置只对超级管理员显示。
  useMatch: () => undefined,
}));

vi.mock("~/features/machines/components/ConnectTargetWizard", () => ({
  ConnectTargetWizard: () => null,
}));

type Target = components["schemas"]["Target"];

const OWN: Target = {
  id: "tgt_own",
  name: "own-docker",
  type: "docker",
  access_mode: "agent",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: { env: "prod" },
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  pool: false,
  created_at: "2026-10-19T08:00:00Z",
};

const POOL: Target = {
  ...OWN,
  id: "tgt_pool",
  name: "pool-gvisor-1",
  labels: {},
  pool: true,
};

function setup(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <TooltipProvider>{node}</TooltipProvider>
    </QueryClientProvider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  mocks.navigate.mockClear();
});

const POOL_HEADERS = { "X-OpenGent-Tenant": "platform-pool" };

describe("resource pool machines in the tenant area", () => {
  it("marks only pool targets in the target list", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [OWN, POOL] });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    setup(<TargetsPage tenant="acme" />);

    const poolRow = await screen.findByRole("row", { name: /pool-gvisor-1/ });
    const ownRow = screen.getByRole("row", { name: /own-docker/ });
    const badge = within(poolRow).getByRole("button", { name: i18n.t("machines:pool.badge") });
    badge.focus();
    expect(await screen.findByRole("tooltip")).toHaveTextContent(i18n.t("machines:pool.badgeHelp"));
    expect(within(poolRow).getByText(i18n.t("machines:pool.visibility"))).toBeVisible();
    expect(within(ownRow).queryByText(i18n.t("machines:pool.badge"))).toBeNull();
    // 列表页提供明确的操作列：自有机器显示编辑与删除，只读资源池机器只显示查看。
    expect(within(ownRow).getByRole("link", { name: i18n.t("common:actions.edit") })).toBeVisible();
    expect(
      within(ownRow).getByRole("button", { name: i18n.t("common:actions.delete") }),
    ).toBeDisabled();
    expect(
      within(poolRow).getByRole("link", { name: i18n.t("machines:actions.view") }),
    ).toBeVisible();
    expect(
      within(poolRow).queryByRole("button", { name: i18n.t("common:actions.delete") }),
    ).toBeNull();
    // 最低沙箱等级默认收纳到列配置菜单中，避免宽操作列在常见桌面宽度下横向溢出遮挡内容。
    expect(
      screen.queryByRole("columnheader", { name: i18n.t("machines:fields.minSandbox") }),
    ).toBeNull();
  });

  it("shows a read-only pool target detail without nodes, settings or add-node actions", async () => {
    vi.spyOn(api.targets, "get").mockResolvedValue(POOL);
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    setup(<TargetDetailPage tenant="acme" targetId="tgt_pool" tab="nodes" onTabChange={vi.fn()} />);

    expect(await screen.findByRole("heading", { name: "pool-gvisor-1" })).toBeVisible();
    expect(screen.getByRole("button", { name: i18n.t("machines:pool.badge") })).toBeVisible();
    expect(screen.getByText(i18n.t("machines:pool.detailTitle"))).toBeVisible();
    expect(screen.getByText("gvisor")).toBeVisible();
    expect(screen.queryByRole("tab")).toBeNull();
    expect(screen.queryByRole("button", { name: i18n.t("machines:addNode") })).toBeNull();
    expect(screen.queryByRole("button", { name: i18n.t("machines:delete.action") })).toBeNull();
    expect(listNodes).not.toHaveBeenCalled();
  });

  it("leaves pool targets out of the nodes page", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [OWN, POOL] });
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    setup(<NodesPage tenant="acme" />);

    await vi.waitFor(() => expect(listNodes).toHaveBeenCalled());
    expect(listNodes).toHaveBeenCalledTimes(1);
    expect(listNodes).toHaveBeenCalledWith({
      path: { target: "tgt_own" },
      headers: { "X-OpenGent-Tenant": "acme" },
    });
  });

  it("raises the displayed pool sandbox level to at least gVisor", () => {
    expect(poolSandboxLevel("standard")).toBe("gvisor");
    expect(poolSandboxLevel("gvisor")).toBe("gvisor");
    expect(poolSandboxLevel("kata")).toBe("kata");
  });

  it("treats pool targets as read-only only outside the platform-pool tenant", () => {
    expect(isReadOnlyPool(POOL, "acme")).toBe(true);
    expect(isReadOnlyPool(POOL, "platform-pool")).toBe(false);
    expect(isReadOnlyPool(OWN, "acme")).toBe(false);
  });
});

describe("resource pool machines managed under the platform-pool tenant", () => {
  it("does not mark pool targets as read-only in the platform-pool list or nodes page", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [POOL] });
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    setup(
      <>
        <TargetsPage tenant="platform-pool" />
        <NodesPage tenant="platform-pool" />
      </>,
    );

    expect(await screen.findByRole("row", { name: /pool-gvisor-1/ })).toBeVisible();
    expect(screen.queryByText(i18n.t("machines:pool.badge"))).toBeNull();
    await waitFor(() =>
      expect(listNodes).toHaveBeenCalledWith({
        path: { target: "tgt_pool" },
        headers: POOL_HEADERS,
      }),
    );
  });

  it("offers node management and settings but no visibility tab", async () => {
    vi.spyOn(api.targets, "get").mockResolvedValue(POOL);
    const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    const onTabChange = vi.fn();
    const user = userEvent.setup();
    setup(
      <TargetDetailPage
        tenant="platform-pool"
        targetId="tgt_pool"
        tab="access"
        onTabChange={onTabChange}
      />,
    );

    expect(await screen.findByRole("heading", { name: "pool-gvisor-1" })).toBeVisible();
    expect(screen.queryByRole("button", { name: i18n.t("machines:pool.badge") })).toBeNull();
    expect(screen.queryByText(i18n.t("machines:pool.detailTitle"))).toBeNull();
    const tabs = screen.getAllByRole("tab").map((x) => x.textContent);
    expect(tabs).toEqual([i18n.t("machines:tabs.nodes"), i18n.t("machines:tabs.settings")]);
    // 资源池下没有可见范围：?tab=access 退回节点页。
    expect(screen.getByRole("tab", { name: i18n.t("machines:tabs.nodes") })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    expect(await screen.findByRole("button", { name: i18n.t("machines:addNode") })).toBeVisible();
    expect(listNodes).toHaveBeenCalledWith({ path: { target: "tgt_pool" }, headers: POOL_HEADERS });
    expect(screen.getByText(i18n.t("nav:items.pool"))).toBeVisible();

    await user.click(screen.getByRole("tab", { name: i18n.t("machines:tabs.settings") }));
    expect(onTabChange).toHaveBeenCalledWith("settings");
  });

  it("updates the pool sandbox level and returns to the pool page after deleting", async () => {
    vi.spyOn(api.targets, "get").mockResolvedValue({ ...POOL, min_sandbox_level: "gvisor" });
    vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    const update = vi.spyOn(api.targets, "update").mockResolvedValue(POOL);
    const remove = vi.spyOn(api.targets, "delete").mockResolvedValue(undefined);
    const user = userEvent.setup();
    setup(
      <TargetDetailPage
        tenant="platform-pool"
        targetId="tgt_pool"
        tab="settings"
        onTabChange={vi.fn()}
      />,
    );

    await user.click(
      await screen.findByRole("combobox", { name: i18n.t("machines:fields.minSandbox") }),
    );
    await user.click(await screen.findByRole("option", { name: "kata" }));
    // 资源池的 Docker 机器另有构建机设置卡片（只限超级管理员），第一个保存按钮属于常规设置。
    expect(screen.getByText(i18n.t("machines:builder.title"))).toBeVisible();
    await user.click(screen.getAllByRole("button", { name: i18n.t("common:actions.save") })[0]!);
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        path: { target: "tgt_pool" },
        headers: POOL_HEADERS,
        body: { name: "pool-gvisor-1", labels: {}, min_sandbox_level: "kata" },
      }),
    );

    const deleteButton = screen.getByRole("button", { name: i18n.t("machines:delete.action") });
    await waitFor(() => expect(deleteButton).toBeEnabled());
    await user.click(deleteButton);
    const dialog = await screen.findByRole("alertdialog");
    await user.type(within(dialog).getByRole("textbox"), "pool-gvisor-1");
    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("machines:delete.action") }),
    );
    await waitFor(() =>
      expect(remove).toHaveBeenCalledWith({ path: { target: "tgt_pool" }, headers: POOL_HEADERS }),
    );
    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledWith({ to: "/platform/pool" }));
  });
});
