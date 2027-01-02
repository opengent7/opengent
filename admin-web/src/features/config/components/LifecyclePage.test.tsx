import { screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { LifecyclePage } from "~/features/config/components/LifecyclePage";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/shell/context", () => ({
  useCurrentAccess: () => ({
    tenant: { id: "tnt_acme", slug: "acme", name: "Acme", status: "active" },
    isSuperAdmin: false,
    tenantRole: "tenant_admin",
    viaPlatform: false,
    managedProjectIds: [],
  }),
}));

afterEach(() => vi.restoreAllMocks());

describe("LifecyclePage", () => {
  it("resolves project, target, and class override scope names via indexed maps with raw ID fallback", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
    } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [{ id: "tgt_1", name: "Docker Edge", type: "docker", status: "ready" }],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [{ id: "cls_1", key: "std", name: "Standard 2c4g" }],
    } as never);
    vi.spyOn(api.lifecyclePolicies, "list").mockResolvedValue({
      items: [
        {
          level: "project",
          scope_id: "prj_1",
          settings: { idle_timeout_minutes: 60 },
          updated_at: "2026-12-01T00:00:00Z",
        },
        {
          level: "target",
          scope_id: "tgt_1",
          settings: { reclaim_after_days: 14 },
          updated_at: "2026-12-01T00:00:00Z",
        },
        {
          level: "instance_class",
          scope_id: "cls_1",
          settings: { snapshot_retain: 3 },
          updated_at: "2026-12-01T00:00:00Z",
        },
        {
          level: "project",
          scope_id: "prj_missing",
          settings: { idle_timeout_minutes: 30 },
          updated_at: "2026-12-01T00:00:00Z",
        },
      ],
    } as never);
    vi.spyOn(api.lifecyclePolicies, "getEffective").mockResolvedValue({
      values: {
        idle_timeout_minutes: 120,
        member_adjustable: true,
        keep_awake_max_hours: 49,
        pending_approval_hold_minutes: 0,
        hibernate_grace_seconds: 60,
        member_pin_allowed: false,
        deletion_grace_hours: 0,
        reclaim_after_days: 30,
        reclaim_notice_days: [7, 1],
        snapshot_on_reclaim: true,
        archive_retention_days: 30,
        snapshot_interval_hours: 0,
        snapshot_retain: 7,
      },
      sources: {},
    } as never);

    renderWithQueryClient(<LifecyclePage tenant="acme" />);

    expect(await screen.findByText("Core API")).toBeVisible();
    expect(screen.getByText("Docker Edge")).toBeVisible();
    expect(screen.getByText("Standard 2c4g")).toBeVisible();
    expect(screen.getByText("prj_missing")).toBeVisible();
  });

  it("uses a single page_size=1 project query when no project-level overrides exist", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core API", slug: "core-api", status: "active" }],
      next_page_token: "p2",
    } as never);
    vi.spyOn(api.targets, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.lifecyclePolicies, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.lifecyclePolicies, "getEffective").mockResolvedValue({
      values: {
        idle_timeout_minutes: 120,
        member_adjustable: true,
        keep_awake_max_hours: 49,
        pending_approval_hold_minutes: 0,
        hibernate_grace_seconds: 60,
        member_pin_allowed: false,
        deletion_grace_hours: 0,
        reclaim_after_days: 30,
        reclaim_notice_days: [7, 1],
        snapshot_on_reclaim: true,
        archive_retention_days: 30,
        snapshot_interval_hours: 0,
        snapshot_retain: 7,
      },
      sources: {},
    } as never);

    renderWithQueryClient(<LifecyclePage tenant="acme" />);

    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    await new Promise((r) => setTimeout(r, 30));
    expect(listProjects).toHaveBeenCalledTimes(1);
    expect(listProjects).toHaveBeenCalledWith(
      expect.objectContaining({
        query: expect.objectContaining({ page_size: 1 }),
      }),
    );
  });
});
