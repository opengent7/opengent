import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { TargetsPage } from "~/features/machines/components/TargetsPage";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));
vi.mock("~/features/access/useCan", () => ({ useCan: () => true }));

type Target = components["schemas"]["Target"];

const SANDBOX_TARGET = {
  id: "tgt_sb",
  name: "sandbox-1",
  type: "sandbox",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: {},
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  created_at: "2026-12-01T00:00:00Z",
  sandbox: { driver: "e2b", mode: "cloud" },
} as unknown as Target;

const DOCKER_TARGET = {
  id: "tgt_dk",
  name: "docker-1",
  type: "docker",
  visibility: "tenant",
  project_ids: [],
  min_sandbox_level: "standard",
  labels: {},
  status: "ready",
  nodes_total: 1,
  nodes_ready: 1,
  created_at: "2026-12-01T00:00:00Z",
} as unknown as Target;

beforeEach(() => {
  vi.spyOn(api.targets, "list").mockResolvedValue({ items: [SANDBOX_TARGET, DOCKER_TARGET] });
  vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
  vi.spyOn(api.targets, "listSandboxDrivers").mockResolvedValue({
    items: [{ driver: "e2b", display_name: "E2B", hosting: ["cloud"] }],
  } as never);
});

afterEach(() => vi.restoreAllMocks());

describe("TargetsPage controlled URL filters", () => {
  it("clears driver atomically when switching from sandbox+driver to docker", async () => {
    const onSearchChange = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(
      <TargetsPage
        tenant="acme"
        search={{ type: "sandbox", driver: "e2b" }}
        onSearchChange={onSearchChange}
      />,
    );

    await screen.findByText("sandbox-1");
    await user.click(screen.getByRole("combobox", { name: i18n.t("machines:fields.type") }));
    await user.click(await screen.findByRole("option", { name: i18n.t("machines:types.docker") }));

    expect(onSearchChange).toHaveBeenCalledTimes(1);
    expect(onSearchChange).toHaveBeenCalledWith({
      q: undefined,
      type: "docker",
      driver: undefined,
    });
  });

  it("ignores stale driver param when rendered with a non-sandbox type", async () => {
    renderWithQueryClient(<TargetsPage tenant="acme" search={{ type: "docker", driver: "e2b" }} />);
    expect(await screen.findByText("docker-1")).toBeVisible();
    expect(screen.queryByText("sandbox-1")).toBeNull();
  });

  it("resets q, type, and driver in a single atomic update", async () => {
    const onSearchChange = vi.fn();
    const user = userEvent.setup();
    renderWithQueryClient(
      <TargetsPage
        tenant="acme"
        search={{ q: "missing", type: "sandbox", driver: "e2b" }}
        onSearchChange={onSearchChange}
      />,
    );

    await user.click(
      await screen.findByRole("button", { name: i18n.t("common:actions.resetFilters") }),
    );
    expect(onSearchChange).toHaveBeenCalledTimes(1);
    expect(onSearchChange).toHaveBeenCalledWith({
      q: undefined,
      type: undefined,
      driver: undefined,
    });
  });
});

