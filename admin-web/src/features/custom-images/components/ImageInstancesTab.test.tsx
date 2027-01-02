import { screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CustomImage, Instance } from "~/features/custom-images/api";
import { ImageInstancesTab } from "~/features/custom-images/components/ImageInstancesTab";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
}));

afterEach(() => vi.restoreAllMocks());

const IMAGE: CustomImage = {
  id: "cim_1",
  key: "dev-image",
  name: "dev-image",
  description: "",
  scope: "tenant",
  status: "active",
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: false,
  allowed_project_ids: [],
  verification: {},
  created_by: "usr_1",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
};

function makeInstance(id: string, name: string, projectId: string): Instance {
  return {
    id,
    name,
    project_id: projectId,
    owner_id: "usr_1",
    state: "running",
    custom_image_id: IMAGE.id,
    custom_image_build_id: "cib_1",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  } as Instance;
}

describe("ImageInstancesTab O(1) project Map lookup", () => {
  it.each([
    {
      label: "resolves matched project names and falls back to unknown IDs",
      projects: [
        { id: "prj_1", name: "Core Platform" },
        { id: "prj_2", name: "Data Pipeline" },
      ],
      instances: [
        makeInstance("ins_1", "worker-1", "prj_1"),
        makeInstance("ins_2", "worker-2", "prj_missing"),
      ],
      expectedCells: ["Core Platform", "prj_missing"],
    },
    {
      label: "falls back to raw project IDs when projects list is empty",
      projects: [],
      instances: [makeInstance("ins_3", "worker-3", "prj_empty")],
      expectedCells: ["prj_empty"],
    },
  ])("$label", async ({ projects, instances, expectedCells }) => {
    vi.spyOn(api.instances, "list").mockResolvedValue({ items: instances });
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: projects.map((p) => ({
        ...p,
        tenant_id: "tnt_acme",
        slug: p.id,
        description: "",
        status: "active",
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:00Z",
      })) as never,
    });
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] });

    renderWithQueryClient(<ImageInstancesTab tenant="acme" image={IMAGE} />);

    for (const cellText of expectedCells) {
      await waitFor(() => expect(screen.getByText(cellText)).toBeVisible());
    }
  });

  it("skips tenantProjectsQuery when the image has zero instances", async () => {
    vi.spyOn(api.instances, "list").mockResolvedValue({ items: [] });
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.members, "listTenant").mockResolvedValue({ items: [] });

    renderWithQueryClient(<ImageInstancesTab tenant="acme" image={IMAGE} />);
    await waitFor(() => expect(api.instances.list).toHaveBeenCalledTimes(1));
    expect(listProjects).not.toHaveBeenCalled();
  });
});
