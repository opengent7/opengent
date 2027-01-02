import { OpenGentApiError, type components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { machineKeys } from "~/features/machines/api";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { K8sCheckResult } from "~/features/machines/components/K8sCredentialForm";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
}));

type Target = components["schemas"]["Target"];
type SSHInstall = components["schemas"]["SSHInstall"];
type SandboxDriver = components["schemas"]["SandboxDriver"];

const INSTALL_COMMAND =
  "curl -fsSL https://opengent.example.com/install/node.sh | sudo bash -s -- --mode 'ssh' --token-file /tmp/opengent-token";

const e2bDriver: SandboxDriver = {
  driver: "e2b",
  hosting: ["self-hosted", "saas"],
  capabilities: {
    persistence: "pause",
    hibernate: "pause",
    egress: "tunnel",
    hosting: "self-hosted",
    user_isolation: true,
    custom_image: true,
    max_run_seconds: 0,
  },
  limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
  egress_modes: ["tunnel", "platform"],
};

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

afterEach(() => {
  vi.restoreAllMocks();
  mocks.navigate.mockReset();
});

it("creates an SSH target in 2 steps with collapsed advanced labels and shows its install command", async () => {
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
  await fillInput(user, screen.getByLabelText("名称"), "trusted-ssh");
  await user.click(screen.getByRole("button", { name: "高级选项" }));
  await fillInput(user, screen.getByLabelText("标签"), "env=prod, zone=sh-a");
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
  expect(await screen.findByLabelText(i18n.t("machines:sshInstall.host"))).toBeVisible();
  await fillInput(
    user,
    screen.getByLabelText(i18n.t("machines:sshInstall.privateKey")),
    "temporary-private-key",
  );

  await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.manual") }));
  expect(screen.getByLabelText("安装命令")).toHaveValue(INSTALL_COMMAND);
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sshInstall.ssh") }));
  expect(screen.getByLabelText(i18n.t("machines:sshInstall.privateKey"))).toHaveValue("");
});

it("immediately binds created target on install screen when token issuance fails so user only retries token", async () => {
  const target: Target = {
    id: "tgt_retry",
    name: "retry-docker",
    type: "docker",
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
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });
  vi.spyOn(api.targets, "listNodes").mockResolvedValue({ items: [] });
  const create = vi.spyOn(api.targets, "create").mockResolvedValue(target);
  const createToken = vi
    .spyOn(api.targets, "createRegistrationToken")
    .mockRejectedValueOnce(new Error("transient token error"))
    .mockResolvedValueOnce({
      token: "ogn_retry",
      expires_at: "2026-10-19T09:00:00Z",
      install_command: INSTALL_COMMAND,
    });
  const user = userEvent.setup();
  setup();

  await fillInput(user, screen.getByLabelText("名称"), "retry-docker");
  await user.click(screen.getByRole("button", { name: "创建并生成安装命令" }));
  await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(createToken).toHaveBeenCalledTimes(1));

  expect(screen.queryByLabelText("名称")).toBeNull();
  expect(
    screen.getByText(
      i18n.t("machines:wizard.createdSummary", {
        name: "retry-docker",
        type: i18n.t("machines:types.docker"),
        visibility: i18n.t("machines:visibility.tenant"),
      }),
    ),
  ).toBeVisible();

  await user.click(screen.getByRole("button", { name: i18n.t("machines:wizard.issue") }));
  expect(await screen.findByLabelText("安装命令")).toHaveValue(INSTALL_COMMAND);
  expect(create).toHaveBeenCalledTimes(1);
  expect(createToken).toHaveBeenCalledTimes(2);
});

