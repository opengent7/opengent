import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { MigrateInstanceDialog } from "~/features/instances/components/MigrateInstanceDialog";
import { i18n } from "~/i18n";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const INSTANCE: components["schemas"]["Instance"] = {
  id: "ins_1",
  name: "dev-box",
  project_id: "prj_1",
  owner_id: "usr_1",
  state: "running",
  desired_state: "running",
  status_reason: "",
  status_message: "",
  target_id: "tgt_src",
  instance_class: "standard-2c4g",
  resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
  runtime_version_id: "rt_1",
  pinned: false,
  created_at: "2026-12-20T08:00:00Z",
  updated_at: "2026-12-20T08:00:00Z",
};

const TARGETS: components["schemas"]["Target"][] = [
  {
    id: "tgt_src",
    name: "source-box",
    type: "docker",
    access_mode: "agent",
    pool: false,
    status: "ready",
    visibility: "tenant",
    project_ids: [],
    labels: {},
    min_sandbox_level: "standard",
    nodes_ready: 1,
    nodes_total: 1,
    created_at: "2026-12-01T00:00:00Z",
  },
  {
    id: "tgt_dst",
    name: "dest-cloud",
    type: "sandbox",
    access_mode: "api",
    pool: false,
    status: "ready",
    visibility: "tenant",
    project_ids: [],
    labels: {},
    min_sandbox_level: "standard",
    nodes_ready: 0,
    nodes_total: 0,
    sandbox: {
      driver: "e2b",
      hosting: "saas",
      capabilities: {
        persistence: "disk",
        hibernate: "pause",
        egress: "tunnel",
        hosting: "saas",
        user_isolation: true,
        custom_image: true,
        max_run_seconds: 86400,
      },
    } as never,
    created_at: "2026-12-01T00:00:00Z",
  },
  {
    id: "tgt_track2b",
    name: "isolated-false-box",
    type: "sandbox",
    access_mode: "api",
    pool: false,
    status: "ready",
    visibility: "tenant",
    project_ids: [],
    labels: {},
    min_sandbox_level: "standard",
    nodes_ready: 0,
    nodes_total: 0,
    sandbox: {
      driver: "daytona",
      hosting: "saas",
      capabilities: {
        persistence: "pause",
        hibernate: "stop",
        egress: "tunnel",
        hosting: "saas",
        user_isolation: false,
        custom_image: false,
        max_run_seconds: 3600,
      },
    } as never,
    created_at: "2026-12-01T00:00:00Z",
  },
];

function renderDialog(onClose = vi.fn()) {
  const rootRoute = createRootRoute({ component: Outlet });
  const detailRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/instances/$instanceId",
    component: () => (
      <MigrateInstanceDialog
        tenant="acme"
        instance={INSTANCE}
        sourceTargetName="source-box"
        onClose={onClose}
      />
    ),
  });
  const opRoute = createRoute({
    getParentRoute: () => rootRoute,
    path: "/t/$tenantSlug/operations/$operationId",
    component: () => null,
  });
  const router = createRouter({
    routeTree: rootRoute.addChildren([detailRoute, opRoute]),
    history: createMemoryHistory({ initialEntries: ["/t/acme/instances/ins_1"] }),
  });
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  );
  return { qc, onClose };
}

