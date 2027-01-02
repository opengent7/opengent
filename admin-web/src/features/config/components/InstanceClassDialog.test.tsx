import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api, ApiError } from "~/api/client";
import { InstanceClassDialog } from "~/features/config/components/InstanceClassDialog";
import { InstanceClassesPage } from "~/features/config/components/InstanceClassesPage";

vi.mock("~/features/shell/context", () => ({
  useCurrentTenant: () => ({ id: "tnt_acme", slug: "acme", name: "Acme", status: "active" }),
}));

afterEach(() => vi.restoreAllMocks());

function setup() {
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const create = vi.spyOn(api.instanceClasses, "create").mockImplementation(async ({ body }) => ({
    id: "icl_ssh",
    ...body,
    sandbox_level: body.sandbox_level ?? "standard",
    default: body.default ?? false,
    allowed_target_types: body.allowed_target_types ?? [],
    allowed_project_ids: body.allowed_project_ids ?? [],
  }));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const onClose = vi.fn();
  render(
    <QueryClientProvider client={client}>
      <InstanceClassDialog tenant="acme" initial={null} onClose={onClose} />
    </QueryClientProvider>,
  );
  return { create, onClose };
}

it("forces the standard sandbox when SSH is allowed and submits the SSH target type", async () => {
  const user = userEvent.setup();
  const { create, onClose } = setup();
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("button", { name: "gvisor" }));
  await user.click(dialog.getByRole("checkbox", { name: "SSH" }));

  expect(dialog.getByRole("button", { name: "gvisor" })).toBeDisabled();
  expect(dialog.getByRole("button", { name: "kata" })).toBeDisabled();
  expect(
    dialog.getByText("SSH 主机上的实例共享宿主机内核，允许 SSH 的规格只能使用 standard。"),
  ).toBeVisible();

  await user.click(dialog.getByRole("checkbox", { name: "SSH" }));
  expect(dialog.getByRole("button", { name: "gvisor" })).toBeEnabled();
  expect(dialog.getByRole("button", { name: "kata" })).toBeEnabled();

  await user.click(dialog.getByRole("checkbox", { name: "SSH" }));
  await user.click(dialog.getByRole("checkbox", { name: "Docker" }));
  await fillInput(user, dialog.getByLabelText("名称"), "SSH standard");
  await fillInput(user, dialog.getByLabelText("标识"), "ssh-standard");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(create).toHaveBeenCalledWith({
      headers: { "X-OpenGent-Tenant": "acme" },
      body: {
        key: "ssh-standard",
        name: "SSH standard",
        cpu_millis: 2000,
        memory_bytes: 4 * 1024 ** 3,
        disk_bytes: 20 * 1024 ** 3,
        sandbox_level: "standard",
        allowed_target_types: ["ssh"],
        allowed_project_ids: [],
        default: false,
      },
    }),
  );
  await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
});

it("updates an existing class by its id, not its key", async () => {
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const update = vi.spyOn(api.instanceClasses, "update").mockImplementation(async ({ body }) => ({
    id: "icl_small",
    ...body,
    sandbox_level: body.sandbox_level ?? "standard",
    default: false,
    allowed_target_types: body.allowed_target_types ?? [],
    allowed_project_ids: [],
  }));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const onClose = vi.fn();
  render(
    <QueryClientProvider client={client}>
      <InstanceClassDialog
        tenant="acme"
        initial={{
          id: "icl_small",
          key: "small-1c2g",
          name: "Small",
          cpu_millis: 1000,
          memory_bytes: 2 * 1024 ** 3,
          disk_bytes: 10 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: false,
        }}
        onClose={onClose}
      />
    </QueryClientProvider>,
  );
  const user = userEvent.setup();
  const dialog = within(await screen.findByRole("dialog"));

  await user.click(dialog.getByRole("button", { name: "保存" }));

  await waitFor(() =>
    expect(update).toHaveBeenCalledWith(expect.objectContaining({ path: { class: "icl_small" } })),
  );
});

