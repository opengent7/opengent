import "~/i18n";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import {
  CreateInstanceDialog,
  CreateInstanceWorkspace,
} from "~/features/instances/components/CreateInstanceDialog";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
}));

afterEach(() => {
  vi.restoreAllMocks();
  mocks.navigate.mockReset();
});

function setupDialog(onOpenChange = vi.fn(), fail?: string, status = 503) {
  vi.spyOn(api.projects, "list").mockResolvedValue({
    items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active", member_count: 2 }],
  } as never);
  vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
    items: [
      {
        id: "cls_1",
        key: "standard-2c4g",
        name: "Standard",
        cpu_millis: 2000,
        memory_bytes: 4 * 1024 ** 3,
        disk_bytes: 20 * 1024 ** 3,
        sandbox_level: "standard",
        allowed_target_types: ["docker", "sandbox"],
        allowed_project_ids: [],
        default: true,
      },
    ],
  } as never);
  vi.spyOn(api.targets, "list").mockResolvedValue({
    items: [
      {
        id: "tgt_sb",
        name: "vercel-us",
        type: "sandbox",
        status: "ready",
        role: "instances",
        sandbox: {
          driver: "vercel",
          hosting: "saas",
          capabilities: {
            persistence: "snapshot",
            hibernate: "stop",
            egress: "tunnel",
            hosting: "saas",
            user_isolation: true,
            custom_image: true,
            max_run_seconds: 86400,
          },
        },
      },
    ],
  } as never);
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [
      {
        driver: "vercel",
        display_name: "Vercel Cloud Sandbox",
        hosting: ["saas"],
        egress_modes: ["tunnel"],
        capabilities: {
          persistence: "snapshot",
          hibernate: "stop",
          egress: "tunnel",
          hosting: "saas",
          user_isolation: true,
          custom_image: true,
          max_run_seconds: 86400,
        },
        limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
      },
    ],
    relay_available: false,
    relay_selectable: false,
  });
  vi.spyOn(api.runtimes, "list").mockResolvedValue({
    items: [{ id: "rtv_1", version: "2.4.0", status: "published", is_default: true }],
  } as never);
  vi.spyOn(api.projects, "listImages").mockResolvedValue({
    items: [{ id: "img_1", key: "python-ml", name: "Python ML" }],
    can_choose: true,
    can_choose_standard: true,
  } as never);

  const failure = new ApiError(
    status,
    status === 403 ? "PERMISSION_DENIED" : "UNAVAILABLE",
    "unavailable",
    {},
    "req_dependency",
  );
  if (fail === "projects") vi.mocked(api.projects.list).mockRejectedValueOnce(failure);
  if (fail === "classes") vi.mocked(api.instanceClasses.list).mockRejectedValueOnce(failure);
  if (fail === "targets") vi.mocked(api.targets.list).mockRejectedValueOnce(failure);
  if (fail === "drivers") vi.mocked(api.targets.listSandboxDrivers).mockRejectedValueOnce(failure);
  if (fail === "runtimes") vi.mocked(api.runtimes.list).mockRejectedValueOnce(failure);
  if (fail === "images") vi.mocked(api.projects.listImages).mockRejectedValueOnce(failure);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <CreateInstanceDialog tenant="acme" tenantId="tnt_acme" open onOpenChange={onOpenChange} />
    </QueryClientProvider>,
  );
  return { onOpenChange, client };
}

