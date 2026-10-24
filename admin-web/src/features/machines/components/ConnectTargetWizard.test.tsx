import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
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
type SSHInstall = components["schemas"]["SSHInstall"];

const INSTALL_COMMAND =
  "curl -fsSL https://opengent.example.com/install/node.sh | sudo bash -s -- --mode 'ssh' --token-file /tmp/opengent-token";

function setup({
  existing,
  onOpenChange = vi.fn(),
  pool,
}: { existing?: Target; onOpenChange?: (open: boolean) => void; pool?: boolean } = {}) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <ConnectTargetWizard
        tenant={pool ? "platform-pool" : "acme"}
        pool={pool}
        open
        existing={existing}
        onOpenChange={onOpenChange}
      />
    </QueryClientProvider>,
  );
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => {
    resolve = done;
  });
  return { promise, resolve };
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
    pool: false,
    created_at: "2026-10-19T08:00:00Z",
  };
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });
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
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        name: "trusted-ssh",
        type: "ssh",
        min_sandbox_level: "standard",
        labels: { env: "prod", zone: "sh-a" },
        access_mode: "agent",
      },
    }),
  );
  expect(createRegistrationToken).toHaveBeenCalledWith({
    path: { target: "tgt_ssh" },
    headers: { "X-OpenGent-Tenant": "acme" },
  });
  expect(await screen.findByLabelText("安装命令")).toHaveValue(INSTALL_COMMAND);

  expect(screen.getByRole("button", { name: i18n.t("machines:sshInstall.manual") })).toBeVisible();
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.ssh") }));
  expect(screen.queryByLabelText("安装命令")).toBeNull();
  expect(screen.getByLabelText(i18n.t("machines:sshInstall.host"))).toBeVisible();
  await user.type(
    screen.getByLabelText(i18n.t("machines:sshInstall.privateKey")),
    "temporary-private-key",
  );

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.manual") }));
  expect(screen.getByLabelText("安装命令")).toHaveValue(INSTALL_COMMAND);
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.ssh") }));
  expect(screen.getByLabelText(i18n.t("machines:sshInstall.privateKey"))).toHaveValue("");
});

it("keeps an existing SSH target wizard open until its SSH installation finishes", async () => {
  const target: Target = {
    id: "tgt_existing_ssh",
    name: "existing-ssh",
    type: "ssh",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "pending",
    nodes_total: 0,
    nodes_ready: 0,
    pool: false,
    created_at: "2026-10-19T08:00:00Z",
  };
  const pending: SSHInstall = {
    id: "shi_existing",
    target_id: target.id,
    host: "10.0.0.22",
    port: 22,
    username: "ubuntu",
    auth_method: "private_key",
    status: "pending",
    host_key_fingerprint: "",
    keep_credential: false,
    error: "",
    output: "",
    created_at: "2026-10-19T08:05:00Z",
  };
  const succeeded: SSHInstall = {
    ...pending,
    status: "succeeded",
    host_key_fingerprint: "SHA256:existing-host",
    output: "node agent installed",
    finished_at: "2026-10-19T08:05:04Z",
  };
  const polled = deferred<SSHInstall>();
  vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
  const createRegistrationToken = vi.spyOn(api.targets, "createRegistrationToken");
  vi.spyOn(api.targets, "createSSHInstall").mockResolvedValue(pending);
  const getSSHInstall = vi.spyOn(api.targets, "getSSHInstall").mockReturnValue(polled.promise);
  const onOpenChange = vi.fn();
  const user = userEvent.setup();
  setup({ existing: target, onOpenChange });

  await user.click(await screen.findByRole("button", { name: i18n.t("machines:sshInstall.ssh") }));
  await user.type(screen.getByLabelText(i18n.t("machines:sshInstall.host")), pending.host);
  await user.type(screen.getByLabelText(i18n.t("machines:sshInstall.username")), pending.username);
  await user.type(
    screen.getByLabelText(i18n.t("machines:sshInstall.privateKey")),
    "temporary-private-key",
  );
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.submit") }));

  await waitFor(() => expect(getSSHInstall).toHaveBeenCalledOnce());
  const manual = screen.getByRole("button", { name: i18n.t("machines:sshInstall.manual") });
  const installOverSSH = screen.getByRole("button", {
    name: i18n.t("machines:sshInstall.ssh"),
  });
  const later = screen.getByRole("button", { name: i18n.t("machines:wizard.later") });
  expect(manual).toBeDisabled();
  expect(installOverSSH).toBeDisabled();
  expect(later).toBeDisabled();
  expect(screen.queryByRole("button", { name: "Close" })).toBeNull();
  expect(createRegistrationToken).not.toHaveBeenCalled();

  await act(async () => {
    polled.resolve(succeeded);
    await polled.promise;
  });

  expect(await screen.findByText(i18n.t("status:operation.succeeded"))).toBeVisible();
  await waitFor(() => {
    expect(manual).toBeEnabled();
    expect(installOverSSH).toBeEnabled();
    expect(later).toBeEnabled();
  });
  expect(screen.getByRole("button", { name: "Close" })).toBeVisible();

  await user.click(later);
  expect(onOpenChange).toHaveBeenCalledWith(false);
  expect(createRegistrationToken).not.toHaveBeenCalled();
});

