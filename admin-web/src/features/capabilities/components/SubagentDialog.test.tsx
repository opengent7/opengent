import type { components } from "@opengent/sdk";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { SubagentDialog } from "~/features/capabilities/components/SubagentDialog";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("~/features/access/useCan", () => ({
  useCan: (action: string) => action === "model_gateway.manage",
}));

afterEach(() => {
  vi.restoreAllMocks();
});

describe("SubagentDialog Base UI Autocomplete", () => {
  it("selects a published model route group via Base UI Autocomplete without raw datalist and saves", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({
      items: [
        {
          id: "mrg_1",
          name: "Claude Sonnet",
          model_slug: "claude-sonnet-4-6",
          description: "",
          strategy: "order",
          status: "published",
          draft_version: 1,
          members: [],
          allowed_project_ids: [],
          created_at: "2026-12-01T00:00:00Z",
          updated_at: "2026-12-01T00:00:00Z",
        },
        {
          id: "mrg_2",
          name: "Draft Model",
          model_slug: "draft-only",
          description: "",
          strategy: "order",
          status: "draft",
          draft_version: 1,
          members: [],
          allowed_project_ids: [],
          created_at: "2026-12-01T00:00:00Z",
          updated_at: "2026-12-01T00:00:00Z",
        },
      ],
    });
    const createSpy = vi.spyOn(api.subagents, "create").mockResolvedValue({
      id: "sba_1",
      scope: "tenant",
      name: "security-reviewer",
      description: "",
      model: "claude-sonnet-4-6",
      effort: "high",
      tools: ["Read", "Grep"],
      prompt: "Audit changes for isolation bugs.",
      applicable_agents: [],
      status: "active",
      mode: "default",
      version: 1,
      created_by: "usr_1",
      created_at: "2026-12-22T00:00:00Z",
      updated_at: "2026-12-22T00:00:00Z",
    } as components["schemas"]["Subagent"]);

    const onClose = vi.fn();
    renderWithQueryClient(<SubagentDialog tenant="acme" initial={null} onClose={onClose} />);

    await user.type(
      await screen.findByLabelText(i18n.t("capabilities:fields.name")),
      "security-reviewer",
    );

    const modelInput = screen.getByLabelText(i18n.t("capabilities:subagent.model"));
    expect(document.querySelector("datalist")).toBeNull();
    await user.click(modelInput);
    await user.click(await screen.findByRole("option", { name: "claude-sonnet-4-6" }));
    expect(modelInput).toHaveValue("claude-sonnet-4-6");
    expect(screen.queryByRole("option", { name: "draft-only" })).toBeNull();

    await user.type(screen.getByLabelText(i18n.t("capabilities:subagent.tools")), "Read, Grep");
    await user.type(
      screen.getByLabelText(i18n.t("capabilities:subagent.prompt")),
      "Audit changes for isolation bugs.",
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));

    await waitFor(() => expect(createSpy).toHaveBeenCalledTimes(1));
    expect(createSpy.mock.calls[0]?.[0]?.body).toMatchObject({
      name: "security-reviewer",
      model: "claude-sonnet-4-6",
      tools: ["Read", "Grep"],
      prompt: "Audit changes for isolation bugs.",
    });
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
