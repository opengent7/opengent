import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

import { api } from "~/api/client";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

function renderPicker(initial: string[] = ["prj_1"], onValidChange?: (valid: boolean) => void) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  function Harness() {
    const [ids, setIds] = useState(initial);
    return (
      <ProjectScopePicker
        tenant="acme"
        value={ids}
        onChange={setIds}
        onValidChange={onValidChange}
        idPrefix="t"
        label="scope"
      />
    );
  }
  return render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  );
}

describe("ProjectScopePicker", () => {
  it("reports a failed project list instead of claiming there are no projects", async () => {
    vi.spyOn(api.projects, "list").mockRejectedValue(new OpenGentApiError(503, "UNAVAILABLE", "x"));
    renderPicker();
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.queryByText(i18n.t("projects:scope.none"))).toBeNull();
  });

  it("reports invalid when selected mode has zero projects checked and recovers on check or switch to all", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", status: "active" }],
    } as never);
    const onValidChange = vi.fn();
    renderPicker([], onValidChange);

    await waitFor(() => expect(onValidChange).toHaveBeenLastCalledWith(true));
    await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.selected") }));
    expect(await screen.findByRole("alert")).toHaveTextContent(i18n.t("projects:scope.pickOne"));
    await waitFor(() => expect(onValidChange).toHaveBeenLastCalledWith(false));

    await user.click(screen.getByRole("checkbox", { name: "Alpha" }));
    await waitFor(() => expect(onValidChange).toHaveBeenLastCalledWith(true));

    await user.click(screen.getByRole("checkbox", { name: "Alpha" }));
    await waitFor(() => expect(onValidChange).toHaveBeenLastCalledWith(false));

    await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.all") }));
    await waitFor(() => expect(onValidChange).toHaveBeenLastCalledWith(true));
  });

  it("filters projects by name or slug while preserving checked selections", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Alpha", slug: "alpha-web", status: "active" },
        { id: "prj_2", name: "Beta", slug: "beta-api", status: "active" },
      ],
    } as never);
    renderPicker(["prj_1"]);
    const search = await screen.findByPlaceholderText(i18n.t("projects:scope.searchPlaceholder"));
    await fillInput(user, search, "beta");
    expect(screen.queryByRole("checkbox", { name: "Alpha" })).toBeNull();
    await user.click(screen.getByRole("checkbox", { name: "Beta" }));
    await user.clear(search);
    expect(screen.getByRole("checkbox", { name: "Alpha" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "Beta" })).toBeChecked();
  });

  it("fires zero HTTP requests in default all mode and fetches lazily on switch to selected or pre-populated value", async () => {
    const user = userEvent.setup();
    const listSpy = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", slug: "alpha", status: "active" }],
    } as never);

    renderPicker([]);
    expect(listSpy).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.selected") }));
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("checkbox", { name: "Alpha" })).toBeVisible();
  });

  it("fetches project labels immediately when pre-populated and skips fetching when tenant is empty", async () => {
    const listSpy = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", slug: "alpha", status: "active" }],
    } as never);

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const emptyTenantView = render(
      <QueryClientProvider client={client}>
        <ProjectScopePicker
          tenant=""
          value={["prj_1"]}
          onChange={() => {}}
          idPrefix="empty"
          label="scope"
        />
      </QueryClientProvider>,
    );
    expect(listSpy).not.toHaveBeenCalled();
    emptyTenantView.unmount();

    renderPicker(["prj_1"]);
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("checkbox", { name: "Alpha" })).toBeChecked();
  });

  it("keeps selected mode active with validation error if external pre-population is later unchecked", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", slug: "alpha", status: "active" }],
    } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const onValidChange = vi.fn();

    function ControlledHarness() {
      const [ids, setIds] = useState<string[]>([]);
      return (
        <div>
          <button type="button" onClick={() => setIds(["prj_1"])}>
            hydrate
          </button>
          <ProjectScopePicker
            tenant="acme"
            value={ids}
            onChange={setIds}
            onValidChange={onValidChange}
            idPrefix="ext"
            label="scope"
          />
        </div>
      );
    }

    render(
      <QueryClientProvider client={client}>
        <ControlledHarness />
      </QueryClientProvider>,
    );

    await user.click(screen.getByRole("button", { name: "hydrate" }));
    const alpha = await screen.findByRole("checkbox", { name: "Alpha" });
    expect(alpha).toBeChecked();

    await user.click(alpha);
    expect(await screen.findByRole("alert")).toHaveTextContent(i18n.t("projects:scope.pickOne"));
    await waitFor(() => expect(onValidChange).toHaveBeenLastCalledWith(false));
  });

  it.each([0, 1, 60, 1000, 5000])(
    "handles boundary size N=%i with progressive Show more cap",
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

      function Harness() {
        const [ids, setIds] = useState<string[]>(count > 0 ? [`prj_${count - 1}`] : []);
        return (
          <ProjectScopePicker
            tenant="acme"
            value={ids}
            onChange={setIds}
            idPrefix="b"
            label="scope"
          />
        );
      }

      render(
        <QueryClientProvider client={client}>
          <Harness />
        </QueryClientProvider>,
      );

      if (count === 0) {
        await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.selected") }));
        expect(await screen.findByText(i18n.t("projects:scope.none"))).toBeVisible();
        expect(
          screen.queryByPlaceholderText(i18n.t("projects:scope.searchPlaceholder")),
        ).toBeNull();
        return;
      }

      const expectedInitial = Math.min(count, 60);
      expect(screen.getAllByRole("checkbox")).toHaveLength(expectedInitial);
      const lastBox = screen.getByRole("checkbox", { name: `Project ${count - 1}` });
      expect(lastBox).toBeChecked();

      if (count <= 60) {
        expect(
          screen.queryByRole("button", { name: i18n.t("common:actions.showMore") }),
        ).toBeNull();
      } else {
        const showMore = screen.getByRole("button", { name: i18n.t("common:actions.showMore") });
        await user.click(showMore);
        expect(screen.getAllByRole("checkbox")).toHaveLength(Math.min(count, 120));
      }
    },
  );

  it("applies Select all and Clear selection over the full filtered list rather than only the visible slice", async () => {
    const user = userEvent.setup();
    const items = [
      ...Array.from({ length: 100 }, (_, i) => ({
        id: `prj_a_${i}`,
        name: `Group A ${i}`,
        slug: `group-a-${i}`,
        status: "active" as const,
      })),
      ...Array.from({ length: 100 }, (_, i) => ({
        id: `prj_b_${i}`,
        name: `Group B ${i}`,
        slug: `group-b-${i}`,
        status: "active" as const,
      })),
    ];
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["tenant", "acme", "projects"], items);

    let latestValue: string[] = ["prj_b_0"];
    function Harness() {
      const [ids, setIds] = useState<string[]>(["prj_b_0"]);
      return (
        <ProjectScopePicker
          tenant="acme"
          value={ids}
          onChange={(next) => {
            latestValue = next;
            setIds(next);
          }}
          idPrefix="bulk"
          label="scope"
        />
      );
    }

    render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    );

    const search = screen.getByPlaceholderText(i18n.t("projects:scope.searchPlaceholder"));
    await fillInput(user, search, "group-a");
    expect(screen.getAllByRole("checkbox")).toHaveLength(60);

    await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.selectAll") }));
    expect(latestValue).toHaveLength(101);
    expect(latestValue).toContain("prj_b_0");
    expect(latestValue).toContain("prj_a_99");

    await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.clearSelection") }));
    expect(latestValue).toEqual(["prj_b_0"]);

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.clear") }));
    await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.selectAll") }));
    expect(latestValue).toHaveLength(200);

    await user.click(screen.getByRole("button", { name: i18n.t("projects:scope.clearSelection") }));
    expect(latestValue).toEqual([]);
  });

  it("preserves unknown and archived project IDs until explicitly unchecked", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        { id: "prj_1", name: "Alpha", slug: "alpha", status: "active" },
        { id: "prj_2", name: "Beta", slug: "beta", status: "active" },
        { id: "prj_arch", name: "Old Project", slug: "old", status: "archived" },
      ],
    } as never);

    let latestValue: string[] = ["prj_unknown", "prj_arch", "prj_unknown"];
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    function Harness() {
      const [ids, setIds] = useState<string[]>(["prj_unknown", "prj_arch", "prj_unknown"]);
      return (
        <ProjectScopePicker
          tenant="acme"
          value={ids}
          onChange={(next) => {
            latestValue = next;
            setIds(next);
          }}
          idPrefix="unk"
          label="scope"
        />
      );
    }

    render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    );

    const unknownBox = await screen.findByRole("checkbox", { name: "prj_unknown" });
    const archivedBox = screen.getByRole("checkbox", { name: "Old Project" });
    expect(unknownBox).toBeChecked();
    expect(archivedBox).toBeChecked();

    await user.click(screen.getByRole("checkbox", { name: "Alpha" }));
    expect(latestValue).toContain("prj_unknown");
    expect(latestValue).toContain("prj_arch");
    expect(latestValue).toContain("prj_1");

    await user.click(unknownBox);
    expect(latestValue).not.toContain("prj_unknown");
    expect(latestValue).toContain("prj_arch");

    await user.click(archivedBox);
    expect(latestValue).toEqual(["prj_1"]);
    expect(screen.queryByRole("checkbox", { name: "Old Project" })).toBeNull();
  });
});