it("connects a resource pool machine in the platform-pool tenant without SSH or visibility", async () => {
  const target: Target = {
    id: "tgt_pool",
    name: "pool-gvisor-1",
    type: "docker",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "pending",
    nodes_total: 0,
    nodes_ready: 0,
    pool: true,
    created_at: "2026-10-20T08:00:00Z",
  };
  const drivers = vi
    .spyOn(api.targets, "listSandboxDrivers")
    .mockResolvedValue({ items: [], relay_available: false, relay_selectable: false });
  const projects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const create = vi.spyOn(api.targets, "create").mockResolvedValue(target);
  const setVisibility = vi.spyOn(api.targets, "setVisibility");
  const createRegistrationToken = vi
    .spyOn(api.targets, "createRegistrationToken")
    .mockResolvedValue({
      token: "ogn_pool",
      expires_at: "2026-10-20T09:00:00Z",
      install_command: "curl -fsSL https://opengent.example.com/install/node.sh | sudo bash",
    });
  const listNodes = vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
  const user = userEvent.setup();
  setup({ pool: true });

  expect(screen.getByText(i18n.t("machines:pool.wizardTitle"))).toBeVisible();
  expect(screen.getByRole("button", { name: /Docker 主机/ })).toBeVisible();
  expect(screen.getByRole("button", { name: /Kubernetes/ })).toBeVisible();
  expect(screen.queryByRole("button", { name: /SSH 主机/ })).toBeNull();
  expect(screen.queryByRole("button", { name: /沙箱平台/ })).toBeNull();
  expect(screen.queryByText(i18n.t("machines:wizard.steps.visibility.title"))).toBeNull();
  // 资源池只接入 Agent 模式的 K8s：不提供 API 直连选项。
  await user.click(screen.getByRole("button", { name: /Kubernetes/ }));
  expect(screen.queryByText(i18n.t("machines:k8sApi.accessMode"))).toBeNull();
  await user.click(screen.getByRole("button", { name: /Docker 主机/ }));

  await user.click(screen.getByRole("button", { name: "下一步" }));
  await user.type(screen.getByLabelText("名称"), "pool-gvisor-1");
  await user.click(screen.getByRole("button", { name: "创建并生成安装命令" }));

  const headers = { "X-OpenGent-Tenant": "platform-pool" };
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers,
      body: {
        name: "pool-gvisor-1",
        type: "docker",
        min_sandbox_level: "gvisor",
        labels: {},
        access_mode: "agent",
      },
    }),
  );
  expect(createRegistrationToken).toHaveBeenCalledWith({ path: { target: "tgt_pool" }, headers });
  expect(await screen.findByLabelText("安装命令")).toBeVisible();
  await waitFor(() =>
    expect(listNodes).toHaveBeenCalledWith({ path: { target: "tgt_pool" }, headers }),
  );
  expect(setVisibility).not.toHaveBeenCalled();
  expect(drivers).not.toHaveBeenCalled();
  expect(projects).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: i18n.t("machines:wizard.finish") })).toBeNull();
});
