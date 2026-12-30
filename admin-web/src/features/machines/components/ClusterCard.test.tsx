import type { components } from "@opengent/sdk";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vite-plus/test";

import { ClusterCard } from "~/features/machines/components/ClusterCard";
import "~/i18n";

type ClusterNode = components["schemas"]["ClusterNode"];

function makeNode(name: string, ready = true): ClusterNode {
  return {
    name,
    ready,
    arch: "arm64",
    os_image: "Ubuntu 24.04",
    kernel: "6.8.0",
    container_runtime: "containerd://2.0.0",
    allocatable: { cpu_millis: 4000, memory_bytes: 8589934592, disk_bytes: 0 },
  };
}

describe("ClusterCard", () => {
  it("renders true ready/total counts and truncation notice when nodes_truncated is true", () => {
    render(
      <ClusterCard
        cluster={{
          version: "v1.32.0",
          nodes_truncated: true,
          node_count: 501,
          ready_node_count: 501,
          nodes: [makeNode("node-1"), makeNode("node-2")],
        }}
      />,
    );
    expect(screen.getByText(/501 \/ 501/)).toBeVisible();
    expect(screen.getByText(/仅展示前 2 个。/)).toBeVisible();
  });

  it("avoids reporting 500 as the full cluster total on legacy truncated snapshots without node_count", () => {
    const nodes = Array.from({ length: 500 }, (_, i) => makeNode(`n-${i}`));
    render(<ClusterCard cluster={{ version: "v1.31.0", nodes_truncated: true, nodes }} />);
    expect(screen.getByText(/仅展示前 500 个节点，其中 500 个就绪/)).toBeVisible();
    expect(screen.queryByText(/500 \/ 500/)).toBeNull();
  });

  it("shows member-nodes-not-reported summary instead of 0 / 0 ready when nodes were omitted", () => {
    render(
      <ClusterCard
        cluster={{
          version: "v1.36.2+k3s1",
          runtime_classes: [{ name: "gvisor", handler: "runsc" }],
        }}
      />,
    );
    expect(screen.getByText(/未上报节点明细/)).toBeVisible();
    expect(screen.queryByText(/0 \/ 0/)).toBeNull();
  });

  it.each([
    { count: 0, virtualized: false },
    { count: 10, virtualized: false },
    { count: 80, virtualized: false },
    { count: 81, virtualized: true },
    { count: 500, virtualized: true },
    { count: 1000, virtualized: true },
  ])("handles $count nodes cleanly (virtualized=$virtualized)", ({ count, virtualized }) => {
    const nodes = Array.from({ length: count }, (_, i) => makeNode(`node-${i}`, i % 2 === 0));
    const { container } = render(
      <ClusterCard
        cluster={{
          version: "v1.32.0",
          node_count: count,
          ready_node_count: nodes.filter((n) => n.ready).length,
          nodes,
        }}
      />,
    );

    if (count === 0) {
      expect(container.querySelector("table")).toBeNull();
      return;
    }

    const table = container.querySelector("table")!;
    const tableContainer = container.querySelector('[data-slot="table-container"]')!;
    const thead = container.querySelector("thead")!;
    const dataRows = container.querySelectorAll('tbody tr:not([data-slot="table-spacer"])');

    if (!virtualized) {
      expect(table.getAttribute("aria-rowcount")).toBeNull();
      expect(tableContainer.className).not.toContain("overflow-y-auto");
      expect(thead.className).not.toContain("sticky");
      expect(dataRows).toHaveLength(count);
    } else {
      expect(table.getAttribute("aria-rowcount")).toBe(String(count + 1));
      expect(tableContainer.className).toContain("max-h-[32rem]");
      expect(tableContainer.className).toContain("overflow-y-auto");
      expect(thead.className).toContain("sticky");
      expect(dataRows.length).toBeLessThan(35);
      expect(dataRows[0]!.getAttribute("aria-rowindex")).toBe("2");
      expect(container.querySelectorAll('[data-slot="table-spacer"]')).toHaveLength(1);
    }
  });

  it("windows 1,000 nodes across scroll positions and reaches the last row cleanly under sticky thead", () => {
    const queued: FrameRequestCallback[] = [];
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        queued.push(cb);
        return queued.length;
      });
    const flushFrames = () => {
      while (queued.length > 0) {
        const cb = queued.shift()!;
        cb(0);
      }
    };
    try {
      const nodes = Array.from({ length: 1000 }, (_, i) => makeNode(`node-${i}`, i !== 999));
      const { container } = render(
        <ClusterCard
          cluster={{
            version: "v1.32.0",
            node_count: 1000,
            ready_node_count: 999,
            nodes,
          }}
        />,
      );
      act(flushFrames);

      const scroller = container.querySelector<HTMLElement>('[data-slot="table-container"]')!;
      expect(screen.getByText("node-0")).toBeVisible();
      expect(screen.queryByText("node-999")).toBeNull();

      act(() => {
        scroller.scrollTop = 500 * 48;
        fireEvent.scroll(scroller);
        flushFrames();
      });
      expect(screen.getByText("node-500")).toBeVisible();
      expect(screen.getByText("node-500").closest("tr")!.getAttribute("aria-rowindex")).toBe("502");
      expect(container.querySelectorAll('[data-slot="table-spacer"]')).toHaveLength(2);

      act(() => {
        scroller.scrollTop = 40 + 1000 * 48 - 512;
        fireEvent.scroll(scroller);
        flushFrames();
      });
      const lastRow = screen.getByText("node-999").closest("tr")!;
      expect(lastRow).toBeVisible();
      expect(lastRow.getAttribute("aria-rowindex")).toBe("1001");
      expect(lastRow).toHaveTextContent(/未就绪|Not ready/);
      expect(container.querySelectorAll('[data-slot="table-spacer"]')).toHaveLength(1);
    } finally {
      rafSpy.mockRestore();
    }
  });
});
