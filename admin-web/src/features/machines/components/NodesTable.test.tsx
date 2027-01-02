import "~/i18n";

import type { components } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { Profile, trackSearchRenders } from "~/test/searchRenders";

type Node = components["schemas"]["Node"] & { target?: { id: string; name: string } };

const NODE: Node = {
  id: "nod_1",
  hostname: "worker-1",
  status: "ready",
  cordoned: false,
  draining: false,
  firewall_status: "healthy",
  capacity: { cpu_millis: 8000, memory_bytes: 16 * 1024 ** 3, disk_bytes: 100 * 1024 ** 3 },
  used: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
  running_instances: 3,
  os: "linux",
  arch: "amd64",
  kernel: "6.8.0",
  form_factor: "vm",
  kvm: false,
  cgroup_version: "v2",
  firewall_healthy: true,
  sandbox_runtimes: ["runc"],
  agent_version: "0.4.0",
  last_heartbeat_at: "2026-12-08T00:00:00Z",
  created_at: "2026-12-01T00:00:00Z",
};

function wrap(ui: React.ReactElement) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={qc}>{ui}</QueryClientProvider>);
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("NodesTable high-risk confirmations", () => {
  it("requires confirmation before cordoning or draining a node", async () => {
    const user = userEvent.setup();
    const cordonSpy = vi.spyOn(api.targets, "cordonNode").mockResolvedValue({} as never);
    const drainSpy = vi.spyOn(api.targets, "drainNode").mockResolvedValue({} as never);

    wrap(
      <NodesTable
        tenant="acme"
        targetId="tgt_1"
        nodes={[NODE]}
        isPending={false}
        error={null}
        onRetry={vi.fn()}
        empty={{ title: "Empty" }}
      />,
    );

    const row = await screen.findByRole("row", { name: /worker-1/ });
    await user.click(
      within(row).getByRole("button", { name: /worker-1 的操作|Actions for worker-1/ }),
    );
    await user.click(await screen.findByRole("menuitem", { name: /^封锁$|^Cordon$/ }));

    expect(cordonSpy).not.toHaveBeenCalled();
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: /^封锁$|^Cordon$/ }));
    await waitFor(() => expect(cordonSpy).toHaveBeenCalledTimes(1));

    await user.click(
      within(row).getByRole("button", { name: /worker-1 的操作|Actions for worker-1/ }),
    );
    await user.click(await screen.findByRole("menuitem", { name: /^排空$|^Drain$/ }));

    expect(drainSpy).not.toHaveBeenCalled();
    const drainDialog = await screen.findByRole("alertdialog");
    expect(drainDialog).toHaveTextContent(/3/);
    await user.click(within(drainDialog).getByRole("button", { name: /^排空$|^Drain$/ }));
    await waitFor(() => expect(drainSpy).toHaveBeenCalledTimes(1));
  });

  it("isolates search keystrokes from table rows and filters via precomputed haystacks", async () => {
    const checkSearchRenders = trackSearchRenders();
    const nodes: Node[] = Array.from({ length: 20 }, (_, i) => ({
      ...NODE,
      id: `nod_${i}`,
      hostname: i === 5 ? "abcdef-node" : `worker-${i}`,
      agent_version: i === 5 ? "0.9.1" : "0.4.0",
    }));

    wrap(
      <Profile>
        <NodesTable
          tenant="acme"
          targetId="tgt_1"
          nodes={nodes}
          isPending={false}
          error={null}
          onRetry={vi.fn()}
          empty={{ title: "Empty" }}
        />
      </Profile>,
    );

    await screen.findByText("abcdef-node");
    vi.useFakeTimers();
    try {
      checkSearchRenders();
      act(() => vi.advanceTimersByTime(300));
      expect(screen.getByText("abcdef-node")).toBeVisible();
      expect(screen.queryByText("worker-0")).toBeNull();

      const reset = screen.getByRole("button", { name: /重置筛选|Reset filters/ });
      fireEvent.click(reset);
      expect(screen.getByText("worker-0")).toBeVisible();
    } finally {
      vi.useRealTimers();
    }
  });

  it("mounts zero dropdown menus at rest and restores focus to the trigger after Escape", async () => {
    const user = userEvent.setup();
    const nodes: Node[] = [NODE, { ...NODE, id: "nod_2", hostname: "worker-2" }];
    const { container } = wrap(
      <NodesTable
        tenant="acme"
        targetId="tgt_1"
        nodes={nodes}
        isPending={false}
        error={null}
        onRetry={vi.fn()}
        empty={{ title: "Empty" }}
      />,
    );

    expect(await screen.findByText("worker-1")).toBeVisible();
    expect(container.querySelectorAll('tbody [data-slot="dropdown-menu-trigger"]')).toHaveLength(0);

    const trigger = screen.getByRole("button", { name: /worker-1 的操作|Actions for worker-1/ });
    trigger.focus();
    await user.keyboard("{ArrowDown}");
    expect(await screen.findByRole("menu")).toBeVisible();
    expect(container.querySelectorAll('tbody [data-slot="dropdown-menu-trigger"]')).toHaveLength(1);

    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(
        screen.getByRole("button", { name: /worker-1 的操作|Actions for worker-1/ }),
      ),
    );
  });
});