describe("CreateInstanceDialog", () => {
  it.each(["projects", "classes", "targets", "drivers", "runtimes", "images"])(
    "recovers from %s 503 without changing automatic allocation",
    async (dependency) => {
      const user = userEvent.setup();
      setupDialog(undefined, dependency);
      const dialog = within(await screen.findByRole("dialog"));
      const retry = await dialog.findByRole("button", { name: i18n.t("common:actions.retry") });
      await user.type(dialog.getByLabelText(i18n.t("instances:fields.name")), "dev");
      const submit = dialog.getByRole("button", { name: i18n.t("instances:create.submit") });
      if (dependency === "projects") expect(submit).toBeDisabled();
      else expect(submit).toBeEnabled();
      await user.click(retry);
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await waitFor(() => expect(submit).toBeEnabled());
      expect(
        await dialog.findByText(
          i18n.t("instances:create.defaultRuntimeHint", { version: "2.4.0" }),
        ),
      ).toBeVisible();
    },
  );

  it("does not offer a retry for permission denied", async () => {
    setupDialog(undefined, "images", 403);
    await screen.findByText(/req_dependency/);
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.retry") })).toBeNull();
  });

  it("blocks a selected standard image when the project revokes that choice", async () => {
    const user = userEvent.setup();
    const { client } = setupDialog();
    const dialog = within(await screen.findByRole("dialog"));
    await user.type(dialog.getByLabelText(i18n.t("instances:fields.name")), "dev");
    await user.click(
      await dialog.findByRole("combobox", { name: i18n.t("instances:create.runtimeLabel") }),
    );
    await user.click(
      await screen.findByRole("option", { name: i18n.t("instances:create.imageStandard") }),
    );
    vi.mocked(api.projects.listImages).mockResolvedValue({
      items: [],
      can_choose: false,
      can_choose_standard: false,
    } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(
        dialog.getByRole("button", { name: i18n.t("instances:create.submit") }),
      ).toBeDisabled(),
    );
  });

  it("creates an instance with project, class, sandbox target (cold-start notice), and custom image", async () => {
    const user = userEvent.setup();
    const createSpy = vi.spyOn(api.instances, "create").mockResolvedValue({
      instance: { id: "ins_new", name: "dev-t3" },
      operation: { id: "op_1", status: "pending" },
    } as never);
    const { onOpenChange } = setupDialog();

    const dialog = within(await screen.findByRole("dialog"));
    expect(
      await dialog.findByText(i18n.t("instances:create.defaultRuntimeHint", { version: "2.4.0" })),
    ).toBeVisible();

    await user.type(dialog.getByLabelText(i18n.t("instances:fields.name")), "dev-t3");

    await user.click(dialog.getByRole("combobox", { name: i18n.t("instances:create.classLabel") }));
    await user.click(await screen.findByRole("option", { name: /Standard \(standard-2c4g/ }));

    await user.click(
      dialog.getByRole("combobox", { name: i18n.t("instances:create.targetLabel") }),
    );
    await user.click(
      await screen.findByRole("option", { name: /vercel-us.*Vercel Cloud Sandbox/ }),
    );
    expect(await dialog.findByText(i18n.t("instances:create.coldStartTargetNotice"))).toBeVisible();

    await user.click(
      dialog.getByRole("combobox", { name: i18n.t("instances:create.runtimeLabel") }),
    );
    await user.click(await screen.findByRole("option", { name: "Python ML (python-ml)" }));

    await user.click(dialog.getByRole("button", { name: i18n.t("instances:create.submit") }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith({
        headers: expect.objectContaining({
          "X-OpenGent-Tenant": "acme",
          "Idempotency-Key": expect.any(String),
        }),
        body: {
          name: "dev-t3",
          project_id: "prj_1",
          instance_class: "standard-2c4g",
          target_id: "tgt_sb",
          custom_image_id: "img_1",
        },
      }),
    );
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
    expect(mocks.navigate).toHaveBeenCalledWith({
      to: "/t/$tenantSlug/instances/$instanceId",
      params: { tenantSlug: "acme", instanceId: "ins_new" },
    });
  });

  it("displays an inline error when creation fails", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.instances, "create").mockRejectedValue(
      new ApiError(409, "CONFLICT", "name already taken", {}, "req_ins_409"),
    );
    setupDialog();

    const dialog = within(await screen.findByRole("dialog"));
    await user.type(dialog.getByLabelText(i18n.t("instances:fields.name")), "dup-box");
    await user.click(dialog.getByRole("button", { name: i18n.t("instances:create.submit") }));

    expect(await dialog.findByText(/req_ins_409/)).toBeVisible();
  });

  it("renders the full-page CreateInstanceWorkspace with auto-generated name, card pickers, and API snippets", async () => {
    const user = userEvent.setup();
    const createSpy = vi.spyOn(api.instances, "create").mockResolvedValue({
      instance: { id: "ins_ws", name: "amber-forge-11" },
      operation: { id: "op_ws", status: "pending" },
    } as never);
    const onCancel = vi.fn();

    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Core API", slug: "core-api", status: "active", member_count: 2 },
      ],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "cls_1",
          key: "standard-2c4g",
          name: "Standard",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker", "sandbox"],
          allowed_project_ids: [],
          default: true,
        },
      ],
    } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rtv_1", version: "2.4.0", status: "published", is_default: true }],
    } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [{ id: "img_1", key: "python-ml", name: "Python ML" }],
      can_choose: true,
      can_choose_standard: true,
    } as never);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace
          tenant="acme"
          tenantId="tnt_acme"
          initialTemplate="img_1"
          onCancel={onCancel}
        />
      </QueryClientProvider>,
    );

    const nameInput = await screen.findByLabelText(i18n.t("instances:fields.name"));
    expect((nameInput as HTMLInputElement).value).toMatch(/^[a-z]+-[a-z]+-\d{2}$/);
    const pythonCard = await screen.findByRole("radio", { name: /Python ML/ });
    expect(pythonCard).toHaveAttribute("aria-checked", "true");

    await user.click(await screen.findByRole("radio", { name: /Standard/ }));
    await user.click(screen.getByRole("button", { name: /通过 API \/ CLI 创建/ }));
    expect(await screen.findByText(/\/api\/v1\/instances/)).toBeVisible();
    await user.click(screen.getByRole("button", { name: "ogctl" }));
    expect(await screen.findByText(/ogctl tenant call createInstance/)).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("instances:create.submit") }));
    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: expect.objectContaining({
            project_id: "prj_1",
            instance_class: "standard-2c4g",
            custom_image_id: "img_1",
          }),
        }),
      ),
    );
  });

  it("disables incompatible target/class/custom-image combinations and recovers when refreshed state becomes incompatible", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Core API", slug: "core-api", status: "active", member_count: 2 },
      ],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "cls_docker",
          key: "docker-only",
          name: "Docker Only",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: false,
        },
        {
          id: "cls_all",
          key: "standard-2c4g",
          name: "Standard",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker", "sandbox"],
          allowed_project_ids: [],
          default: true,
        },
      ],
    } as never);
    const listTargets = vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        {
          id: "tgt_nocustom",
          name: "sb-no-custom",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: {
            driver: "drv-nocustom",
            hosting: "saas",
            capabilities: { custom_image: false },
          },
        },
      ],
    } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rtv_1", version: "2.4.0", status: "published", is_default: true }],
    } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [{ id: "img_1", key: "python-ml", name: "Python ML" }],
      can_choose: true,
      can_choose_standard: true,
    } as never);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace
          tenant="acme"
          tenantId="tnt_acme"
          initialTemplate="img_1"
          onCancel={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const noCustomTarget = await screen.findByRole("radio", { name: /sb-no-custom/ });
    expect(noCustomTarget).toBeDisabled();

    await user.click(screen.getByRole("radio", { name: /平台标准镜像/ }));
    expect(noCustomTarget).toBeEnabled();
    await user.click(noCustomTarget);
    expect(screen.getByRole("radio", { name: /Python ML/ })).toBeDisabled();
    expect(screen.getByRole("radio", { name: /Docker Only/ })).toBeDisabled();

    await user.click(screen.getByRole("radio", { name: /dk-1/ }));
    await user.click(screen.getByRole("radio", { name: /Docker Only/ }));
    listTargets.mockResolvedValue({
      items: [
        {
          id: "tgt_dk",
          name: "dk-1",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-x", hosting: "saas", capabilities: { custom_image: false } },
        },
      ],
    } as never);
    await client.invalidateQueries();
    expect(
      await screen.findByText(i18n.t("instances:create.classTargetTypeMismatch")),
    ).toBeVisible();
    expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeDisabled();
  });

  it("does not show premature template unavailable warning while project images are still loading", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Core API", slug: "core-api", status: "active", member_count: 2 },
      ],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    let resolveImages!: (v: unknown) => void;
    const listImages = vi
      .spyOn(api.projects, "listImages")
      .mockImplementation(() => new Promise((r) => (resolveImages = r)) as never);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace
          tenant="acme"
          tenantId="tnt_acme"
          initialTemplate="img_1"
          onCancel={vi.fn()}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listImages).toHaveBeenCalled());
    expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeDisabled();
    expect(screen.queryByText(i18n.t("instances:create.selectionUnavailable"))).toBeNull();

    resolveImages({
      items: [{ id: "img_1", key: "python-ml", name: "Python ML" }],
      can_choose: true,
      can_choose_standard: true,
    });
    await waitFor(() =>
      expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeEnabled(),
    );
  });

  it("blocks unsupported sandbox target when effective_default is a custom image even with can_choose=false, and disables incompatible tenant default class", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Core API", slug: "core-api", status: "active", member_count: 2 },
      ],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "cls_docker_def",
          key: "docker-def",
          name: "Docker Default",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: true,
        },
        {
          id: "cls_sb",
          key: "sb-class",
          name: "Sandbox Class",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker", "sandbox"],
          allowed_project_ids: [],
          default: false,
        },
      ],
    } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        {
          id: "tgt_sb_nocustom",
          name: "sb-nocustom",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: {
            driver: "drv-a",
            hosting: "saas",
            capabilities: { custom_image: false },
          },
        },
        {
          id: "tgt_sb_ok",
          name: "sb-ok",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: {
            driver: "drv-b",
            hosting: "saas",
            capabilities: { custom_image: true },
          },
        },
      ],
    } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [{ id: "cim_default", key: "corp-base", name: "Corp Base" }],
      effective_default: { source: "project_default", custom_image_id: "cim_default" },
      can_choose: false,
      can_choose_standard: false,
    } as never);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(await screen.findByRole("radio", { name: /Sandbox Class/ }));
    expect(screen.getByRole("radio", { name: /sb-nocustom/ })).toBeDisabled();
    const okTarget = screen.getByRole("radio", { name: /sb-ok/ });
    expect(okTarget).toBeEnabled();
    await user.click(okTarget);
    expect(screen.getByRole("radio", { name: /租户默认规格/ })).toBeDisabled();
  });

  it("resets template search on project switch and keeps search input visible for zero-match recovery", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_a", name: "Project A", slug: "prj-a", status: "active", member_count: 1 },
        { id: "prj_b", name: "Project B", slug: "prj-b", status: "active", member_count: 1 },
      ],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    const listImages = vi.spyOn(api.projects, "listImages").mockImplementation(async ({ path }) => {
      if (path.project === "prj_b") {
        return {
          items: [{ id: "img_b1", key: "beta-only", name: "Beta Only" }],
          can_choose: true,
          can_choose_standard: true,
        } as never;
      }
      return {
        items: [
          { id: "img_a1", key: "alpha-1", name: "Alpha One" },
          { id: "img_a2", key: "alpha-2", name: "Alpha Two" },
          { id: "img_a3", key: "alpha-3", name: "Alpha Three" },
          { id: "img_a4", key: "alpha-4", name: "Alpha Four" },
        ],
        can_choose: true,
        can_choose_standard: true,
      } as never;
    });

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    const search = await screen.findByPlaceholderText(i18n.t("instances:create.searchTemplates"));
    await user.type(search, "no-such-template");
    const clearButtons = screen.getAllByRole("button", { name: i18n.t("common:actions.clear") });
    expect(clearButtons.length).toBeGreaterThanOrEqual(2);
    await user.click(clearButtons.at(-1)!);
    expect(await screen.findByRole("radio", { name: /Alpha One/ })).toBeVisible();

    await user.type(search, "Alpha One");
    expect(screen.queryByRole("radio", { name: /Alpha Two/ })).toBeNull();

    await user.click(screen.getByRole("combobox", { name: i18n.t("instances:fields.project") }));
    await user.click(await screen.findByRole("option", { name: "Project B" }));
    expect(await screen.findByRole("radio", { name: /Beta Only/ })).toBeVisible();
    expect(listImages).toHaveBeenCalledWith(
      expect.objectContaining({ path: { project: "prj_b" } }),
    );
  });

  it("blocks submit on explicit restricted target while image/class compatibility queries fail, and hides incompatible default-class recovery button", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Core API", slug: "core-api", status: "active", member_count: 2 },
      ],
    } as never);
    const listClasses = vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "cls_def_docker",
          key: "docker-def",
          name: "Docker Default",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: true,
        },
        {
          id: "cls_explicit_docker",
          key: "docker-big",
          name: "Docker Big",
          cpu_millis: 4000,
          memory_bytes: 8 * 1024 ** 3,
          disk_bytes: 40 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: false,
        },
      ],
    } as never);
    const listTargets = vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        {
          id: "tgt_sb_nocustom",
          name: "sb-nocustom",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: {
            driver: "drv-a",
            hosting: "saas",
            capabilities: { custom_image: false },
          },
        },
      ],
    } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    const listImages = vi
      .spyOn(api.projects, "listImages")
      .mockRejectedValueOnce(new ApiError(503, "UNAVAILABLE", "down", {}, "req_img_503"))
      .mockResolvedValue({
        items: [],
        can_choose: true,
        can_choose_standard: true,
      } as never);

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    await user.click(await screen.findByRole("radio", { name: /Docker Big/ }));
    await user.click(screen.getByRole("radio", { name: /dk-1/ }));
    listTargets.mockResolvedValue({
      items: [
        {
          id: "tgt_dk",
          name: "dk-1",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-a", hosting: "saas", capabilities: { custom_image: false } },
        },
      ],
    } as never);
    await client.invalidateQueries();

    const mismatchText = await screen.findByText(
      i18n.t("instances:create.classTargetTypeMismatch"),
    );
    const alertBox = mismatchText.closest("[role=alert]") as HTMLElement;
    expect(
      within(alertBox).queryByRole("button", { name: i18n.t("instances:create.classDefault") }),
    ).toBeNull();
    expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeDisabled();

    listClasses.mockResolvedValue({
      items: [
        {
          id: "cls_any",
          key: "any-def",
          name: "Any Default",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker", "sandbox"],
          allowed_project_ids: [],
          default: true,
        },
      ],
    } as never);
    listImages.mockRejectedValueOnce(new ApiError(503, "UNAVAILABLE", "down", {}, "req_img_503b"));
    await client.invalidateQueries();

    await screen.findByText(/req_img_503b/);
    const defaultClassCard = screen.getByRole("radio", { name: /租户默认规格/ });
    await waitFor(() => expect(defaultClassCard).toBeEnabled());
    await user.click(defaultClassCard);
    expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeDisabled();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.retry") }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeEnabled(),
    );
  });

  it("exposes allow_target_fallback only when sandbox targets apply and sends it on create", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "App", slug: "app", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "cls_1",
          key: "std",
          name: "Standard",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker", "sandbox"],
          allowed_project_ids: [],
          default: true,
        },
      ],
    } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        {
          id: "tgt_sb",
          name: "sb-1",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-a", hosting: "saas", capabilities: { custom_image: true } },
        },
      ],
    } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rt_1", version: "1.0.0", status: "published", is_default: true }],
    } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [],
      can_choose: false,
      can_choose_standard: true,
    } as never);
    const createSpy = vi
      .spyOn(api.instances, "create")
      .mockResolvedValue({ instance: { id: "ins_new", name: "fb-box" } } as never);

    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" onCancel={() => {}} />
      </QueryClientProvider>,
    );

    const fallbackSwitch = await screen.findByRole("switch", {
      name: i18n.t("instances:create.allowTargetFallbackLabel"),
    });
    expect(fallbackSwitch).not.toBeChecked();
    await user.click(fallbackSwitch);
    expect(fallbackSwitch).toBeChecked();

    await user.click(screen.getByRole("radio", { name: /dk-1/ }));
    expect(
      screen.queryByRole("switch", { name: i18n.t("instances:create.allowTargetFallbackLabel") }),
    ).not.toBeInTheDocument();

    await user.click(
      screen.getByRole("radio", { name: new RegExp(i18n.t("instances:create.targetAuto")) }),
    );
    const autoFallback = await screen.findByRole("switch", {
      name: i18n.t("instances:create.allowTargetFallbackLabel"),
    });
    expect(autoFallback).not.toBeChecked();

    await user.click(screen.getByRole("radio", { name: /sb-1/ }));
    const sbFallback = await screen.findByRole("switch", {
      name: i18n.t("instances:create.allowTargetFallbackLabel"),
    });
    expect(sbFallback).not.toBeChecked();
    await user.click(sbFallback);
    expect(sbFallback).toBeChecked();

    const nameInput = screen.getByLabelText(i18n.t("instances:fields.name"));
    await user.clear(nameInput);
    await user.type(nameInput, "fb-box");
    await user.click(screen.getByRole("button", { name: i18n.t("instances:create.submit") }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: expect.objectContaining({
            name: "fb-box",
            project_id: "prj_1",
            target_id: "tgt_sb",
            allow_target_fallback: true,
          }),
        }),
      ),
    );
  });

  it("hides and omits allow_target_fallback on auto-schedule when size or custom image excludes all sandbox targets", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "App", slug: "app", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [
        {
          id: "cls_any",
          key: "std",
          name: "Any",
          cpu_millis: 2000,
          memory_bytes: 4 * 1024 ** 3,
          disk_bytes: 20 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker", "sandbox"],
          allowed_project_ids: [],
          default: true,
        },
        {
          id: "cls_dk",
          key: "docker-only",
          name: "Docker Only",
          cpu_millis: 4000,
          memory_bytes: 8 * 1024 ** 3,
          disk_bytes: 40 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: false,
        },
      ],
    } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        {
          id: "tgt_sb",
          name: "sb-no-img",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-a", hosting: "saas", capabilities: { custom_image: false } },
        },
      ],
    } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rt_1", version: "1.0.0", status: "published", is_default: true }],
    } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [{ id: "img_1", key: "py-dev", name: "Python Dev" }],
      can_choose: true,
      can_choose_standard: true,
    } as never);
    const createSpy = vi
      .spyOn(api.instances, "create")
      .mockResolvedValue({ instance: { id: "ins_no_fb", name: "no-fb-box" } } as never);

    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" onCancel={() => {}} />
      </QueryClientProvider>,
    );

    const fallbackSwitch = await screen.findByRole("switch", {
      name: i18n.t("instances:create.allowTargetFallbackLabel"),
    });
    await user.click(fallbackSwitch);
    expect(fallbackSwitch).toBeChecked();

    await user.click(screen.getByRole("radio", { name: /Docker Only/ }));
    expect(
      screen.queryByRole("switch", { name: i18n.t("instances:create.allowTargetFallbackLabel") }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("radio", { name: /Any/ }));
    expect(
      await screen.findByRole("switch", {
        name: i18n.t("instances:create.allowTargetFallbackLabel"),
      }),
    ).not.toBeChecked();

    await user.click(screen.getByRole("radio", { name: /Python Dev/ }));
    expect(
      screen.queryByRole("switch", { name: i18n.t("instances:create.allowTargetFallbackLabel") }),
    ).not.toBeInTheDocument();

    const nameInput = screen.getByLabelText(i18n.t("instances:fields.name"));
    await user.clear(nameInput);
    await user.type(nameInput, "no-fb-box");
    await user.click(screen.getByRole("button", { name: i18n.t("instances:create.submit") }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: {
            name: "no-fb-box",
            project_id: "prj_1",
            instance_class: "std",
            custom_image_id: "img_1",
          },
        }),
      ),
    );
  });

  it("clears allow_target_fallback when async refreshes drop eligibility and never resurrects it on recovery", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "App", slug: "app", status: "active" }],
    } as never);
    const compatClass = {
      id: "cls_any",
      key: "std",
      name: "Any",
      cpu_millis: 2000,
      memory_bytes: 4 * 1024 ** 3,
      disk_bytes: 20 * 1024 ** 3,
      sandbox_level: "standard",
      allowed_target_types: ["docker", "sandbox"],
      allowed_project_ids: [],
      default: true,
    };
    const dockerOnlyClass = { ...compatClass, allowed_target_types: ["docker"] };
    const classesSpy = vi
      .spyOn(api.instanceClasses, "list")
      .mockResolvedValue({ items: [compatClass] } as never);
    const readySandbox = {
      id: "tgt_sb",
      name: "sb-no-img",
      type: "sandbox",
      status: "ready",
      role: "instances",
      sandbox: { driver: "drv-a", hosting: "saas", capabilities: { custom_image: false } },
    };
    const targetsSpy = vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        readySandbox,
      ],
    } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rt_1", version: "1.0.0", status: "published", is_default: true }],
    } as never);
    const imagesSpy = vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [{ id: "img_1", key: "py-dev", name: "Python Dev" }],
      effective_default: { source: "standard" },
      can_choose: true,
      can_choose_standard: true,
    } as never);

    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceDialog tenant="acme" open onOpenChange={() => {}} />
      </QueryClientProvider>,
    );

    const dialog = within(await screen.findByRole("dialog"));
    const switchName = i18n.t("instances:create.allowTargetFallbackLabel");

    const enableFallback = async () => {
      const sw = await dialog.findByRole("switch", { name: switchName });
      expect(sw).not.toBeChecked();
      await user.click(sw);
      expect(sw).toBeChecked();
    };

    await enableFallback();
    classesSpy.mockResolvedValue({ items: [dockerOnlyClass] } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(dialog.queryByRole("switch", { name: switchName })).not.toBeInTheDocument(),
    );
    classesSpy.mockResolvedValue({ items: [compatClass] } as never);
    await client.invalidateQueries();
    expect(await dialog.findByRole("switch", { name: switchName })).not.toBeChecked();

    await enableFallback();
    targetsSpy.mockRejectedValueOnce(new Error("targets unreachable"));
    await client.invalidateQueries();
    await waitFor(() =>
      expect(dialog.queryByRole("switch", { name: switchName })).not.toBeInTheDocument(),
    );
    targetsSpy.mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        readySandbox,
      ],
    } as never);
    await client.invalidateQueries();
    expect(await dialog.findByRole("switch", { name: switchName })).not.toBeChecked();

    await enableFallback();
    targetsSpy.mockResolvedValue({
      items: [{ id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" }],
    } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(dialog.queryByRole("switch", { name: switchName })).not.toBeInTheDocument(),
    );
    targetsSpy.mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        readySandbox,
      ],
    } as never);
    await client.invalidateQueries();
    expect(await dialog.findByRole("switch", { name: switchName })).not.toBeChecked();

    await enableFallback();
    imagesSpy.mockResolvedValue({
      items: [{ id: "img_1", key: "py-dev", name: "Python Dev" }],
      effective_default: { custom_image_id: "img_1", source: "project_default" },
      can_choose: true,
      can_choose_standard: true,
    } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(dialog.queryByRole("switch", { name: switchName })).not.toBeInTheDocument(),
    );
    imagesSpy.mockResolvedValue({
      items: [{ id: "img_1", key: "py-dev", name: "Python Dev" }],
      effective_default: { source: "standard" },
      can_choose: true,
      can_choose_standard: true,
    } as never);
    await client.invalidateQueries();
    expect(await dialog.findByRole("switch", { name: switchName })).not.toBeChecked();
  });

  it("progressively batches large template lists on search and Show more while keeping the selected template visible", async () => {
    const user = userEvent.setup();
    const images = Array.from({ length: 1000 }, (_, i) => ({
      id: `img_${i}`,
      key: `dev-image-${String(i).padStart(4, "0")}`,
      name: `Dev Image ${String(i).padStart(4, "0")}`,
    }));

    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: images,
      can_choose: true,
      can_choose_standard: true,
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace
          tenant="acme"
          tenantId="tnt_acme"
          initialTemplate="img_900"
          onCancel={vi.fn()}
        />
      </QueryClientProvider>,
    );

    const templateGroup = await screen.findByRole("radiogroup", {
      name: i18n.t("instances:create.runtimeLabel"),
    });
    expect(within(templateGroup).getAllByRole("radio")).toHaveLength(7);
    const selectedRadio = within(templateGroup).getByRole("radio", { name: /Dev Image 0900/ });
    expect(selectedRadio).toHaveAttribute("aria-checked", "true");
    expect(
      screen.getByText(i18n.t("common:table.showingOf", { shown: 7, total: 1002 })),
    ).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(within(templateGroup).getAllByRole("radio")).toHaveLength(31);
    expect(within(templateGroup).getByRole("radio", { name: /Dev Image 0900/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );

    const searchInput = screen.getByPlaceholderText(i18n.t("instances:create.searchTemplates"));
    await user.type(searchInput, "d");
    await waitFor(() => expect(within(templateGroup).getAllByRole("radio")).toHaveLength(25));
    expect(within(templateGroup).getByRole("radio", { name: /Dev Image 0900/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(within(templateGroup).getAllByRole("radio")).toHaveLength(49);

    await user.click(
      screen.getByRole("button", { name: i18n.t("instances:create.showFewerTemplates") }),
    );
    expect(within(templateGroup).getAllByRole("radio")).toHaveLength(25);

    await user.clear(searchInput);
    await waitFor(() => expect(within(templateGroup).getAllByRole("radio")).toHaveLength(7));
  });

  it("hides Show more at the exact 6-card boundary and reveals the 7th card cleanly", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    const listImages = vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: Array.from({ length: 4 }, (_, i) => ({
        id: `img_${i}`,
        key: `img-${i}`,
        name: `Image ${i}`,
      })),
      can_choose: true,
      can_choose_standard: true,
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { unmount } = render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    const group6 = await screen.findByRole("radiogroup", {
      name: i18n.t("instances:create.runtimeLabel"),
    });
    expect(within(group6).getAllByRole("radio")).toHaveLength(6);
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.showMore") })).toBeNull();
    unmount();

    listImages.mockResolvedValue({
      items: Array.from({ length: 5 }, (_, i) => ({
        id: `img_${i}`,
        key: `img-${i}`,
        name: `Image ${i}`,
      })),
      can_choose: true,
      can_choose_standard: true,
    } as never);
    const client2 = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client2}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    const group7 = await screen.findByRole("radiogroup", {
      name: i18n.t("instances:create.runtimeLabel"),
    });
    expect(within(group7).getAllByRole("radio")).toHaveLength(6);
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
    expect(within(group7).getAllByRole("radio")).toHaveLength(7);
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.showMore") })).toBeNull();
  });
});