it("connects a sandbox target in a single screen with test-only, relay quick-switch, error recovery and atomic save", async () => {
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [e2bDriver],
    relay_available: true,
    relay_selectable: true,
  });
  const checkDriver = vi.spyOn(api.targets, "checkSandboxDriver").mockResolvedValue({
    ok: true,
    reachable: true,
    authorized: true,
    warnings: ["platform_entry_private"],
    checked_at: "2026-12-07T12:00:00Z",
  });
  const created: Target = {
    id: "tgt_e2b",
    name: "e2b",
    type: "sandbox",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "ready",
    nodes_total: 0,
    nodes_ready: 0,
    pool: false,
    created_at: "2026-12-07T12:00:00Z",
  };
  const create = vi
    .spyOn(api.targets, "create")
    .mockRejectedValueOnce(
      new OpenGentApiError(400, "INVALID_ARGUMENT", "sandbox connection check failed", {
        field: "sandbox_credential",
        check: {
          ok: false,
          reachable: true,
          authorized: false,
          error: "401 unauthorized",
          checked_at: "2026-12-07T12:00:00Z",
        },
      }),
    )
    .mockResolvedValueOnce(created);
  const onOpenChange = vi.fn();
  const user = userEvent.setup();
  setup({ onOpenChange });

  await user.click(await screen.findByRole("button", { name: /沙箱平台/ }));
  await user.click(await screen.findByRole("button", { name: "E2B 自托管" }));
  expect(screen.getByLabelText("名称")).toHaveValue("e2b");
  await fillInput(user, screen.getByLabelText("平台 API 地址"), "http://10.0.0.5:3000");
  expect(screen.getByLabelText("沙箱流量地址")).toHaveValue("http://10.0.0.5:3002");
  await fillInput(user, screen.getByLabelText("API Key"), "bad-key");

  await user.click(screen.getByRole("button", { name: "仅测试" }));
  expect(await screen.findByText("平台 API 检查通过")).toBeVisible();
  expect(screen.getByText("沙箱流量地址会在首次启动实例时验证。")).toBeVisible();
  await user.click(screen.getByRole("button", { name: "切换为公网中继" }));
  expect(screen.queryByText("平台 API 检查通过")).toBeNull();

  await user.click(screen.getByRole("button", { name: "测试并保存" }));
  expect(await screen.findByText("API Key 被拒绝")).toBeVisible();
  expect(onOpenChange).not.toHaveBeenCalledWith(false);

  await user.clear(screen.getByLabelText("API Key"));
  await fillInput(user, screen.getByLabelText("API Key"), "good-key");
  await user.click(screen.getByRole("button", { name: "测试并保存" }));

  await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
  expect(create).toHaveBeenLastCalledWith({
    headers: { "X-OpenGent-Tenant": "acme" },
    body: expect.objectContaining({
      name: "e2b",
      type: "sandbox",
      sandbox: expect.objectContaining({
        driver: "e2b",
        hosting: "self-hosted",
        endpoint: "http://10.0.0.5:3000",
        sandbox_url: "http://10.0.0.5:3002",
        platform_entry: "relay",
      }),
      sandbox_credential: { api_key: "good-key" },
    }),
  });
  expect(checkDriver).toHaveBeenCalledTimes(1);
  expect(onOpenChange).toHaveBeenCalledWith(false);
  expect(mocks.navigate).toHaveBeenCalledWith({
    to: "/t/$tenantSlug/targets/$targetId",
    params: { tenantSlug: "acme", targetId: "tgt_e2b" },
  });
});

it("discards stale sandbox pre-check responses after editing connection parameters", async () => {
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [e2bDriver],
    relay_available: false,
    relay_selectable: false,
  });
  const pendingCheck = deferred<components["schemas"]["SandboxCheck"]>();
  vi.spyOn(api.targets, "checkSandboxDriver").mockReturnValue(pendingCheck.promise);
  const user = userEvent.setup();
  setup();

  await user.click(await screen.findByRole("button", { name: /沙箱平台/ }));
  await user.click(await screen.findByRole("button", { name: "E2B Cloud" }));
  await fillInput(user, screen.getByLabelText("API Key"), "first-key");
  await user.click(screen.getByRole("checkbox"));
  await user.click(screen.getByRole("button", { name: "仅测试" }));

  await user.click(screen.getByRole("button", { name: "E2B 自托管" }));
  expect(screen.getByLabelText("API Key")).toHaveValue("");
  await act(async () => {
    pendingCheck.resolve({
      ok: true,
      reachable: true,
      authorized: true,
      checked_at: "2026-12-07T12:00:00Z",
    });
    await pendingCheck.promise;
  });
  expect(screen.queryByText("平台 API 检查通过")).toBeNull();
  expect(screen.queryByText("校验通过")).toBeNull();
});

