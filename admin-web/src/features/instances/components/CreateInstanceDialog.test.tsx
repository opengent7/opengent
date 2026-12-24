import "~/i18n";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api, ApiError } from "~/api/client";
import { CreateInstanceDialog } from "~/features/instances/components/CreateInstanceDialog";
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
});
