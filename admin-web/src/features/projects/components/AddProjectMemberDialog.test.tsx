import { type components, type ResultOf } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { Toaster } from "~/components/ui/toast";
import { AddProjectMemberDialog } from "~/features/projects/components/AddProjectMemberDialog";
import { i18n } from "~/i18n";

type TenantMemberList = components["schemas"]["TenantMemberList"];
type ProjectMemberList = ResultOf<"projects", "listMembers">;

function renderDialog() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <Toaster>
        <AddProjectMemberDialog
          tenant="acme"
          projectId="prj_1"
          exclude={new Set(["usr_page1"])}
          open
          onOpenChange={() => {}}
        />
      </Toaster>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  Element.prototype.scrollIntoView ??= () => {};
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("AddProjectMemberDialog", () => {
  it("withholds unverified candidates while checking project membership and excludes page-2 members", async () => {
    const tenantMembers: TenantMemberList = {
      items: [
        {
          user_id: "usr_page2",
          email: "page2@acme.test",
          name: "Page Two Member",
          role: "member",
          status: "active",
          joined_at: "2026-10-10T00:00:00Z",
        },
        {
          user_id: "usr_fresh",
          email: "fresh@acme.test",
          name: "Fresh Candidate",
          role: "member",
          status: "active",
          joined_at: "2026-10-10T00:00:00Z",
        },
      ],
    };
    vi.spyOn(api.members, "listTenant").mockResolvedValue(tenantMembers);

    let resolveExisting!: (v: ProjectMemberList) => void;
    vi.spyOn(api.projects, "listMembers").mockImplementation(
      () =>
        new Promise<ProjectMemberList>((resolve) => {
          resolveExisting = resolve;
        }),
    );

    const user = userEvent.setup();
    renderDialog();

    await user.click(screen.getByRole("combobox", { name: i18n.t("projects:members.member") }));
    expect(screen.queryByText(/Page Two Member/)).toBeNull();
    expect(screen.queryByText(/Fresh Candidate/)).toBeNull();
    expect(screen.getByRole("button", { name: i18n.t("common:actions.add") })).toBeDisabled();

    resolveExisting({
      items: [
        {
          user_id: "usr_page2",
          email: "page2@acme.test",
          name: "Page Two Member",
          role: "project_member",
          added_at: "2026-10-10T00:00:00Z",
        },
      ],
    });

    await waitFor(() => {
      expect(screen.getByText(/Fresh Candidate/)).toBeVisible();
    });
    expect(screen.queryByText(/Page Two Member/)).toBeNull();
  });

  it("shows an error and keeps Add disabled when membership verification fails", async () => {
    vi.spyOn(api.members, "listTenant").mockResolvedValue({
      items: [
        {
          user_id: "usr_any",
          email: "any@acme.test",
          name: "Any Member",
          role: "member",
          status: "active",
          joined_at: "2026-10-10T00:00:00Z",
        },
      ],
    });
    vi.spyOn(api.projects, "listMembers").mockRejectedValue(new Error("membership check failed"));

    renderDialog();

    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(errorMessage(new Error("x")));
    });
    expect(screen.getByRole("button", { name: i18n.t("common:actions.add") })).toBeDisabled();
  });
});
