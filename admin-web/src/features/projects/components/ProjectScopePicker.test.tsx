import { OpenGentApiError } from "@opengent/sdk";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ProjectScopePicker } from "~/features/projects/components/ProjectScopePicker";
import { i18n } from "~/i18n";

afterEach(() => vi.restoreAllMocks());

function renderPicker() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ProjectScopePicker
        tenant="acme"
        value={["prj_1"]}
        onChange={() => {}}
        idPrefix="t"
        label="scope"
      />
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
});
