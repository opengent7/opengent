import "~/i18n";
import { fillInput } from "~/test/render";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { CreateInstanceWorkspace } from "~/features/instances/components/CreateInstanceDialog";
import { i18n } from "~/i18n";

const mocks = vi.hoisted(() => ({ navigate: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mocks.navigate,
}));

afterEach(() => {
  vi.restoreAllMocks();
  mocks.navigate.mockReset();
});

function setupWorkspace(onCancel = vi.fn(), fail?: string, status = 503) {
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
      <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={onCancel} />
    </QueryClientProvider>,
  );
  return { onCancel, client };
}

describe("CreateInstanceWorkspace", () => {
  it.each(["projects", "classes", "targets", "drivers", "runtimes", "images"])(
    "recovers from %s 503 without changing automatic allocation",
    async (dependency) => {
      const user = userEvent.setup();
      setupWorkspace(undefined, dependency);
      const retry = await screen.findByRole("button", { name: i18n.t("common:actions.retry") });
      const nameInput = screen.getByLabelText(i18n.t("instances:fields.name"));
      await user.clear(nameInput);
      await fillInput(user, nameInput, "dev");
      const submit = screen.getByRole("button", { name: i18n.t("instances:create.submit") });
      if (dependency === "projects") expect(submit).toBeDisabled();
      else expect(submit).toBeEnabled();
      await user.click(retry);
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await waitFor(() => expect(submit).toBeEnabled());
      expect(
        await screen.findByText(
          i18n.t("instances:create.defaultRuntimeHint", { version: "2.4.0" }),
        ),
      ).toBeVisible();
    },
  );

  it("does not offer a retry for permission denied", async () => {
    setupWorkspace(undefined, "images", 403);
    await screen.findByText(/req_dependency/);
    expect(screen.queryByRole("button", { name: i18n.t("common:actions.retry") })).toBeNull();
  });

  it("blocks a selected standard image when the project revokes that choice", async () => {
    const user = userEvent.setup();
    const { client } = setupWorkspace();
    const nameInput = screen.getByLabelText(i18n.t("instances:fields.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "dev");
    await user.click(
      await screen.findByRole("radio", {
        name: new RegExp(i18n.t("instances:create.imageStandard")),
      }),
    );
    vi.mocked(api.projects.listImages).mockResolvedValue({
      items: [],
      can_choose: false,
      can_choose_standard: false,
    } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: i18n.t("instances:create.submit") }),
      ).toBeDisabled(),
    );
  });

  it("creates an instance with project, class, sandbox target (cold-start notice), and custom image", async () => {
    const user = userEvent.setup();
    const createSpy = vi.spyOn(api.instances, "create").mockResolvedValue({
      instance: { id: "ins_new", name: "dev-t3" },
      operation: { id: "op_1", status: "pending" },
    } as never);
    const { onCancel } = setupWorkspace();
    vi.mocked(api.instanceClasses.list).mockResolvedValue({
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
        {
          id: "cls_2",
          key: "large-4c8g",
          name: "Large",
          cpu_millis: 4000,
          memory_bytes: 8 * 1024 ** 3,
          disk_bytes: 40 * 1024 ** 3,
          sandbox_level: "standard",
          allowed_target_types: ["docker", "sandbox"],
          allowed_project_ids: [],
          default: false,
        },
      ],
    } as never);

    expect(
      await screen.findByText(i18n.t("instances:create.defaultRuntimeHint", { version: "2.4.0" })),
    ).toBeVisible();

    const nameInput = screen.getByLabelText(i18n.t("instances:fields.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "dev-t3");

    const stdCard = await screen.findByRole("radio", { name: /Standard/ });
    expect(stdCard).toHaveAttribute("aria-checked", "true");
    expect(stdCard).toHaveTextContent(i18n.t("instances:create.defaultBadge"));
    expect(
      screen.queryByRole("radio", { name: new RegExp(i18n.t("instances:create.classDefault")) }),
    ).toBeNull();

    await user.click(await screen.findByRole("radio", { name: /Large/ }));
    await user.click(await screen.findByRole("radio", { name: /vercel-us.*Vercel Cloud Sandbox/ }));
    expect(await screen.findByText(i18n.t("instances:create.coldStartTargetNotice"))).toBeVisible();
    await user.click(await screen.findByRole("radio", { name: /Python ML/ }));

    await user.click(screen.getByRole("button", { name: i18n.t("instances:create.submit") }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith({
        headers: expect.objectContaining({
          "X-OpenGent-Tenant": "acme",
          "Idempotency-Key": expect.any(String),
        }),
        body: {
          name: "dev-t3",
          project_id: "prj_1",
          instance_class: "large-4c8g",
          target_id: "tgt_sb",
          custom_image_id: "img_1",
        },
      }),
    );
    await waitFor(() => expect(onCancel).toHaveBeenCalledTimes(1));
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
    setupWorkspace();

    const nameInput = await screen.findByLabelText(i18n.t("instances:fields.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "dup-box");
    await user.click(screen.getByRole("button", { name: i18n.t("instances:create.submit") }));

    expect(await screen.findByText(/req_ins_409/)).toBeVisible();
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

    const stdRadio = await screen.findByRole("radio", { name: /Standard/ });
    expect(stdRadio).toHaveAttribute("aria-checked", "true");
    await user.click(stdRadio);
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
            custom_image_id: "img_1",
          }),
        }),
      ),
    );
    expect(createSpy.mock.calls[0]![0].body).not.toHaveProperty("instance_class");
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
    expect(screen.getByRole("radio", { name: /Docker Default/ })).toBeDisabled();
    expect(
      screen.queryByRole("heading", { name: i18n.t("instances:create.stepTemplateTitle") }),
    ).toBeNull();
    expect(screen.queryByText(i18n.t("instances:create.stepTemplateTitle"))).toBeNull();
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
    await fillInput(user, search, "no-such-template");
    const clearButtons = screen.getAllByRole("button", { name: i18n.t("common:actions.clear") });
    expect(clearButtons.length).toBeGreaterThanOrEqual(2);
    await user.click(clearButtons.at(-1)!);
    expect(await screen.findByRole("radio", { name: /Alpha One/ })).toBeVisible();

    await fillInput(user, search, "Alpha One");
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
    const defaultClassCard = screen.getByRole("radio", { name: /Any Default/ });
    await waitFor(() => expect(defaultClassCard).toBeEnabled());
    await user.click(defaultClassCard);
    expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeDisabled();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.retry") }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: i18n.t("instances:create.submit") })).toBeEnabled(),
    );
  });

  it("exposes allow_target_fallback only on auto-schedule when at least 2 sandbox targets are eligible and sends it on create", async () => {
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
    const listTargets = vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        {
          id: "tgt_sb1",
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

    await screen.findByRole("radio", { name: /sb-1/ });
    expect(
      screen.queryByRole("button", { name: i18n.t("instances:create.advancedOptions") }),
    ).not.toBeInTheDocument();

    listTargets.mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        {
          id: "tgt_sb1",
          name: "sb-1",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-a", hosting: "saas", capabilities: { custom_image: true } },
        },
        {
          id: "tgt_sb2",
          name: "sb-2",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-b", hosting: "saas", capabilities: { custom_image: true } },
        },
      ],
    } as never);
    await client.invalidateQueries();

    await user.click(
      await screen.findByRole("button", { name: i18n.t("instances:create.advancedOptions") }),
    );
    const fallbackSwitch = await screen.findByRole("switch", {
      name: i18n.t("instances:create.allowTargetFallbackLabel"),
    });
    expect(fallbackSwitch).not.toBeChecked();
    await user.click(fallbackSwitch);
    expect(fallbackSwitch).toBeChecked();

    await user.click(screen.getByRole("radio", { name: /sb-1/ }));
    expect(
      screen.queryByRole("switch", { name: i18n.t("instances:create.allowTargetFallbackLabel") }),
    ).not.toBeInTheDocument();

    await user.click(
      screen.getByRole("radio", { name: new RegExp(i18n.t("instances:create.targetAuto")) }),
    );
    await user.click(
      await screen.findByRole("button", { name: i18n.t("instances:create.advancedOptions") }),
    );
    const autoFallback = await screen.findByRole("switch", {
      name: i18n.t("instances:create.allowTargetFallbackLabel"),
    });
    expect(autoFallback).not.toBeChecked();
    await user.click(autoFallback);
    expect(autoFallback).toBeChecked();

    const nameInput = screen.getByLabelText(i18n.t("instances:fields.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "fb-box");
    await user.click(screen.getByRole("button", { name: i18n.t("instances:create.submit") }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: expect.objectContaining({
            name: "fb-box",
            project_id: "prj_1",
            allow_target_fallback: true,
          }),
        }),
      ),
    );
    expect(createSpy.mock.calls[0]![0].body).not.toHaveProperty("target_id");
  });

  it("hides and omits allow_target_fallback on auto-schedule when size or custom image leaves fewer than 2 sandbox targets", async () => {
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
          id: "tgt_sb1",
          name: "sb-no-img-1",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-a", hosting: "saas", capabilities: { custom_image: false } },
        },
        {
          id: "tgt_sb2",
          name: "sb-img-ok",
          type: "sandbox",
          status: "ready",
          role: "instances",
          sandbox: { driver: "drv-b", hosting: "saas", capabilities: { custom_image: true } },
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

    await user.click(
      await screen.findByRole("button", { name: i18n.t("instances:create.advancedOptions") }),
    );
    const fallbackSwitch = await screen.findByRole("switch", {
      name: i18n.t("instances:create.allowTargetFallbackLabel"),
    });
    await user.click(fallbackSwitch);
    expect(fallbackSwitch).toBeChecked();

    await user.click(screen.getByRole("radio", { name: /Docker Only/ }));
    expect(
      screen.queryByRole("button", { name: i18n.t("instances:create.advancedOptions") }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("radio", { name: /Any/ }));
    await user.click(
      await screen.findByRole("button", { name: i18n.t("instances:create.advancedOptions") }),
    );
    expect(
      await screen.findByRole("switch", {
        name: i18n.t("instances:create.allowTargetFallbackLabel"),
      }),
    ).not.toBeChecked();

    await user.click(screen.getByRole("radio", { name: /Python Dev/ }));
    expect(
      screen.queryByRole("button", { name: i18n.t("instances:create.advancedOptions") }),
    ).not.toBeInTheDocument();

    const nameInput = screen.getByLabelText(i18n.t("instances:fields.name"));
    await user.clear(nameInput);
    await fillInput(user, nameInput, "no-fb-box");
    await user.click(screen.getByRole("button", { name: i18n.t("instances:create.submit") }));

    await waitFor(() =>
      expect(createSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: {
            name: "no-fb-box",
            project_id: "prj_1",
            custom_image_id: "img_1",
          },
        }),
      ),
    );
  });

  it("clears allow_target_fallback when async refreshes drop eligibility below 2 sandbox targets and never resurrects it on recovery", async () => {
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
    const readySandboxA = {
      id: "tgt_sb_a",
      name: "sb-no-img-a",
      type: "sandbox",
      status: "ready",
      role: "instances",
      sandbox: { driver: "drv-a", hosting: "saas", capabilities: { custom_image: false } },
    };
    const readySandboxB = {
      id: "tgt_sb_b",
      name: "sb-no-img-b",
      type: "sandbox",
      status: "ready",
      role: "instances",
      sandbox: { driver: "drv-b", hosting: "saas", capabilities: { custom_image: false } },
    };
    const twoSandboxes = [
      { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
      readySandboxA,
      readySandboxB,
    ];
    const targetsSpy = vi.spyOn(api.targets, "list").mockResolvedValue({
      items: twoSandboxes,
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
        <CreateInstanceWorkspace tenant="acme" onCancel={() => {}} />
      </QueryClientProvider>,
    );

    const advName = i18n.t("instances:create.advancedOptions");
    const switchName = i18n.t("instances:create.allowTargetFallbackLabel");

    const openAndAssertUnchecked = async () => {
      const advBtn = await screen.findByRole("button", { name: advName });
      if (advBtn.getAttribute("aria-expanded") !== "true") {
        await user.click(advBtn);
      }
      const sw = await screen.findByRole("switch", { name: switchName });
      expect(sw).not.toBeChecked();
      return sw;
    };

    const enableFallback = async () => {
      const sw = await openAndAssertUnchecked();
      await user.click(sw);
      expect(sw).toBeChecked();
    };

    await enableFallback();
    classesSpy.mockResolvedValue({ items: [dockerOnlyClass] } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: advName })).not.toBeInTheDocument(),
    );
    classesSpy.mockResolvedValue({ items: [compatClass] } as never);
    await client.invalidateQueries();
    await openAndAssertUnchecked();

    await enableFallback();
    targetsSpy.mockRejectedValueOnce(new Error("targets unreachable"));
    await client.invalidateQueries();
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: advName })).not.toBeInTheDocument(),
    );
    targetsSpy.mockResolvedValue({ items: twoSandboxes } as never);
    await client.invalidateQueries();
    await openAndAssertUnchecked();

    await enableFallback();
    targetsSpy.mockResolvedValue({
      items: [
        { id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" },
        readySandboxA,
      ],
    } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: advName })).not.toBeInTheDocument(),
    );
    targetsSpy.mockResolvedValue({ items: twoSandboxes } as never);
    await client.invalidateQueries();
    await openAndAssertUnchecked();

    await enableFallback();
    imagesSpy.mockResolvedValue({
      items: [{ id: "img_1", key: "py-dev", name: "Python Dev" }],
      effective_default: { custom_image_id: "img_1", source: "project_default" },
      can_choose: true,
      can_choose_standard: true,
    } as never);
    await client.invalidateQueries();
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: advName })).not.toBeInTheDocument(),
    );
    imagesSpy.mockResolvedValue({
      items: [{ id: "img_1", key: "py-dev", name: "Python Dev" }],
      effective_default: { source: "standard" },
      can_choose: true,
      can_choose_standard: true,
    } as never);
    await client.invalidateQueries();
    await openAndAssertUnchecked();
  });

  it("places project in Step 1 before size/machine and skips sandbox driver query for Docker-only tenants", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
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
          allowed_target_types: ["docker"],
          allowed_project_ids: [],
          default: true,
        },
      ],
    } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [{ id: "tgt_dk", name: "dk-1", type: "docker", status: "ready", role: "instances" }],
    } as never);
    const listDrivers = vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [],
      relay_available: false,
      relay_selectable: false,
    });
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rt_1", version: "2.4.0", status: "published", is_default: true }],
    } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [],
      can_choose: false,
      can_choose_standard: false,
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    const projectSelect = await screen.findByRole("combobox", {
      name: i18n.t("instances:fields.project"),
    });
    const sizeGroup = await screen.findByRole("radiogroup", {
      name: i18n.t("instances:create.classLabel"),
    });
    expect(
      projectSelect.compareDocumentPosition(sizeGroup) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();

    expect(listDrivers).not.toHaveBeenCalled();
    expect(
      screen.queryByText(
        i18n.t("instances:create.emptyDependency", { label: i18n.t("machines:sandbox.driver") }),
      ),
    ).toBeNull();
    expect(screen.queryByText(i18n.t("instances:create.stepTemplateTitle"))).toBeNull();
    expect(
      screen.getByText(i18n.t("instances:create.defaultRuntimeHint", { version: "2.4.0" })),
    ).toBeVisible();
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
    await fillInput(user, searchInput, "d");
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

  it("caps and searches large size and machine lists while keeping selected items visible", async () => {
    const user = userEvent.setup();
    const classes = Array.from({ length: 120 }, (_, i) => ({
      id: `cls_${i}`,
      key: `size-${String(i).padStart(3, "0")}`,
      name: `Size ${String(i).padStart(3, "0")}`,
      cpu_millis: 2000,
      memory_bytes: 4 * 1024 ** 3,
      disk_bytes: 20 * 1024 ** 3,
      sandbox_level: "standard",
      allowed_target_types: ["docker", "sandbox"],
      allowed_project_ids: [],
      default: i === 100,
    }));
    const targets = Array.from({ length: 120 }, (_, i) => ({
      id: `tgt_${String(i).padStart(3, "0")}`,
      name: `machine-${String(i).padStart(3, "0")}`,
      type: i % 2 === 0 ? "sandbox" : "docker",
      status: "ready",
      role: "instances",
      ...(i % 2 === 0
        ? {
            sandbox: {
              driver: "drv-fast",
              hosting: "saas",
              capabilities: { custom_image: true, hibernate: "pause" },
            },
          }
        : {}),
    }));

    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: classes } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: targets } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [
        {
          driver: "drv-fast",
          display_name: "Fast Cloud Sandbox",
          hosting: ["saas"],
          egress_modes: ["tunnel"],
          capabilities: { custom_image: true },
          limits: { max_cpu_millis: 0, max_memory_bytes: 0, max_disk_bytes: 0 },
        },
      ],
      relay_available: false,
      relay_selectable: false,
    } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rt_1", version: "2.4.0", status: "published", is_default: true }],
    } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [],
      can_choose: false,
      can_choose_standard: false,
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    const classGroup = await screen.findByRole("radiogroup", {
      name: i18n.t("instances:create.classLabel"),
    });
    expect(within(classGroup).getAllByRole("radio")).toHaveLength(7);
    expect(within(classGroup).getByRole("radio", { name: /Size 100/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );

    const targetGroup = screen.getByRole("radiogroup", {
      name: i18n.t("instances:create.targetLabel"),
    });
    expect(within(targetGroup).getAllByRole("radio")).toHaveLength(6);
    expect(
      await within(targetGroup).findByRole("radio", { name: /machine-000.*Fast Cloud Sandbox/ }),
    ).toBeVisible();

    const targetSearch = screen.getByPlaceholderText(i18n.t("machines:searchTargetsPlaceholder"));
    await fillInput(user, targetSearch, "machine-115");
    await waitFor(() =>
      expect(within(targetGroup).getByRole("radio", { name: /machine-115/ })).toBeVisible(),
    );
    await user.click(within(targetGroup).getByRole("radio", { name: /machine-115/ }));
    await user.clear(targetSearch);
    await waitFor(() => expect(within(targetGroup).getAllByRole("radio")).toHaveLength(7));
    expect(within(targetGroup).getByRole("radio", { name: /machine-115/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );

    const classSearch = screen.getByPlaceholderText(i18n.t("common:search.placeholderGeneric"));
    await fillInput(user, classSearch, "size-088");
    await waitFor(() =>
      expect(within(classGroup).getByRole("radio", { name: /Size 088/ })).toBeVisible(),
    );
    await user.click(within(classGroup).getByRole("radio", { name: /Size 088/ }));
    await user.clear(classSearch);
    await waitFor(() => expect(within(classGroup).getAllByRole("radio")).toHaveLength(7));
    expect(within(classGroup).getByRole("radio", { name: /Size 088/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("keeps selected size and machine (including synthetic default and Auto) visible and checked under non-matching search queries", async () => {
    const user = userEvent.setup();
    const classes = Array.from({ length: 40 }, (_, i) => ({
      id: `cls_${i}`,
      key: `size-${String(i).padStart(3, "0")}`,
      name: `Size ${String(i).padStart(3, "0")}`,
      cpu_millis: 2000,
      memory_bytes: 4 * 1024 ** 3,
      disk_bytes: 20 * 1024 ** 3,
      sandbox_level: "standard",
      allowed_target_types: ["docker"],
      allowed_project_ids: [],
      default: false,
    }));
    const targets = Array.from({ length: 40 }, (_, i) => ({
      id: `tgt_${String(i).padStart(3, "0")}`,
      name: `machine-${String(i).padStart(3, "0")}`,
      type: "docker",
      status: "ready",
      role: "instances",
    }));

    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: classes } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: targets } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({
      items: [{ id: "rt_1", version: "2.4.0", status: "published", is_default: true }],
    } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [],
      can_choose: false,
      can_choose_standard: false,
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    const classGroup = await screen.findByRole("radiogroup", {
      name: i18n.t("instances:create.classLabel"),
    });
    const targetGroup = screen.getByRole("radiogroup", {
      name: i18n.t("instances:create.targetLabel"),
    });
    const classSearch = screen.getByPlaceholderText(i18n.t("common:search.placeholderGeneric"));
    const targetSearch = screen.getByPlaceholderText(i18n.t("machines:searchTargetsPlaceholder"));

    await fillInput(user, classSearch, "zzz-no-match");
    await fillInput(user, targetSearch, "zzz-no-match");
    await waitFor(() => expect(within(classGroup).getAllByRole("radio")).toHaveLength(1));
    expect(
      within(classGroup).getByRole("radio", {
        name: new RegExp(i18n.t("instances:create.classDefault")),
      }),
    ).toHaveAttribute("aria-checked", "true");
    await waitFor(() => expect(within(targetGroup).getAllByRole("radio")).toHaveLength(1));
    expect(
      within(targetGroup).getByRole("radio", {
        name: new RegExp(i18n.t("instances:create.targetAuto")),
      }),
    ).toHaveAttribute("aria-checked", "true");

    await user.clear(classSearch);
    await user.clear(targetSearch);
    await fillInput(user, classSearch, "size-035");
    await user.click(await within(classGroup).findByRole("radio", { name: /Size 035/ }));
    await fillInput(user, targetSearch, "machine-035");
    await user.click(await within(targetGroup).findByRole("radio", { name: /machine-035/ }));

    await user.clear(classSearch);
    await fillInput(user, classSearch, "zzz-no-match");
    await waitFor(() => expect(within(classGroup).getAllByRole("radio")).toHaveLength(1));
    expect(within(classGroup).getByRole("radio", { name: /Size 035/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );

    await user.clear(targetSearch);
    await fillInput(user, targetSearch, "zzz-no-match");
    await waitFor(() => expect(within(targetGroup).getAllByRole("radio")).toHaveLength(1));
    expect(within(targetGroup).getByRole("radio", { name: /machine-035/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );

    await user.clear(classSearch);
    await fillInput(user, classSearch, "size-00");
    await waitFor(() =>
      expect(within(classGroup).getByRole("radio", { name: /Size 000/ })).toBeVisible(),
    );
    expect(within(classGroup).getByRole("radio", { name: /Size 035/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );

    await user.clear(targetSearch);
    await fillInput(user, targetSearch, "machine-00");
    await waitFor(() =>
      expect(within(targetGroup).getByRole("radio", { name: /machine-000/ })).toBeVisible(),
    );
    expect(within(targetGroup).getByRole("radio", { name: /machine-035/ })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("assigns unique name input IDs when two CreateInstanceWorkspace forms are mounted simultaneously", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.runtimes, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.projects, "listImages").mockResolvedValue({
      items: [],
      can_choose: false,
      can_choose_standard: false,
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <CreateInstanceWorkspace tenant="acme" tenantId="tnt_acme" onCancel={vi.fn()} />
        <CreateInstanceWorkspace tenant="beta" tenantId="tnt_beta" onCancel={vi.fn()} />
      </QueryClientProvider>,
    );

    const inputs = await screen.findAllByLabelText(i18n.t("instances:fields.name"));
    expect(inputs).toHaveLength(2);
    const id0 = inputs[0]!.getAttribute("id");
    const id1 = inputs[1]!.getAttribute("id");
    expect(id0).toBeTruthy();
    expect(id1).toBeTruthy();
    expect(id0).not.toBe(id1);
  });
});
