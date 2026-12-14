import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ProjectMembersTab } from "~/features/projects/components/ProjectMembersTab";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/projects/components/AddProjectMemberDialog", () => ({
  AddProjectMemberDialog: () => null,
}));

const PROJECT: components["schemas"]["Project"] = {
  id: "prj_1",
  slug: "web",
  name: "Web",
  description: "",
  status: "active",
  created_at: "2026-10-20T08:00:00Z",
  member_count: 2,
  instance_count: 0,
  member_image_choice: true,
};

const ALICE: components["schemas"]["ProjectMember"] = {
  user_id: "usr_alice",
  email: "alice@example.com",
  name: "Alice",
  role: "project_member",
  added_at: "2026-10-20T08:00:00Z",
};

afterEach(() => vi.restoreAllMocks());

describe("ProjectMembersTab", () => {
  it("queries members with server-side search q, resets cursor, and supports reset", async () => {
    const listMembers = vi
      .spyOn(api.projects, "listMembers")
      .mockImplementation(async ({ query }) => {
        if (query?.q === "nobody") return { items: [] };
        if (query?.page_token === "p2") return { items: [ALICE] };
        return { items: [ALICE], next_page_token: "p2" };
      });
    const user = userEvent.setup();

    renderWithQueryClient(<ProjectMembersTab tenant="acme" project={PROJECT} />);
    expect(await screen.findByText("Alice")).toBeVisible();

    // Advance to page 2 first to verify searching resets page_token.
    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() =>
      expect(listMembers).toHaveBeenCalledWith(
        expect.objectContaining({ query: expect.objectContaining({ page_token: "p2" }) }),
      ),
    );

    const search = screen.getByRole("textbox", {
      name: i18n.t("projects:members.searchPlaceholder"),
    });
    await user.type(search, "nobody");
    await waitFor(() =>
      expect(listMembers).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { project: "prj_1" },
        query: { page_size: 50, q: "nobody" },
      }),
    );
    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();

    const resets = screen.getAllByRole("button", { name: i18n.t("common:actions.resetFilters") });
    await user.click(resets.at(-1)!);
    await waitFor(() => expect(search).toHaveValue(""));
    expect(await screen.findByText("Alice")).toBeVisible();
  });
});