it("connects a Kubernetes API target in a single screen with pre-create RBAC and test-and-save", async () => {
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });
  vi.spyOn(api.targets, "getK8sRbacManifest").mockResolvedValue({
    manifest: "apiVersion: v1\nkind: Namespace\n# pre-create-rbac",
  });
  vi.spyOn(api.targets, "checkK8sCredential").mockResolvedValue({
    ok: false,
    reachable: true,
    version: "v1.31.2",
    missing: ["create daemonsets.apps in opengent-system"],
    storage_classes: ["local-path"],
    runtime_classes: [],
    warnings: [],
    checked_at: "2026-12-07T12:00:00Z",
  });
  const created: Target = {
    id: "tgt_k8s_api",
    name: "prod-k8s",
    type: "kubernetes",
    access_mode: "api",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "ready",
    nodes_total: 0,
    nodes_ready: 0,
    pool: false,
    created_at: "2026-12-07T12:00:00Z",
  };
  const create = vi.spyOn(api.targets, "create").mockResolvedValue(created);
  vi.spyOn(api.targets, "getK8sCredential").mockResolvedValue({
    kind: "token",
    api_server: "https://203.0.113.10:6443",
    token_last4: "9xYz",
    insecure_skip_tls_verify: false,
    updated_at: "2026-12-07T12:00:00Z",
    check: {
      ok: true,
      reachable: true,
      version: "v1.31.2",
      missing: [],
      storage_classes: ["local-path"],
      runtime_classes: [],
      warnings: [],
      checked_at: "2026-12-07T12:00:00Z",
    },
  });
  const user = userEvent.setup();
  setup();

  await user.click(screen.getByRole("button", { name: /Kubernetes/ }));
  await user.click(screen.getByRole("button", { name: "API 直连（填写凭据）" }));
  expect(await screen.findByLabelText("最小权限 RBAC 清单")).toHaveValue(
    "apiVersion: v1\nkind: Namespace\n# pre-create-rbac",
  );

  await fillInput(user, screen.getByLabelText("名称"), "prod-k8s");
  await fillInput(user, screen.getByLabelText("API Server 地址"), "https://203.0.113.10:6443");
  await fillInput(user, screen.getByLabelText("CA 证书（PEM）"), "-----BEGIN CERTIFICATE-----");
  await fillInput(user, screen.getByLabelText("ServiceAccount Token"), "sa-token-9xYz");

  await user.click(screen.getByRole("button", { name: "仅测试" }));
  expect(await screen.findByText("缺少 1 项权限")).toBeVisible();
  expect(create).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: "测试并保存" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: expect.objectContaining({
        name: "prod-k8s",
        type: "kubernetes",
        access_mode: "api",
        k8s_credential: expect.objectContaining({
          kind: "token",
          api_server: "https://203.0.113.10:6443",
          token: "sa-token-9xYz",
        }),
      }),
    }),
  );
  expect(mocks.navigate).toHaveBeenCalledWith({
    to: "/t/$tenantSlug/targets/$targetId",
    params: { tenantSlug: "acme", targetId: "tgt_k8s_api" },
  });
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
  await fillInput(
    user,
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
  expect(screen.queryByRole("button", { name: i18n.t("common:actions.close") })).toBeNull();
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
  expect(screen.getByRole("button", { name: i18n.t("common:actions.close") })).toBeVisible();

  await user.click(later);
  expect(onOpenChange).toHaveBeenCalledWith(false);
  expect(createRegistrationToken).not.toHaveBeenCalled();
});

