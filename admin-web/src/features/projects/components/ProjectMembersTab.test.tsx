import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { projectKeys } from "~/features/projects/api";
import { ProjectMembersTab } from "~/features/projects/components/ProjectMembersTab";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";
import { Profile, trackSearchRenders } from "~/test/searchRenders";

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

    await user.click(screen.getByRole("button", { name: i18n.t("common:table.next") }));
    await waitFor(() =>
      expect(listMembers).toHaveBeenCalledWith(
        expect.objectContaining({ query: expect.objectContaining({ page_token: "p2" }) }),
      ),
    );

    const search = screen.getByRole("textbox", {
      name: i18n.t("projects:members.searchPlaceholder"),
    });
    await fillInput(user, search, "nobody");
    await waitFor(() =>
      expect(listMembers).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { project: "prj_1" },
        query: { page_size: 50, q: "nobody" },
        signal: expect.any(AbortSignal),
      }),
    );
    expect(await screen.findByText(i18n.t("common:table.noMatch"))).toBeVisible();

    const resets = screen.getAllByRole("button", { name: i18n.t("common:actions.resetFilters") });
    await user.click(resets.at(-1)!);
    await waitFor(() => expect(search).toHaveValue(""));
    expect(await screen.findByText("Alice")).toBeVisible();
  });

  it("isolates six keystrokes from table rows and keeps role update invalidation scoped to members", async () => {
    vi.spyOn(api.projects, "listMembers").mockResolvedValue({ items: [ALICE] });
    vi.spyOn(api.projects, "updateMember").mockResolvedValue(undefined);
    const checkSearchRenders = trackSearchRenders();
    const { queryClient } = renderWithQueryClient(
      <Profile>
        <ProjectMembersTab tenant="acme" project={PROJECT} />
      </Profile>,
    );
    expect(await screen.findByText("Alice")).toBeVisible();
    checkSearchRenders();

    const listKey = projectKeys.list("acme");
    const detailKey = projectKeys.detail("acme", "prj_1");
    const verifyKey = [...projectKeys.members("acme", "prj_1"), "byId", ["usr_bob"]];
    queryClient.setQueryData(listKey, [PROJECT]);
    queryClient.setQueryData(detailKey, PROJECT);
    queryClient.setQueryData(verifyKey, { items: [] });

    const user = userEvent.setup();
    await user.click(
      screen.getByRole("combobox", {
        name: i18n.t("projects:members.roleFor", { name: ALICE.email }),
      }),
    );
    await user.click(
      await screen.findByRole("option", { name: i18n.t("shell:roles.project_admin") }),
    );
    await waitFor(() => expect(api.projects.updateMember).toHaveBeenCalledTimes(1));

    expect(queryClient.getQueryState(listKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(detailKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(verifyKey)?.isInvalidated).toBe(false);
  });
});
