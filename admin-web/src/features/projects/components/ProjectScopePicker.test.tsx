import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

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

  it("lists the projects once loaded", async () => {
    vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [{ id: "prj_1", name: "Alpha", status: "active" }],
    } as never);
    renderPicker();
    expect(await screen.findByRole("checkbox", { name: "Alpha" })).toBeTruthy();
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
    await user.type(search, "beta");
    expect(screen.queryByRole("checkbox", { name: "Alpha" })).toBeNull();
    await user.click(screen.getByRole("checkbox", { name: "Beta" }));
    await user.clear(search);
    expect(screen.getByRole("checkbox", { name: "Alpha" })).toBeChecked();
    expect(screen.getByRole("checkbox", { name: "Beta" })).toBeChecked();
  });
});