describe("MigrateInstanceDialog", () => {
  it("submits zero-loss offline_park migration excluding current target and disabling Track 2B targets", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: TARGETS } as never);
    vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({ items: [] } as never);
    const migrateSpy = vi.spyOn(api.instances, "migrateTarget").mockResolvedValue({
      migration_id: "mig_1",
      operation_id: "op_1",
      instance_id: "ins_1",
      source_target_id: "tgt_src",
      destination_target_id: "tgt_dst",
      activation_mode: "offline_park",
      rpo_mode: "fresh_capture",
      phase: "freeze_and_capture",
    });

    const { onClose } = renderDialog();
    const dialog = await screen.findByRole("dialog");

    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("instances:migrate.confirm"),
    });
    expect(confirmBtn).toBeDisabled();

    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("instances:migrate.destinationLabel"),
      }),
    );
    expect(await screen.findByRole("option", { name: /isolated-false-box/ })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    expect(screen.queryByRole("option", { name: /source-box/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: /dest-cloud/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());

    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("instances:migrate.activationModeLabel"),
      }),
    );
    await user.click(
      await screen.findByRole("option", { name: i18n.t("instances:migrate.modes.offline_park") }),
    );

    expect(confirmBtn).toBeEnabled();
    await user.click(confirmBtn);

    await waitFor(() =>
      expect(migrateSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          path: { instance: "ins_1" },
          headers: expect.objectContaining({ "X-OpenGent-Tenant": "acme" }),
          body: {
            destination_target_id: "tgt_dst",
            activation_mode: "offline_park",
          },
        }),
      ),
    );
    await waitFor(() => expect(onClose).toHaveBeenCalled());
  });

  it("requires explicit point-in-time authorization when a snapshot is selected", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: TARGETS } as never);
    vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: [
        {
          id: "snp_good",
          status: "available",
          trigger: "manual",
          size_bytes: 1024,
          created_at: "2026-12-26T08:00:00Z",
        },
      ],
    } as never);
    const migrateSpy = vi.spyOn(api.instances, "migrateTarget").mockResolvedValue({
      migration_id: "mig_2",
      operation_id: "op_2",
      instance_id: "ins_1",
      source_target_id: "tgt_src",
      destination_target_id: "tgt_dst",
      activation_mode: "online",
      rpo_mode: "explicit_snapshot",
      phase: "provision_candidate",
    });

    renderDialog();
    const dialog = await screen.findByRole("dialog");

    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("instances:migrate.destinationLabel"),
      }),
    );
    await user.click(await screen.findByRole("option", { name: /dest-cloud/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());

    await user.click(
      within(dialog).getByRole("combobox", { name: i18n.t("instances:migrate.snapshotLabel") }),
    );
    await user.click(await screen.findByRole("option", { name: /snp_good/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());

    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("instances:migrate.confirm"),
    });
    expect(confirmBtn).toBeDisabled();

    await user.click(
      within(dialog).getByRole("switch", {
        name: i18n.t("instances:migrate.allowPointInTimeLabel"),
      }),
    );
    expect(confirmBtn).toBeEnabled();
    await user.click(confirmBtn);

    await waitFor(() =>
      expect(migrateSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          body: {
            destination_target_id: "tgt_dst",
            activation_mode: "online",
            source_snapshot_id: "snp_good",
            allow_point_in_time_snapshot: true,
          },
        }),
      ),
    );
  });

  it("resets point-in-time authorization when switching snapshots and blocks submit if selected snapshot becomes unavailable", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: TARGETS } as never);
    const listSnaps = vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: [
        {
          id: "snp_a",
          status: "available",
          trigger: "manual",
          size_bytes: 1024,
          created_at: "2026-12-26T08:00:00Z",
        },
        {
          id: "snp_b",
          status: "available",
          trigger: "manual",
          size_bytes: 2048,
          created_at: "2026-12-26T09:00:00Z",
        },
      ],
    } as never);

    const { qc } = renderDialog();
    const dialog = await screen.findByRole("dialog");

    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("instances:migrate.destinationLabel"),
      }),
    );
    await user.click(await screen.findByRole("option", { name: /dest-cloud/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());

    await user.click(
      within(dialog).getByRole("combobox", { name: i18n.t("instances:migrate.snapshotLabel") }),
    );
    await user.click(await screen.findByRole("option", { name: /snp_a/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());

    const authSwitch = within(dialog).getByRole("switch", {
      name: i18n.t("instances:migrate.allowPointInTimeLabel"),
    });
    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("instances:migrate.confirm"),
    });
    await user.click(authSwitch);
    expect(confirmBtn).toBeEnabled();

    await user.click(
      within(dialog).getByRole("combobox", { name: i18n.t("instances:migrate.snapshotLabel") }),
    );
    await user.click(await screen.findByRole("option", { name: /snp_b/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());

    expect(
      within(dialog).getByRole("switch", {
        name: i18n.t("instances:migrate.allowPointInTimeLabel"),
      }),
    ).not.toBeChecked();
    expect(confirmBtn).toBeDisabled();

    await user.click(
      within(dialog).getByRole("switch", {
        name: i18n.t("instances:migrate.allowPointInTimeLabel"),
      }),
    );
    expect(confirmBtn).toBeEnabled();

    listSnaps.mockResolvedValue({
      items: [
        {
          id: "snp_b",
          status: "deleting",
          trigger: "manual",
          size_bytes: 2048,
          created_at: "2026-12-26T09:00:00Z",
        },
      ],
    } as never);
    await qc.invalidateQueries();

    expect(
      await within(dialog).findByText(i18n.t("instances:migrate.snapshotUnavailable")),
    ).toBeVisible();
    expect(confirmBtn).toBeDisabled();
  });

  it("loads next snapshot page via Load more and surfaces snapshot query errors without blocking auto capture", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: TARGETS } as never);
    const listSnaps = vi
      .spyOn(api.snapshots, "listInstance")
      .mockRejectedValueOnce(new Error("boom"))
      .mockResolvedValueOnce({
        items: [
          {
            id: "snp_page1",
            status: "available",
            trigger: "manual",
            size_bytes: 1024,
            created_at: "2026-12-26T08:00:00Z",
          },
        ],
        next_page_token: "cursor_2",
      } as never)
      .mockResolvedValueOnce({
        items: [
          {
            id: "snp_page2",
            status: "available",
            trigger: "manual",
            size_bytes: 4096,
            created_at: "2026-12-25T08:00:00Z",
          },
        ],
      } as never);

    renderDialog();
    const dialog = await screen.findByRole("dialog");

    expect(
      await within(dialog).findByText(i18n.t("instances:migrate.snapshotsLoadFailedTitle")),
    ).toBeVisible();
    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("instances:migrate.destinationLabel"),
      }),
    );
    await user.click(await screen.findByRole("option", { name: /dest-cloud/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());
    expect(
      within(dialog).getByRole("button", { name: i18n.t("instances:migrate.confirm") }),
    ).toBeEnabled();

    await user.click(within(dialog).getByRole("button", { name: i18n.t("common:actions.retry") }));
    const loadMoreBtn = await within(dialog).findByRole("button", {
      name: i18n.t("instances:migrate.loadMoreSnapshots"),
    });
    await user.click(loadMoreBtn);
    await waitFor(() => expect(listSnaps).toHaveBeenCalledTimes(3));

    await user.click(
      within(dialog).getByRole("combobox", { name: i18n.t("instances:migrate.snapshotLabel") }),
    );
    expect(await screen.findByRole("option", { name: /snp_page2/ })).toBeVisible();
  });

  it("blocks submit when cached targets or explicit snapshots fail on background refetch and recovers cleanly", async () => {
    const user = userEvent.setup();
    const listTargets = vi
      .spyOn(api.targets, "list")
      .mockResolvedValue({ items: TARGETS } as never);
    const listSnaps = vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: [
        {
          id: "snp_cached",
          status: "available",
          trigger: "manual",
          size_bytes: 1024,
          created_at: "2026-12-26T08:00:00Z",
        },
      ],
    } as never);

    const { qc } = renderDialog();
    const dialog = await screen.findByRole("dialog");
    const confirmBtn = within(dialog).getByRole("button", {
      name: i18n.t("instances:migrate.confirm"),
    });

    await user.click(
      within(dialog).getByRole("combobox", {
        name: i18n.t("instances:migrate.destinationLabel"),
      }),
    );
    await user.click(await screen.findByRole("option", { name: /dest-cloud/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());
    expect(confirmBtn).toBeEnabled();

    listTargets.mockRejectedValueOnce(new Error("targets refresh failed"));
    await qc.invalidateQueries();
    await waitFor(() => expect(confirmBtn).toBeDisabled());
    expect(
      within(dialog).queryByRole("combobox", {
        name: i18n.t("instances:migrate.destinationLabel"),
      }),
    ).not.toBeInTheDocument();

    listTargets.mockResolvedValue({ items: TARGETS } as never);
    await user.click(within(dialog).getByRole("button", { name: i18n.t("common:actions.retry") }));
    await waitFor(() => expect(confirmBtn).toBeEnabled());

    await user.click(
      within(dialog).getByRole("combobox", { name: i18n.t("instances:migrate.snapshotLabel") }),
    );
    await user.click(await screen.findByRole("option", { name: /snp_cached/ }));
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());
    await user.click(
      within(dialog).getByRole("switch", {
        name: i18n.t("instances:migrate.allowPointInTimeLabel"),
      }),
    );
    expect(confirmBtn).toBeEnabled();

    listSnaps.mockRejectedValueOnce(new Error("snapshots refresh failed"));
    await qc.invalidateQueries();
    expect(
      await within(dialog).findByText(i18n.t("instances:migrate.snapshotsLoadFailedTitle")),
    ).toBeVisible();
    expect(confirmBtn).toBeDisabled();

    await user.click(
      within(dialog).getByRole("combobox", { name: i18n.t("instances:migrate.snapshotLabel") }),
    );
    await user.click(
      await screen.findByRole("option", { name: i18n.t("instances:migrate.snapshotAuto") }),
    );
    await waitFor(() => expect(screen.queryByRole("listbox")).not.toBeInTheDocument());
    expect(confirmBtn).toBeEnabled();

    listSnaps.mockResolvedValue({
      items: [
        {
          id: "snp_cached",
          status: "available",
          trigger: "manual",
          size_bytes: 1024,
          created_at: "2026-12-26T08:00:00Z",
        },
      ],
    } as never);
    await user.click(within(dialog).getByRole("button", { name: i18n.t("common:actions.retry") }));
    await waitFor(() =>
      expect(
        within(dialog).queryByText(i18n.t("instances:migrate.snapshotsLoadFailedTitle")),
      ).not.toBeInTheDocument(),
    );
    expect(confirmBtn).toBeEnabled();
  });
});
