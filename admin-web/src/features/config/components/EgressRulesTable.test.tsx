import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { EgressRulesTable } from "~/features/config/components/EgressRulesTable";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: () => true,
}));

const RULE: components["schemas"]["EgressRule"] = {
  id: "er_1",
  project_id: "prj_1",
  domain: "api.github.com",
  cidr: "",
  ports: [443],
  action: "allow",
  source: "manual",
  private: false,
  description: "GitHub API",
  created_by: "usr_1",
  created_at: "2026-10-01T00:00:00Z",
};

afterEach(() => {
  vi.restoreAllMocks();
});

describe("EgressRulesTable & EgressRuleDialog project query gating", () => {
  it("skips tenantProjectsQuery in both EgressRulesTable and EgressRuleDialog when projectId and projectName are provided", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.egress, "listRules").mockResolvedValue({ items: [RULE] } as never);

    const user = userEvent.setup();
    renderWithQueryClient(
      <EgressRulesTable tenant="acme" projectId="prj_1" projectName="Core Platform" />,
    );

    expect(await screen.findByText("api.github.com")).toBeVisible();
    expect(screen.getByText("Core Platform")).toBeVisible();
    expect(listProjects).toHaveBeenCalledTimes(0);

    await user.click(screen.getByRole("button", { name: i18n.t("config:egress.addRule") }));
    expect(await screen.findByRole("dialog")).toBeVisible();
    await new Promise((r) => setTimeout(r, 30));
    expect(listProjects).toHaveBeenCalledTimes(0);
  });

  it("loads tenantProjectsQuery on tenant-wide view without projectId", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        {
          id: "prj_1",
          slug: "core",
          name: "Core Platform",
          description: "",
          status: "active",
          member_count: 1,
          instance_count: 0,
          model_key_issuers: "inherit",
          created_at: "2026-10-01T00:00:00Z",
        },
      ],
    } as never);
    vi.spyOn(api.egress, "listRules").mockResolvedValue({ items: [RULE] } as never);

    renderWithQueryClient(<EgressRulesTable tenant="acme" />);

    expect(await screen.findByText("Core Platform")).toBeVisible();
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
  });

  it("defers tenantProjectsQuery on tenant-wide view when all rules are tenant-scoped", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);
    vi.spyOn(api.egress, "listRules").mockResolvedValue({
      items: [{ ...RULE, project_id: "" }],
    } as never);

    renderWithQueryClient(<EgressRulesTable tenant="acme" />);

    expect(await screen.findByText("api.github.com")).toBeVisible();
    await new Promise((r) => setTimeout(r, 30));
    expect(listProjects).toHaveBeenCalledTimes(0);
  });
});
