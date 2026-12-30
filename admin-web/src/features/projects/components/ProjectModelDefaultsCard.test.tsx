import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ProjectModelDefaultsCard } from "~/features/projects/components/ProjectModelDefaultsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

const perms = vi.hoisted(() => ({ canEdit: true, canListRoutes: true }));
vi.mock("~/features/access/useCan", () => ({
  useCan: (action: string) =>
    action === "project.manage"
      ? perms.canEdit
      : action === "model_gateway.manage"
        ? perms.canListRoutes
        : false,
}));

const PROJECT: components["schemas"]["Project"] = {
  id: "prj_1",
  slug: "core",
  name: "Core",
  description: "",
  status: "active",
  member_count: 1,
  instance_count: 0,
  model_key_issuers: "inherit",
  model_gateway_defaults: { claude_code: "claude-sonnet-4-6" },
  created_at: "2026-10-01T00:00:00Z",
};

beforeAll(() => {
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  }
  if (!Element.prototype.scrollIntoView) {
    Element.prototype.scrollIntoView = () => {};
  }
});

beforeEach(() => {
  perms.canEdit = true;
  perms.canListRoutes = true;
  vi.spyOn(api.tenants, "get").mockResolvedValue({
    id: "tnt_acme",
    slug: "acme",
    name: "Acme",
    status: "active",
    security_policy: { model_gateway_default_models: {} },
  } as never);
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe("ProjectModelDefaultsCard", () => {
  it("defers allRouteGroupsQuery until picker focus/open and keeps 0 fetches when !canEdit", async () => {
    const listRoutes = vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_1",
          name: "Claude Sonnet",
          model_slug: "claude-sonnet-4-6",
          status: "published",
          allowed_project_ids: [],
          members: [],
        },
        {
          id: "mrg_2",
          name: "GPT 5.3 Codex",
          model_slug: "gpt-5.3-codex",
          status: "published",
          allowed_project_ids: ["prj_1"],
          members: [],
        },
      ],
    } as never);

    perms.canEdit = false;
    const { unmount } = renderWithQueryClient(
      <ProjectModelDefaultsCard tenant="acme" project={PROJECT} />,
    );
    await screen.findByTestId("project-model-defaults");
    const readonlySelect = screen.getByRole("combobox", {
      name: i18n.t("modelGateway:defaultModels.claudeCode"),
    });
    expect(readonlySelect).toHaveTextContent("claude-sonnet-4-6");
    fireEvent.focus(readonlySelect);
    await new Promise((r) => setTimeout(r, 30));
    expect(listRoutes).toHaveBeenCalledTimes(0);
    unmount();

    perms.canEdit = true;
    const user = userEvent.setup();
    renderWithQueryClient(<ProjectModelDefaultsCard tenant="acme" project={PROJECT} />);
    await screen.findByTestId("project-model-defaults");
    expect(listRoutes).toHaveBeenCalledTimes(0);

    const codexSelect = screen.getByRole("combobox", {
      name: i18n.t("modelGateway:defaultModels.codex"),
    });
    await user.click(codexSelect);
    await waitFor(() => expect(listRoutes).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("option", { name: "gpt-5.3-codex" })).toBeVisible();
  });

  it("refetches on reopen/refocus after an initial load error", async () => {
    const listRoutes = vi
      .spyOn(api.modelRouteGroups, "list")
      .mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "boom", {}, "req_err_1"))
      .mockResolvedValueOnce({
        items: [
          {
            id: "mrg_2",
            name: "GPT 5.3 Codex",
            model_slug: "gpt-5.3-codex",
            status: "published",
            allowed_project_ids: [],
            members: [],
          },
        ],
      } as never);

    renderWithQueryClient(<ProjectModelDefaultsCard tenant="acme" project={PROJECT} />);
    await screen.findByTestId("project-model-defaults");

    const codexSelect = screen.getByRole("combobox", {
      name: i18n.t("modelGateway:defaultModels.codex"),
    });
    fireEvent.focus(codexSelect);
    expect(await screen.findByRole("alert")).toHaveTextContent("req_err_1");
    expect(listRoutes).toHaveBeenCalledTimes(1);

    fireEvent.blur(codexSelect);
    fireEvent.focus(codexSelect);
    await waitFor(() => expect(listRoutes).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  });
});
