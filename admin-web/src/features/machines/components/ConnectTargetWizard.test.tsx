import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
}));

type Target = components["schemas"]["Target"];

const INSTALL_COMMAND =
  "curl -fsSL https://opengent.example.com/install/node.sh | sudo bash -s -- --mode 'ssh' --token-file /tmp/opengent-token";

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ConnectTargetWizard tenant="acme" open onOpenChange={vi.fn()} />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.restoreAllMocks());

it("creates an SSH target at the standard sandbox level and shows its install command", async () => {
  const target: Target = {
    id: "tgt_ssh",
    name: "trusted-ssh",
    type: "ssh",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: { env: "prod", zone: "sh-a" },
    status: "pending",
    nodes_total: 0,
    nodes_ready: 0,
    created_at: "2026-10-19T08:00:00Z",
  };
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({ items: [] });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const create = vi.spyOn(api.targets, "create").mockResolvedValue(target);
  const createRegistrationToken = vi
    .spyOn(api.targets, "createRegistrationToken")
    .mockResolvedValue({
      token: "ogn_ssh",
      expires_at: "2026-10-19T09:00:00Z",
      install_command: INSTALL_COMMAND,
    });
  vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
  const user = userEvent.setup();
  setup();

  await user.click(await screen.findByRole("button", { name: /SSH 主机/ }));
  expect(screen.getByText(i18n.t("machines:trustedHost.description"))).toBeVisible();
  await user.click(screen.getByRole("button", { name: "下一步" }));

  await user.type(screen.getByLabelText("名称"), "trusted-ssh");
  await user.type(screen.getByLabelText("标签"), "env=prod, zone=sh-a");
  await user.click(screen.getByRole("button", { name: "下一步" }));
  await user.click(screen.getByRole("button", { name: "创建并生成安装命令" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      body: {
        name: "trusted-ssh",
        type: "ssh",
        min_sandbox_level: "standard",
        labels: { env: "prod", zone: "sh-a" },
        access_mode: "agent",
      },
    }),
  );
  expect(createRegistrationToken).toHaveBeenCalledWith({ path: { target: "tgt_ssh" } });
  expect(await screen.findByLabelText("安装命令")).toHaveValue(INSTALL_COMMAND);
});
