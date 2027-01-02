import type { components } from "@opengent/sdk";
import { act, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { machineKeys } from "~/features/machines/api";
import { NodesPage } from "~/features/machines/components/NodesPage";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));
vi.mock("~/features/access/useCan", () => ({ useCan: () => true }));

type Target = components["schemas"]["Target"];

function makeSandboxTarget(index: number): Target {
  return {
    id: `tgt_sb_${index}`,
    name: `sandbox-${String(index).padStart(3, "0")}`,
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
    created_at: "2026-12-01T00:00:00Z",
    sandbox: {
      driver: "drv-cloud",
      hosting: "saas",
      max_concurrency: 10,
      running_instances: 1,
      capabilities: { custom_image: true, fork: true },
    },
  } as unknown as Target;
}

afterEach(() => vi.restoreAllMocks());

describe("NodesPage", () => {
  it("virtualizes large managed sandbox lists and isolates them from node polling updates", async () => {
    const dockerTarget = {
      id: "tgt_dk",
      name: "docker-main",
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
      created_at: "2026-12-01T00:00:00Z",
    } as unknown as Target;
    const sandboxes = Array.from({ length: 120 }, (_, i) => makeSandboxTarget(i));
    let callCount = 0;
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [dockerTarget, ...sandboxes] });
    vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
      items: [{ driver: "drv-cloud", display_name: "Cloud Sandbox", hosting: ["saas"] }],
    } as never);
    vi.spyOn(api.targets, "listNodes").mockImplementation(async () => {
      callCount += 1;
      return {
        items: [
          {
            id: "nod_1",
            hostname: `worker-v${callCount}`,
            status: "ready",
            cordoned: false,
            draining: false,
            firewall_status: "healthy",
            capacity: {
              cpu_millis: 8000,
              memory_bytes: 16 * 1024 ** 3,
              disk_bytes: 100 * 1024 ** 3,
            },
            used: { cpu_millis: 1000, memory_bytes: 2 * 1024 ** 3, disk_bytes: 10 * 1024 ** 3 },
            running_instances: 1,
            os: "linux",
            arch: "amd64",
            kernel: "6.8.0",
            form_factor: "vm",
            sandbox_runtimes: ["runc"],
            agent_version: "0.4.0",
            last_heartbeat_at: "2026-12-08T00:00:00Z",
            created_at: "2026-12-01T00:00:00Z",
          },
        ],
      } as never;
    });

    const { container, queryClient } = renderWithQueryClient(<NodesPage tenant="acme" />);
    expect(await screen.findByText("worker-v1")).toBeVisible();
    expect(screen.getByText("sandbox-000")).toBeVisible();
    expect(screen.getAllByText("Cloud Sandbox").length).toBeGreaterThan(0);
    expect(screen.queryByText("sandbox-119")).toBeNull();

    const list = container.querySelector("ul")!;
    const renderedRows = list.querySelectorAll("li:not([aria-hidden='true'])");
    expect(renderedRows.length).toBeGreaterThan(0);
    expect(renderedRows.length).toBeLessThan(40);
    const firstRowBeforePoll = renderedRows[0];

    await act(async () => {
      await queryClient.refetchQueries({ queryKey: machineKeys.allNodes("acme") });
    });

    await waitFor(() => expect(screen.getByText("worker-v2")).toBeVisible());
    expect(list.querySelectorAll("li:not([aria-hidden='true'])")[0]).toBe(firstRowBeforePoll);
  });
});
