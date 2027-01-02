import type { components } from "@opengent/sdk";
import { OpenGentApiError } from "@opengent/sdk";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { ProjectModelDefaultsCard } from "~/features/projects/components/ProjectModelDefaultsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

const perms = vi.hoisted(() => ({ canEdit: true }));
vi.mock("~/features/access/useCan", () => ({
  useCan: (action: string) => (action === "project.manage" ? perms.canEdit : false),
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
  it("defers listMyModelKeyModels until picker focus/open, filters by protocol for project admins without model_gateway.manage, and keeps 0 fetches when !canEdit", async () => {
    const listModels = vi.spyOn(api.modelVirtualKeys, "listMyModelKeyModels").mockResolvedValue({
      items: [
        { protocol: "anthropic", slug: "claude-sonnet-4-6", name: "Claude Sonnet" },
        { protocol: "responses", slug: "gpt-5.3-codex", name: "GPT 5.3 Codex" },
        { protocol: "chat", slug: "deepseek-chat", name: "DeepSeek Chat" },
      ],
    } as never);

    perms.canEdit = false;
    const { unmount } = renderWithQueryClient(
      <ProjectModelDefaultsCard tenant="acme" project={PROJECT} />,
    );
    await screen.findByTestId("project-model-defaults");
    const readonlySelect = screen.getByRole("combobox", {
      name: i18n.t("projects:modelDefaults.lanes.claudeCode"),
    });
    expect(readonlySelect).toHaveTextContent("claude-sonnet-4-6");
    fireEvent.focus(readonlySelect);
    await new Promise((r) => setTimeout(r, 30));
    expect(listModels).toHaveBeenCalledTimes(0);
    unmount();

    perms.canEdit = true;
    const user = userEvent.setup();
    renderWithQueryClient(<ProjectModelDefaultsCard tenant="acme" project={PROJECT} />);
    await screen.findByTestId("project-model-defaults");
    expect(listModels).toHaveBeenCalledTimes(0);

    const codexSelect = screen.getByRole("combobox", {
      name: i18n.t("projects:modelDefaults.lanes.codex"),
    });
    await user.click(codexSelect);
    await waitFor(() => expect(listModels).toHaveBeenCalledTimes(1));
    expect(listModels).toHaveBeenCalledWith(
      expect.objectContaining({
        headers: { "X-OpenGent-Tenant": "acme" },
        query: { project_id: "prj_1" },
      }),
    );
    expect(
      await screen.findByRole("option", { name: "GPT 5.3 Codex (gpt-5.3-codex)" }),
    ).toBeVisible();
    expect(screen.queryByRole("option", { name: /claude-sonnet-4-6/ })).toBeNull();
    expect(screen.queryByRole("option", { name: /deepseek-chat/ })).toBeNull();
  });

  it("shows unavailable fallback for a previously saved slug missing from the protocol list and lets admins clear it", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelVirtualKeys, "listMyModelKeyModels").mockResolvedValue({
      items: [{ protocol: "anthropic", slug: "claude-opus-4-6", name: "Claude Opus" }],
    } as never);
    const update = vi.spyOn(api.projects, "update").mockResolvedValue({
      ...PROJECT,
      model_gateway_defaults: {},
    });

    renderWithQueryClient(
      <ProjectModelDefaultsCard
        tenant="acme"
        project={{ ...PROJECT, model_gateway_defaults: { claude_code: "legacy-claude" } }}
      />,
    );
    const claudeSelect = await screen.findByRole("combobox", {
      name: i18n.t("projects:modelDefaults.lanes.claudeCode"),
    });
    await user.click(claudeSelect);
    expect(
      await screen.findByRole("option", {
        name: i18n.t("projects:modelDefaults.unavailableOption", { value: "legacy-claude" }),
      }),
    ).toBeVisible();
    await user.click(
      screen.getByRole("option", { name: i18n.t("projects:modelDefaults.inheritAuto") }),
    );
    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith({
        headers: { "X-OpenGent-Tenant": "acme" },
        path: { project: "prj_1" },
        body: { model_gateway_defaults: {} },
      }),
    );
  });

  it("refetches on reopen/refocus after an initial load error", async () => {
    const listModels = vi
      .spyOn(api.modelVirtualKeys, "listMyModelKeyModels")
      .mockRejectedValueOnce(new OpenGentApiError(500, "INTERNAL", "boom", {}, "req_err_1"))
      .mockResolvedValueOnce({
        items: [{ protocol: "responses", slug: "gpt-5.3-codex", name: "GPT 5.3 Codex" }],
      } as never);

    renderWithQueryClient(<ProjectModelDefaultsCard tenant="acme" project={PROJECT} />);
    await screen.findByTestId("project-model-defaults");

    const codexSelect = screen.getByRole("combobox", {
      name: i18n.t("projects:modelDefaults.lanes.codex"),
    });
    fireEvent.focus(codexSelect);
    expect(await screen.findByRole("alert")).toHaveTextContent("req_err_1");
    expect(listModels).toHaveBeenCalledTimes(1);

    fireEvent.blur(codexSelect);
    fireEvent.focus(codexSelect);
    await waitFor(() => expect(listModels).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  });
});
