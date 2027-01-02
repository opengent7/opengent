import type { components } from "@opengent/sdk";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { SubagentDialog } from "~/features/capabilities/components/SubagentDialog";
import { i18n } from "~/i18n";
import { fillInput, renderWithQueryClient } from "~/test/render";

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

    await fillInput(
      user,
      await screen.findByLabelText(i18n.t("capabilities:fields.name")),
      "security-reviewer",
    );

    const modelInput = screen.getByLabelText(i18n.t("capabilities:subagent.model"));
    expect(document.querySelector("datalist")).toBeNull();
    await user.click(modelInput);
    await user.click(await screen.findByRole("option", { name: "claude-sonnet-4-6" }));
    expect(modelInput).toHaveValue("claude-sonnet-4-6");
    expect(screen.queryByRole("option", { name: "draft-only" })).toBeNull();

    await fillInput(
      user,
      screen.getByLabelText(i18n.t("capabilities:subagent.tools")),
      "Read, Grep",
    );
    await fillInput(
      user,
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

  it("defers route groups fetch until model focus, recovers after error on refocus, and caps options to 60", async () => {
    const user = userEvent.setup();
    const listSpy = vi
      .spyOn(api.modelRouteGroups, "list")
      .mockRejectedValueOnce(new Error("transient"))
      .mockResolvedValueOnce({
        items: Array.from({ length: 150 }, (_, i) => ({
          id: `mrg_${i}`,
          name: `Model ${i}`,
          model_slug: `model-${String(i).padStart(3, "0")}`,
          description: "",
          strategy: "order",
          status: "published",
          draft_version: 1,
          members: [],
          allowed_project_ids: [],
          created_at: "2026-12-01T00:00:00Z",
          updated_at: "2026-12-01T00:00:00Z",
        })),
      } as never);

    const { queryClient } = renderWithQueryClient(
      <SubagentDialog tenant="acme" initial={null} onClose={() => {}} />,
    );
    await screen.findByLabelText(i18n.t("capabilities:fields.name"));
    await new Promise((r) => setTimeout(r, 30));
    expect(listSpy).toHaveBeenCalledTimes(0);

    const modelInput = screen.getByLabelText(i18n.t("capabilities:subagent.model"));
    fireEvent.focus(modelInput);
    await waitFor(() =>
      expect(queryClient.getQueryState(allRouteGroupsQuery("acme").queryKey)?.status).toBe("error"),
    );
    expect(listSpy).toHaveBeenCalledTimes(1);

    fireEvent.blur(modelInput);
    await user.click(modelInput);
    await waitFor(() => expect(listSpy).toHaveBeenCalledTimes(2));

    const options = await screen.findAllByRole("option");
    expect(options).toHaveLength(60);

    await fillInput(user, modelInput, "model-145");
    const targetOption = await screen.findByRole("option", { name: "model-145" });
    await user.click(targetOption);
    expect(modelInput).toHaveValue("model-145");
  });

  it("promotes exact case-insensitive model match ahead of 60 prefix matches", async () => {
    const user = userEvent.setup();
    const items = [
      ...Array.from({ length: 60 }, (_, i) => ({
        id: `mrg_ext_${i}`,
        name: `Model Extension ${i}`,
        model_slug: `model-1-extension-${String(i).padStart(2, "0")}`,
        description: "",
        strategy: "order",
        status: "published",
        draft_version: 1,
        members: [],
        allowed_project_ids: [],
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
      })),
      {
        id: "mrg_exact",
        name: "Model 1",
        model_slug: "model-1",
        description: "",
        strategy: "order",
        status: "published",
        draft_version: 1,
        members: [],
        allowed_project_ids: [],
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T00:00:00Z",
      },
    ];
    vi.spyOn(api.modelRouteGroups, "list").mockResolvedValue({ items } as never);

    renderWithQueryClient(<SubagentDialog tenant="acme" initial={null} onClose={() => {}} />);

    const modelInput = screen.getByLabelText(i18n.t("capabilities:subagent.model"));
    await user.click(modelInput);
    await fillInput(user, modelInput, "MODEL-1");

    const options = await screen.findAllByRole("option");
    expect(options).toHaveLength(60);
    expect(options[0]).toHaveTextContent("model-1");
    await user.click(options[0]!);
    expect(modelInput).toHaveValue("model-1");
  });
});