it("connects a resource pool machine in 2 steps without SSH or visibility", async () => {
  const target: Target = {
    id: "tgt_pool",
    name: "pool-gvisor-1",
    type: "docker",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "gvisor",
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
  await user.click(screen.getByRole("button", { name: /Kubernetes/ }));
  expect(screen.queryByText(i18n.t("machines:k8sApi.accessMode"))).toBeNull();
  await user.click(screen.getByRole("button", { name: /Docker 主机/ }));

  await fillInput(user, screen.getByLabelText("名称"), "pool-gvisor-1");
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
    expect(listNodes).toHaveBeenCalledWith(
      expect.objectContaining({ path: { target: "tgt_pool" }, headers }),
    ),
  );
  expect(setVisibility).not.toHaveBeenCalled();
  expect(drivers).not.toHaveBeenCalled();
  expect(projects).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: i18n.t("machines:wizard.finish") })).toBeNull();
});

it("preserves CubeSandbox custom traffic URL across target type switches and submits the exact URL", async () => {
  const cubeDriver: SandboxDriver = {
    driver: "cubesandbox",
    hosting: ["self-hosted"],
    capabilities: { ...e2bDriver.capabilities },
    limits: e2bDriver.limits,
    egress_modes: ["tunnel"],
  };
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [cubeDriver],
    relay_available: false,
    relay_selectable: false,
  });
  const create = vi.spyOn(api.targets, "create").mockResolvedValue({
    id: "tgt_cube",
    name: "cubesandbox",
    type: "sandbox",
    access_mode: "agent",
    visibility: "tenant",
    project_ids: [],
    min_sandbox_level: "standard",
    labels: {},
    status: "ready",
    nodes_total: 0,
    nodes_ready: 0,
    pool: false,
    created_at: "2026-12-08T00:00:00Z",
  });
  const user = userEvent.setup();
  setup();

  await user.click(await screen.findByRole("button", { name: /沙箱平台/ }));
  await fillInput(user, await screen.findByLabelText("平台 API 地址"), "http://10.0.0.5:80");
  await user.click(screen.getByRole("button", { name: i18n.t("machines:sandbox.sandboxUrlEdit") }));
  const trafficInput = screen.getByLabelText("沙箱流量地址");
  await user.clear(trafficInput);
  await fillInput(user, trafficInput, "http://10.0.0.5:8080");

  await user.click(screen.getByRole("button", { name: /Docker 主机/ }));
  await user.click(screen.getByRole("button", { name: /沙箱平台/ }));
  expect(screen.queryByText(i18n.t("machines:sandbox.sandboxUrlSameAsApi"))).toBeNull();
  expect(screen.getByLabelText("沙箱流量地址")).toHaveValue("http://10.0.0.5:8080");

  await fillInput(user, screen.getByLabelText("API Key"), "cube-key-1234");
  await user.click(screen.getByRole("button", { name: "测试并保存" }));
  await waitFor(() =>
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        body: expect.objectContaining({
          sandbox: expect.objectContaining({
            driver: "cubesandbox",
            endpoint: "http://10.0.0.5:80",
            sandbox_url: "http://10.0.0.5:8080",
          }),
        }),
      }),
    ),
  );
});

it("blocks closing and disables relay switch & visibility while sandbox save is in flight", async () => {
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [e2bDriver],
    relay_available: true,
    relay_selectable: true,
  });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.targets, "checkSandboxDriver").mockResolvedValue({
    ok: true,
    reachable: true,
    authorized: true,
    warnings: ["platform_entry_private"],
    checked_at: "2026-12-08T00:00:00Z",
  });
  const pendingSave = deferred<Target>();
  vi.spyOn(api.targets, "create").mockReturnValue(pendingSave.promise);
  const onOpenChange = vi.fn();
  const user = userEvent.setup();
  setup({ onOpenChange });

  await user.click(await screen.findByRole("button", { name: /沙箱平台/ }));
  await user.click(await screen.findByRole("button", { name: "E2B 自托管" }));
  await fillInput(user, screen.getByLabelText("平台 API 地址"), "http://10.0.0.5:3000");
  await fillInput(user, screen.getByLabelText("API Key"), "good-key");
  await user.click(screen.getByRole("button", { name: "高级选项" }));
  await user.click(screen.getByRole("button", { name: "仅测试" }));
  expect(await screen.findByRole("button", { name: "切换为公网中继" })).toBeVisible();

  await user.click(screen.getByRole("button", { name: "测试并保存" }));
  expect(screen.queryByRole("button", { name: i18n.t("common:actions.close") })).toBeNull();
  expect(screen.queryByRole("button", { name: "切换为公网中继" })).toBeNull();
  expect(
    screen.getByRole("button", { name: i18n.t("machines:visibility.projects") }),
  ).toBeDisabled();

  await act(async () => {
    pendingSave.resolve({
      id: "tgt_saved",
      name: "e2b",
      type: "sandbox",
      access_mode: "agent",
      visibility: "tenant",
      project_ids: [],
      min_sandbox_level: "standard",
      labels: {},
      status: "ready",
      nodes_total: 0,
      nodes_ready: 0,
      pool: false,
      created_at: "2026-12-08T00:00:00Z",
    });
    await pendingSave.promise;
  });
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
});

