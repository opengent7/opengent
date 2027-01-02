import type { components } from "@opengent/sdk";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { RuntimeVerificationSettingsCard } from "~/features/platform/components/RuntimeVerificationSettingsCard";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

const BASE_SETTINGS: components["schemas"]["SystemSettings"] = {
  public_url: "https://opengent.example.com",
  env_domain: "env.opengent.example.com",
  branding: { display_name: "OpenGent" },
  default_locale: "zh-CN",
  default_timezone: "Asia/Shanghai",
  updated_at: "2026-10-20T08:00:00Z",
};

describe("RuntimeVerificationSettingsCard", () => {
  it("auto-selects a single active project, lists project members, and saves via updateRuntimeVerificationSettings", async () => {
    vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: [{ id: "tnt_1", slug: "acme", name: "Acme", status: "active" }],
    } as never);
    vi.spyOn(api.platform, "listProjects").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core", status: "active" }],
    } as never);
    const listMembers = vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [
        {
          user_id: "usr_1",
          email: "alice@acme.test",
          name: "Alice",
          role: "project_admin",
          added_at: "2026-10-01T00:00:00Z",
        },
      ],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    const updateVerif = vi
      .spyOn(api.platform, "updateRuntimeVerificationSettings")
      .mockResolvedValue({
        ...BASE_SETTINGS,
        verification: { tenant_id: "tnt_1", project_id: "prj_1", owner_id: "usr_1" },
      });
    const updateSys = vi.spyOn(api.platform, "updateSystemSettings");

    const user = userEvent.setup();
    renderWithQueryClient(<RuntimeVerificationSettingsCard settings={BASE_SETTINGS} />);

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("platform:verification.tenant") }),
    );
    await user.click(await screen.findByRole("option", { name: "Acme" }));

    await waitFor(() =>
      expect(
        screen.getByRole("combobox", { name: i18n.t("platform:verification.project") }),
      ).toHaveTextContent("Core"),
    );
    expect(listMembers).not.toHaveBeenCalled();

    await user.click(screen.getByRole("combobox", { name: i18n.t("platform:verification.owner") }));
    await user.click(await screen.findByRole("option", { name: "Alice (alice@acme.test)" }));

    expect(listMembers).toHaveBeenCalledWith(
      expect.objectContaining({
        headers: { "X-OpenGent-Tenant": "tnt_1" },
        path: { project: "prj_1" },
      }),
    );

    await user.click(screen.getByRole("button", { name: i18n.t("common:actions.save") }));
    await waitFor(() =>
      expect(updateVerif).toHaveBeenCalledWith({
        body: {
          verification: {
            tenant_id: "tnt_1",
            project_id: "prj_1",
            owner_id: "usr_1",
            instance_class: undefined,
          },
        },
      }),
    );
    expect(updateSys).not.toHaveBeenCalled();
  });

  it("clears verification configuration with confirmation via updateRuntimeVerificationSettings", async () => {
    vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: [{ id: "tnt_1", slug: "acme", name: "Acme", status: "active" }],
    } as never);
    const listProjects = vi.spyOn(api.platform, "listProjects").mockResolvedValue({
      items: [{ id: "prj_1", name: "Core", status: "active" }],
    } as never);
    const getProject = vi.spyOn(api.projects, "get").mockResolvedValue({
      id: "prj_1",
      name: "Core",
      status: "active",
    } as never);
    const listMembers = vi.spyOn(api.projects, "listMembers").mockResolvedValue({
      items: [
        {
          user_id: "usr_1",
          email: "alice@acme.test",
          name: "Alice",
          role: "project_admin",
          added_at: "2026-10-01T00:00:00Z",
        },
      ],
    } as never);
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);
    const updateVerif = vi
      .spyOn(api.platform, "updateRuntimeVerificationSettings")
      .mockResolvedValue(BASE_SETTINGS);

    const user = userEvent.setup();
    renderWithQueryClient(
      <RuntimeVerificationSettingsCard
        settings={{
          ...BASE_SETTINGS,
          verification: { tenant_id: "tnt_1", project_id: "prj_1", owner_id: "usr_1" },
        }}
      />,
    );

    await waitFor(() => expect(getProject).toHaveBeenCalledTimes(1));
    expect(listProjects).not.toHaveBeenCalled();
    expect(listMembers).toHaveBeenCalledTimes(1);
    expect(listMembers).toHaveBeenCalledWith(
      expect.objectContaining({ query: { user_id: ["usr_1"], page_size: 1 } }),
    );

    await user.click(
      screen.getByRole("button", { name: i18n.t("platform:verification.clearAction") }),
    );
    const dialog = await screen.findByRole("alertdialog");
    await user.click(
      within(dialog).getByRole("button", { name: i18n.t("platform:verification.clearAction") }),
    );

    await waitFor(() =>
      expect(updateVerif).toHaveBeenCalledWith({
        body: { verification: null },
      }),
    );
  });

  it("loads a single page of active projects and searches server-side without a collect waterfall", async () => {
    vi.spyOn(api.tenants, "list").mockResolvedValue({
      items: [{ id: "tnt_1", slug: "acme", name: "Acme", status: "active" }],
    } as never);
    const listProjects = vi.spyOn(api.platform, "listProjects").mockImplementation(async (args) => {
      if (args?.query?.q === "billing") {
        return {
          items: [{ id: "prj_999", name: "Billing Core", status: "active" }],
        } as never;
      }
      return {
        items: [
          { id: "prj_1", name: "Alpha", status: "active" },
          { id: "prj_2", name: "Beta", status: "active" },
        ],
        next_page_token: "page2",
      } as never;
    });
    vi.spyOn(api.instanceClasses, "list").mockResolvedValue({ items: [] } as never);

    const user = userEvent.setup();
    renderWithQueryClient(<RuntimeVerificationSettingsCard settings={BASE_SETTINGS} />);

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("platform:verification.tenant") }),
    );
    await user.click(await screen.findByRole("option", { name: "Acme" }));

    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
    expect(listProjects).toHaveBeenCalledWith(
      expect.objectContaining({
        query: { tenant_id: "tnt_1", status: "active", page_size: 20 },
      }),
    );

    await user.click(
      screen.getByRole("combobox", { name: i18n.t("platform:verification.project") }),
    );
    const searchInput = await screen.findByPlaceholderText(i18n.t("platform:projects.search"));
    await user.type(searchInput, "billing");
    expect(await screen.findByRole("option", { name: "Billing Core" })).toBeVisible();
  });
});
