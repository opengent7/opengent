import "~/i18n";
import { fillInput } from "~/test/render";

import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { VisibilityEditor, type Visibility } from "~/features/machines/components/VisibilityEditor";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

function renderEditor(
  initial: Visibility,
  options: {
    tenant?: string;
    disabled?: boolean;
    client?: QueryClient;
    onChangeSpy?: (v: Visibility) => void;
    onSubmit?: () => void;
  } = {},
) {
  const client =
    options.client ?? new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tenant = options.tenant ?? "acme";
  function Harness() {
    const [val, setVal] = useState<Visibility>(initial);
    return (
      <form
        onSubmit={(e) => {
          e.preventDefault();
          options.onSubmit?.();
        }}
      >
        <VisibilityEditor
          tenant={tenant}
          value={val}
          disabled={options.disabled}
          onChange={(next) => {
            options.onChangeSpy?.(next);
            setVal(next);
          }}
        />
      </form>
    );
  }
  return render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  );
}

describe("VisibilityEditor", () => {
  it("fires zero HTTP requests in tenant mode and fetches when switching to projects mode", async () => {
    const user = userEvent.setup();
    const listSpy = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", slug: "alpha", status: "active" }],
    } as never);

    renderEditor({ mode: "tenant", project_ids: [] });
    expect(listSpy).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: i18n.t("machines:visibility.projects") }));
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("checkbox", { name: "Alpha" })).toBeVisible();
  });

  it("skips fetching when tenant is empty and surfaces API errors in projects mode", async () => {
    const listSpy = vi
      .spyOn(api.projects, "list")
      .mockRejectedValue(new OpenGentApiError(503, "UNAVAILABLE", "down"));

    const emptyView = renderEditor({ mode: "projects", project_ids: [] }, { tenant: "" });
    expect(listSpy).not.toHaveBeenCalled();
    emptyView.unmount();

    renderEditor({ mode: "projects", project_ids: [] }, { tenant: "acme" });
    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.queryByText(i18n.t("machines:visibility.noProjects"))).toBeNull();
  });

  it.each([0, 1, 60, 1000])(
    "bounds visible checkboxes for N=%i and expands progressively with Show more",
    async (count) => {
      const user = userEvent.setup();
      const items = Array.from({ length: count }, (_, i) => ({
        id: `prj_${i}`,
        name: `Project ${i}`,
        slug: `project-${i}`,
        status: "active" as const,
      }));
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      client.setQueryData(["tenant", "acme", "projects"], items);

      renderEditor(
        { mode: "projects", project_ids: count > 0 ? [`prj_${count - 1}`] : [] },
        { client },
      );

      if (count === 0) {
        expect(screen.getByText(i18n.t("machines:visibility.noProjects"))).toBeVisible();
        expect(
          screen.queryByRole("textbox", { name: i18n.t("common:errors.fields.project_ids") }),
        ).toBeNull();
        return;
      }

      const expectedInitial = Math.min(count, 60);
      expect(screen.getAllByRole("checkbox")).toHaveLength(expectedInitial);
      const pinned = screen.getByRole("checkbox", { name: `Project ${count - 1}` });
      expect(pinned).toBeChecked();

      if (count <= 60) {
        expect(
          screen.queryByRole("button", { name: i18n.t("common:actions.showMore") }),
        ).toBeNull();
      } else {
        await user.click(screen.getByRole("button", { name: i18n.t("common:actions.showMore") }));
        expect(screen.getAllByRole("checkbox")).toHaveLength(Math.min(count, 120));
      }
    },
  );

  it("filters by name, slug, or id without submitting parent form and clears search cleanly", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn();
    const items = Array.from({ length: 80 }, (_, i) => ({
      id: `prj_${i}`,
      name: `Service ${i}`,
      slug: `svc-slug-${i}`,
      status: "active" as const,
    }));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["tenant", "acme", "projects"], items);

    renderEditor({ mode: "projects", project_ids: [] }, { client, onSubmit });

    const search = screen.getByRole("textbox", {
      name: i18n.t("common:errors.fields.project_ids"),
    });
    await user.type(search, "svc-slug-75{Enter}");
    expect(onSubmit).not.toHaveBeenCalled();
    expect(screen.getAllByRole("checkbox")).toHaveLength(1);
    const match = screen.getByRole("checkbox", { name: "Service 75" });
    await user.click(match);
    expect(match).toBeChecked();

    await user.clear(search);
    await fillInput(user, search, "nonexistent");
    expect(screen.getByText(i18n.t("common:table.noMatch"))).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.clear") }));
    expect(screen.getAllByRole("checkbox")).toHaveLength(60);
    expect(screen.getByRole("checkbox", { name: "Service 75" })).toBeChecked();
  });

  it("preserves stale/deleted and archived project_ids until explicitly unchecked", async () => {
    const user = userEvent.setup();
    const onChangeSpy = vi.fn();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Alpha", slug: "alpha", status: "active" },
        { id: "prj_2", name: "Beta", slug: "beta", status: "active" },
        { id: "prj_arch", name: "Archived Proj", slug: "archived", status: "archived" },
      ],
    } as never);

    renderEditor(
      { mode: "projects", project_ids: ["prj_deleted", "prj_arch", "prj_1"] },
      { onChangeSpy },
    );

    const staleBox = await screen.findByRole("checkbox", { name: "prj_deleted" });
    const archivedBox = screen.getByRole("checkbox", { name: "Archived Proj" });
    expect(staleBox).toBeChecked();
    expect(archivedBox).toBeChecked();

    await user.click(screen.getByRole("checkbox", { name: "Beta" }));
    expect(onChangeSpy).toHaveBeenLastCalledWith({
      mode: "projects",
      project_ids: ["prj_deleted", "prj_arch", "prj_1", "prj_2"],
    });

    await user.click(screen.getByRole("checkbox", { name: "Alpha" }));
    expect(onChangeSpy).toHaveBeenLastCalledWith({
      mode: "projects",
      project_ids: ["prj_deleted", "prj_arch", "prj_2"],
    });

    await user.click(staleBox);
    expect(onChangeSpy).toHaveBeenLastCalledWith({
      mode: "projects",
      project_ids: ["prj_arch", "prj_2"],
    });

    await user.click(archivedBox);
    expect(onChangeSpy).toHaveBeenLastCalledWith({
      mode: "projects",
      project_ids: ["prj_2"],
    });
    expect(screen.queryByRole("checkbox", { name: "Archived Proj" })).toBeNull();
  });

  it("still renders stale project_ids when the tenant has zero active projects", async () => {
    const user = userEvent.setup();
    const onChangeSpy = vi.fn();
    vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] } as never);

    renderEditor({ mode: "projects", project_ids: ["prj_orphan"] }, { onChangeSpy });

    const orphanBox = await screen.findByRole("checkbox", { name: "prj_orphan" });
    expect(orphanBox).toBeChecked();
    await user.click(orphanBox);
    expect(onChangeSpy).toHaveBeenLastCalledWith({ mode: "projects", project_ids: [] });
    expect(screen.getByText(i18n.t("machines:visibility.noProjects"))).toBeVisible();
  });

  it("respects disabled state across controls", async () => {
    const user = userEvent.setup();
    const onChangeSpy = vi.fn();
    const items = Array.from({ length: 70 }, (_, i) => ({
      id: `prj_${i}`,
      name: `Project ${i}`,
      status: "active" as const,
    }));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["tenant", "acme", "projects"], items);

    renderEditor(
      { mode: "projects", project_ids: ["prj_0"] },
      { client, disabled: true, onChangeSpy },
    );

    expect(
      screen.getByRole("button", { name: i18n.t("machines:visibility.tenant") }),
    ).toBeDisabled();
    expect(
      screen.getByRole("textbox", { name: i18n.t("common:errors.fields.project_ids") }),
    ).toBeDisabled();
    const box = screen.getByRole("checkbox", { name: "Project 0" });
    expect(box).toHaveAttribute("aria-disabled", "true");
    await user.click(box);
    expect(onChangeSpy).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: i18n.t("common:actions.showMore") })).toBeDisabled();
  });
});
