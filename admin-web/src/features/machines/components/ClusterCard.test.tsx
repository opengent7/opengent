import type { components } from "@opengent/sdk";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vite-plus/test";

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
    expect(screen.getByText(/仅展示前 2 个节点/)).toBeVisible();
  });

  it("avoids reporting 500 as the full cluster total on legacy truncated snapshots without node_count", () => {
    const nodes = Array.from({ length: 500 }, (_, i) => makeNode(`n-${i}`));
    render(<ClusterCard cluster={{ version: "v1.31.0", nodes_truncated: true, nodes }} />);
    expect(screen.getByText(/前 500 个节点中 500 个就绪（节点列表已截断）/)).toBeVisible();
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
    expect(screen.getByText(/未上报成员节点/)).toBeVisible();
    expect(screen.queryByText(/0 \/ 0/)).toBeNull();
  });
});