it("offers retry when K8s RBAC fails to load and tolerates omitted missing arrays in K8sCheckResult", async () => {
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });
  const getRbac = vi
    .spyOn(api.targets, "getK8sRbacManifest")
    .mockRejectedValueOnce(new Error("rbac fetch failed"))
    .mockResolvedValueOnce({ manifest: "kind: ClusterRole\n# retried" });
  const user = userEvent.setup();
  setup();

  await user.click(screen.getByRole("button", { name: /Kubernetes/ }));
  await user.click(screen.getByRole("button", { name: "API 直连（填写凭据）" }));
  const retry = await screen.findByRole("button", { name: i18n.t("common:actions.retry") });
  await user.click(retry);
  expect(await screen.findByLabelText("最小权限 RBAC 清单")).toHaveValue(
    "kind: ClusterRole\n# retried",
  );
  expect(getRbac).toHaveBeenCalledTimes(2);

  render(
    <K8sCheckResult
      check={
        {
          ok: false,
          reachable: false,
          error: "cannot reach the API server",
          checked_at: "2026-12-08T00:00:00Z",
        } as unknown as components["schemas"]["K8sCredentialCheck"]
      }
    />,
  );
  expect(screen.getByText("cannot reach the API server")).toBeVisible();
});

it("disables sandbox test and save buttons when driver catalog fails to load", async () => {
  vi.spyOn(api.targets, "listSandboxDrivers").mockRejectedValue(new Error("catalog unavailable"));
  const user = userEvent.setup();
  setup();

  await user.click(await screen.findByRole("button", { name: /沙箱平台/ }));
  expect(await screen.findByRole("button", { name: i18n.t("common:actions.retry") })).toBeVisible();
  expect(screen.getByRole("button", { name: "仅测试" })).toBeDisabled();
  expect(screen.getByRole("button", { name: "测试并保存" })).toBeDisabled();
});

it("does not navigate when the wizard unmounts while a sandbox save is still in flight", async () => {
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [e2bDriver],
    relay_available: false,
    relay_selectable: false,
  });
  const pendingSave = deferred<Target>();
  vi.spyOn(api.targets, "create").mockReturnValue(pendingSave.promise);
  const onOpenChange = vi.fn();
  const user = userEvent.setup();
  const rendered = setup({ onOpenChange });

  await user.click(await screen.findByRole("button", { name: /沙箱平台/ }));
  await user.click(await screen.findByRole("button", { name: "E2B 自托管" }));
  await fillInput(user, screen.getByLabelText("平台 API 地址"), "http://10.0.0.5:3000");
  await fillInput(user, screen.getByLabelText("API Key"), "good-key");
  await user.click(screen.getByRole("button", { name: "测试并保存" }));

  rendered.unmount();
  await act(async () => {
    pendingSave.resolve({
      id: "tgt_unmounted",
      name: "e2b",
      type: "sandbox",
      access_mode: "agent",
      visibility: "tenant",
      project_ids: [],
      min_sandbox_level: "standard",
      labels: {},
      status: "ready",
      nodes_total: 0,
      nodes_ready: 0,
      pool: false,
      created_at: "2026-12-08T00:00:00Z",
    });
    await pendingSave.promise;
  });
  expect(mocks.navigate).not.toHaveBeenCalled();
});