describe("TargetsPage badge caps, project query gating, and lazy wizard", () => {
  it("skips tenantProjectsQuery when all loaded targets are tenant-scoped", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    renderWithQueryClient(<TargetsPage tenant="acme" />);
    expect(await screen.findByText("docker-1")).toBeVisible();
    expect(listProjects).not.toHaveBeenCalled();
  });

  it.each([
    { count: 0, expectedOverflow: null },
    { count: 1, expectedOverflow: null },
    { count: 3, expectedOverflow: null },
    { count: 4, expectedOverflow: "+1" },
    { count: 1000, expectedOverflow: "+997" },
  ])(
    "caps project visibility badges and label badges at 3 for $count items",
    async ({ count, expectedOverflow }) => {
      const user = userEvent.setup();
      const projectIds = Array.from({ length: count }, (_, i) => `prj_${i}`);
      const projects = projectIds.map((id, i) => ({
        id,
        name: `Proj ${i}`,
        slug: `proj-${i}`,
        status: "active",
      }));
      const labels = Object.fromEntries(
        Array.from({ length: count }, (_, i) => [`k${i}`, `v${i}`]),
      );
      const target = {
        ...DOCKER_TARGET,
        id: `tgt_cap_${count}`,
        name: `cap-target-${count}`,
        visibility: "projects",
        project_ids: projectIds,
        labels,
      } as unknown as Target;

      vi.spyOn(api.targets, "list").mockResolvedValue({ items: [target] });
      const listProjects = vi
        .spyOn(api.projects, "list")
        .mockResolvedValue({ items: projects } as never);

      renderWithQueryClient(<TargetsPage tenant="acme" />);
      const row = (await screen.findByText(`cap-target-${count}`)).closest("tr")!;
      await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));

      const visibilityCell = within(row).getAllByRole("cell")[4]!;
      if (count === 0) {
        expect(within(visibilityCell).getByText("—")).toBeVisible();
        expect(visibilityCell.querySelectorAll('[data-slot="badge"]')).toHaveLength(0);
      } else {
        await within(visibilityCell).findByText("Proj 0");
        const projBadges = visibilityCell.querySelectorAll('[data-slot="badge"]');
        if (expectedOverflow === null) {
          expect(projBadges).toHaveLength(count);
          expect(within(visibilityCell).queryByText(/^\+/)).toBeNull();
        } else {
          expect(projBadges).toHaveLength(4);
          const overflow = within(visibilityCell).getByText(expectedOverflow);
          expect(overflow).toBeVisible();
          expect(overflow.getAttribute("title")).toContain("Proj 3");
        }
      }

      await user.click(screen.getByRole("button", { name: i18n.t("common:table.columns") }));
      await user.click(
        await screen.findByRole("menuitemcheckbox", { name: i18n.t("machines:fields.labels") }),
      );

      const updatedRow = screen.getByText(`cap-target-${count}`).closest("tr")!;
      const labelsCell = within(updatedRow).getAllByRole("cell")[5]!;
      if (count === 0) {
        expect(within(labelsCell).getByText("—")).toBeVisible();
        expect(labelsCell.querySelectorAll('[data-slot="badge"]')).toHaveLength(0);
      } else {
        const labelBadges = labelsCell.querySelectorAll('[data-slot="badge"]');
        if (expectedOverflow === null) {
          expect(labelBadges).toHaveLength(count);
        } else {
          expect(labelBadges).toHaveLength(4);
          const overflow = within(labelsCell).getByText(expectedOverflow);
          expect(overflow).toBeVisible();
          expect(overflow.getAttribute("title")).toContain("k3=v3");
        }
      }
    },
  );

  it("lazy-loads ConnectTargetWizard via LazyDialogBoundary only when opened", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    renderWithQueryClient(<TargetsPage tenant="acme" />);
    await screen.findByText("docker-1");

    expect(screen.queryByRole("dialog")).toBeNull();
    await user.click(screen.getByRole("button", { name: i18n.t("machines:connect") }));
    const heading = await screen.findByRole("heading", { name: i18n.t("machines:wizard.title") });
    expect(heading).toBeVisible();
    expect(heading.closest('[role="dialog"]')).not.toBeNull();
  });

  it("filters by cached label and driver haystacks and computes deduplicated uncoveredTypes", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.targets, "list").mockResolvedValue({
      items: [
        {
          ...SANDBOX_TARGET,
          id: "tgt_sb_1",
          name: "alpha-sb",
          labels: { team: "ml" },
        } as unknown as Target,
        {
          ...DOCKER_TARGET,
          id: "tgt_dk_1",
          name: "beta-dk",
          labels: { tier: "edge" },
        } as unknown as Target,
        {
          ...DOCKER_TARGET,
          id: "tgt_dk_2",
          name: "gamma-dk",
          labels: { tier: "core" },
        } as unknown as Target,
      ],
    });
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({
      items: [{ id: "cls_1", allowed_target_types: ["sandbox"] }],
    } as never);
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);

    renderWithQueryClient(<TargetsPage tenant="acme" />);
    await screen.findByText("alpha-sb");

    expect(screen.getByText(i18n.t("machines:classMismatch.title"))).toBeVisible();
    const mismatchDesc = i18n.t("machines:classMismatch.description", {
      types: i18n.t("machines:types.docker"),
    });
    expect(screen.getByText(mismatchDesc)).toBeVisible();

    const search = screen.getByPlaceholderText(i18n.t("machines:searchTargetsPlaceholder"));
    await user.type(search, "tier=edge");
    await waitFor(() => expect(screen.queryByText("alpha-sb")).toBeNull());
    expect(screen.getByText("beta-dk")).toBeVisible();
    expect(screen.queryByText("gamma-dk")).toBeNull();

    await user.clear(search);
    await user.type(search, "E2B");
    await waitFor(() => expect(screen.getByText("alpha-sb")).toBeVisible());
    expect(screen.queryByText("beta-dk")).toBeNull();
  });
});