it("counts only ready targets matching the selected allowed_target_types for non-standard sandboxes", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "list").mockResolvedValue({
    items: [
      { id: "tgt_k8s", name: "K8s", type: "kubernetes", status: "ready" },
      { id: "tgt_sb", name: "SB", type: "sandbox", status: "ready" },
      {
        id: "tgt_docker_kata",
        name: "Docker Kata",
        type: "docker",
        status: "ready",
        min_sandbox_level: "kata",
      },
    ],
  } as never);
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <InstanceClassDialog tenant="acme" initial={null} onClose={vi.fn()} />
    </QueryClientProvider>,
  );
  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("button", { name: "gvisor" }));

  expect(await dialog.findByText(/当前有 0 台就绪的机器支持 gvisor/)).toBeVisible();

  await user.click(dialog.getByRole("checkbox", { name: "Kubernetes" }));
  expect(await dialog.findByText(/当前有 1 台就绪的机器支持 gvisor/)).toBeVisible();
});

it("displays server error inline inside the dialog when saving fails", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.instanceClasses, "create").mockRejectedValue(
    new ApiError(409, "CONFLICT", "duplicate key", {}, "req_icl_409"),
  );
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <InstanceClassDialog tenant="acme" initial={null} onClose={vi.fn()} />
    </QueryClientProvider>,
  );
  const dialog = within(await screen.findByRole("dialog"));
  await fillInput(user, dialog.getByLabelText("名称"), "QA Class");
  await fillInput(user, dialog.getByLabelText("标识"), "qa-class-1c1g");
  await user.click(dialog.getByRole("button", { name: "保存" }));

  expect(await dialog.findByText(/req_icl_409/)).toBeVisible();
});

it("enforces tenant minSandboxLevel by disabling weaker sandbox levels and SSH", async () => {
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <InstanceClassDialog
        tenant="acme"
        initial={null}
        minSandboxLevel="gvisor"
        onClose={vi.fn()}
      />
    </QueryClientProvider>,
  );
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByRole("button", { name: "standard" })).toBeDisabled();
  expect(dialog.getByRole("button", { name: "gvisor" })).toHaveAttribute("aria-pressed", "true");
  expect(dialog.getByRole("checkbox", { name: "SSH" })).toHaveAttribute("aria-disabled", "true");
});

it("evaluates dynamic sandbox driver limits from listSandboxDrivers when sandbox type is enabled", async () => {
  const user = userEvent.setup();
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [
      {
        driver: "e2b",
        display_name: "E2B Unlimited",
        hosting: ["saas"],
        egress_modes: ["tunnel"],
        capabilities: {
          persistence: "pause",
          hibernate: "pause",
          egress: "tunnel",
          hosting: "saas",
          user_isolation: true,
          custom_image: true,
          max_run_seconds: 86400,
        },
        limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      },
      {
        driver: "daytona",
        display_name: "Small Quota Sandbox",
        hosting: ["saas"],
        egress_modes: ["tunnel"],
        capabilities: {
          persistence: "disk",
          hibernate: "stop",
          egress: "tunnel",
          hosting: "saas",
          user_isolation: true,
          custom_image: true,
          max_run_seconds: 0,
        },
        limits: {
          max_cpu_millis: 4000,
          max_memory_bytes: 8 * 1024 ** 3,
          max_disk_bytes: 10 * 1024 ** 3,
        },
      },
    ],
    relay_available: false,
    relay_selectable: false,
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <InstanceClassDialog tenant="acme" initial={null} onClose={vi.fn()} />
    </QueryClientProvider>,
  );

  const dialog = within(await screen.findByRole("dialog"));
  await user.click(dialog.getByRole("checkbox", { name: "沙箱平台" }));

  expect(await dialog.findByText(/资源在这些驱动的单实例上限内：E2B Unlimited/)).toBeVisible();
  expect(dialog.getByText(/资源超出这些驱动的单实例上限.*Small Quota Sandbox/)).toBeVisible();
});

it("skips api.projects.list in InstanceClassesPage when all classes have empty allowed_project_ids", async () => {
  const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
    items: [
      {
        id: "cls_1",
        key: "std",
        name: "Standard 2c4g",
        cpu_millis: 2000,
        memory_bytes: 4 * 1024 ** 3,
        disk_bytes: 20 * 1024 ** 3,
        sandbox_level: "standard",
        allowed_target_types: ["docker"],
        allowed_project_ids: [],
        default: true,
      },
    ],
  } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <InstanceClassesPage tenant="acme" />
    </QueryClientProvider>,
  );
  expect(await screen.findByText("Standard 2c4g")).toBeVisible();
  await new Promise((r) => setTimeout(r, 30));
  expect(listProjects).not.toHaveBeenCalled();
});