it("closes an untouched configure step right away", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const onOpenChange = vi.fn();
  setup({ onOpenChange });
  await screen.findByLabelText("名称");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument();
});

it("asks before discarding a typed configure step and keeps it when the user backs out", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const onOpenChange = vi.fn();
  setup({ onOpenChange });
  await fillInput(user, await screen.findByLabelText("名称"), "edge-01");
  await user.click(screen.getByRole("button", { name: "关闭" }));
  expect(await screen.findByText("放弃未保存的修改？")).toBeInTheDocument();
  await user.click(screen.getByRole("button", { name: "取消" }));
  await waitFor(() => expect(screen.queryByText("放弃未保存的修改？")).not.toBeInTheDocument());
  expect(onOpenChange).not.toHaveBeenCalled();
  expect(screen.getByLabelText("名称")).toHaveValue("edge-01");

  await user.click(screen.getByRole("button", { name: "关闭" }));
  await user.click(await screen.findByRole("button", { name: "放弃修改" }));
  await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
});

it("invalidates machineKeys.allNodes when a node connects on an existing target and when closing", async () => {
  const existing: Target = {
    id: "tgt_existing",
    name: "existing-docker",
    type: "docker",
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
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [],
    relay_available: false,
    relay_selectable: false,
  });
  vi.spyOn(api.targets, "createRegistrationToken").mockResolvedValue({
    token: "reg-tok",
    expires_at: "2026-10-19T09:00:00Z",
    install_command: INSTALL_COMMAND,
  } as never);
  vi.spyOn(api.targets, "listNodes").mockResolvedValue({
    items: [
      {
        id: "nod_new",
        target_id: "tgt_existing",
        hostname: "worker-new",
        status: "ready",
        cordoned: false,
        draining: false,
        agent_version: "0.4.0",
        cpu_millis_total: 4000,
        cpu_millis_used: 0,
        memory_bytes_total: 8_000_000_000,
        memory_bytes_used: 0,
        instances_running: 0,
        created_at: "2026-10-19T08:00:00Z",
      },
    ],
  } as never);

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const allNodesKey = [...machineKeys.allNodes("acme"), ["tgt_existing"]];
  client.setQueryData(allNodesKey, {
    byTarget: { tgt_existing: [] },
    firstError: null,
    failedCount: 0,
  });
  const invalidateSpy = vi.spyOn(client, "invalidateQueries");
  const onOpenChange = vi.fn();
  const user = userEvent.setup();

  render(
    <QueryClientProvider client={client}>
      <ConnectTargetWizard tenant="acme" open existing={existing} onOpenChange={onOpenChange} />
    </QueryClientProvider>,
  );

  await user.click(await screen.findByRole("button", { name: "生成安装命令" }));

  await waitFor(() =>
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: machineKeys.allNodes("acme") }),
  );
  expect(client.getQueryState(allNodesKey)?.isInvalidated).toBe(true);

  invalidateSpy.mockClear();
  await user.click(screen.getByRole("button", { name: "完成" }));
  await waitFor(() =>
    expect(invalidateSpy).toHaveBeenCalledWith({ queryKey: machineKeys.allNodes("acme") }),
  );
  client.clear();
});

it("gates GET /sandbox-drivers until the user selects Sandbox", async () => {
  const driversSpy = vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [e2bDriver],
    relay_available: false,
    relay_selectable: false,
  });
  const user = userEvent.setup();
  setup();

  expect(await screen.findByLabelText("名称")).toBeVisible();
  expect(driversSpy).not.toHaveBeenCalled();

  await user.click(screen.getByRole("button", { name: /沙箱平台/ }));
  await waitFor(() => expect(driversSpy).toHaveBeenCalledTimes(1));
  expect(await screen.findByRole("button", { name: "E2B 自托管" })).toBeVisible();
});
