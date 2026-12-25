import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { InstanceSnapshotsCard } from "~/features/instances/components/InstanceSnapshotsCard";
import { renderWithQueryClient } from "~/test/render";

type Instance = components["schemas"]["Instance"];
type Snapshot = components["schemas"]["Snapshot"];

const INSTANCE: Instance = {
  id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_1",
  name: "dev-1",
  state: "running",
  desired_state: "running",
  status_reason: "",
  status_message: "",
  pinned: false,
  instance_class: "medium",
  resources: { cpu_millis: 2000, memory_bytes: 4 * 1024 ** 3, disk_bytes: 20 * 1024 ** 3 },
  runtime_version_id: "rv_1",
  created_at: "2026-10-01T00:00:00Z",
  updated_at: "2026-10-01T00:00:00Z",
};

const makeSnap = (id: string, createdAt: string): Snapshot => ({
  id,
  instance_id: "ins_1",
  project_id: "prj_1",
  owner_id: "usr_1",
  type: "manual",
  status: "available",
  size_bytes: 1024,
  referenced_bytes: 1024,
  format_version: 2,
  created_at: createdAt,
});

describe("InstanceSnapshotsCard pagination", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it("windows snapshots and keeps the last action menu accessible", async () => {
    vi.spyOn(api.snapshots, "listInstance").mockResolvedValue({
      items: Array.from({ length: 1000 }, (_, i) => makeSnap("snap_" + i, INSTANCE.created_at)),
    });
    renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );
    const table = await screen.findByRole("table");
    expect(screen.getAllByRole("row").length).toBeLessThan(30);
    fireEvent.scroll(table.parentElement!, { target: { scrollTop: 64000 } });
    await userEvent.setup().click(await screen.findByRole("button", { name: /snap_999/ }));
    expect(await screen.findByRole("menu")).toBeVisible();
  });
  it("loads additional snapshot pages when next_page_token is returned", async () => {
    const user = userEvent.setup();
    const listSpy = vi
      .spyOn(api.snapshots, "listInstance")
      .mockResolvedValueOnce({
        items: [makeSnap("snp_newest", "2026-10-20T00:00:00Z")],
        next_page_token: "cursor_page_2",
      })
      .mockResolvedValueOnce({
        items: [makeSnap("snp_older", "2026-10-01T00:00:00Z")],
      });

    renderWithQueryClient(
      <InstanceSnapshotsCard tenant="acme" instance={INSTANCE} onRebuildFrom={vi.fn()} />,
    );

    const loadMore = await screen.findByRole("button", { name: /加载更多|Load more/ });
    expect(loadMore).toBeVisible();
    await user.click(loadMore);

    await waitFor(() =>
      expect(listSpy).toHaveBeenNthCalledWith(
        2,
        expect.objectContaining({
          query: expect.objectContaining({ page_size: 50, page_token: "cursor_page_2" }),
        }),
      ),
    );
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: /加载更多|Load more/ })).not.toBeInTheDocument(),
    );
    expect(screen.getAllByRole("row")).toHaveLength(3);
  });
});
