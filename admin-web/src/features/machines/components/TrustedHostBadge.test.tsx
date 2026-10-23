import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TooltipProvider } from "~/components/ui/tooltip";
import { TargetDetailPage } from "~/features/machines/components/TargetDetailPage";
import { TargetsPage } from "~/features/machines/components/TargetsPage";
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

const SSH_TARGET: Target = {
  id: "tgt_ssh",
  name: "trusted-ssh",
  type: "ssh",
  access_mode: "agent",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: {},
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  pool: false,
  created_at: "2026-10-19T08:00:00Z",
};

const DOCKER_TARGET: Target = {
  ...SSH_TARGET,
  id: "tgt_docker",
  name: "docker-host",
  type: "docker",
};

function setup(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <TooltipProvider>{node}</TooltipProvider>
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

describe("SSH trusted-host badge", () => {
  it("marks only SSH targets in the target list and explains the weaker isolation", async () => {
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [SSH_TARGET, DOCKER_TARGET] });
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
    const user = userEvent.setup();
    setup(<TargetsPage tenant="acme" />);

    const sshRow = await screen.findByRole("row", { name: /trusted-ssh/ });
    const dockerRow = screen.getByRole("row", { name: /docker-host/ });
    const badge = within(sshRow).getByRole("button", {
      name: i18n.t("machines:trustedHost.label"),
    });
    expect(within(dockerRow).queryByText(i18n.t("machines:trustedHost.label"))).toBeNull();

    within(sshRow).getByRole("link", { name: "trusted-ssh" }).focus();
    await user.tab();
    expect(badge).toHaveFocus();
    expect(await screen.findByRole("tooltip")).toHaveTextContent(
      i18n.t("machines:trustedHost.description"),
    );
    expect(badge).toHaveAccessibleDescription(i18n.t("machines:trustedHost.description"));
  });

  it("shows the trusted-host badge in an SSH target detail header", async () => {
    vi.spyOn(api.targets, "get").mockResolvedValue(SSH_TARGET);
    vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    setup(<TargetDetailPage tenant="acme" targetId="tgt_ssh" tab="nodes" onTabChange={vi.fn()} />);

    expect(await screen.findByRole("heading", { name: "trusted-ssh" })).toBeVisible();
    expect(
      screen.getByRole("button", { name: i18n.t("machines:trustedHost.label") }),
    ).toBeVisible();
  });

  it("does not show the trusted-host badge in a Docker target detail header", async () => {
    vi.spyOn(api.targets, "get").mockResolvedValue(DOCKER_TARGET);
    vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
    setup(
      <TargetDetailPage tenant="acme" targetId="tgt_docker" tab="nodes" onTabChange={vi.fn()} />,
    );

    expect(await screen.findByRole("heading", { name: "docker-host" })).toBeVisible();
    expect(screen.queryByRole("button", { name: i18n.t("machines:trustedHost.label") })).toBeNull();
  });
});
