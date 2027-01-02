import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import { modelGatewayKeys } from "~/features/model-gateway/api";
import { ProvidersPage } from "~/features/model-gateway/components/ProvidersPage";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { renderWithQueryClient } from "~/test/render";

const mocks = vi.hoisted(() => ({
  editorMounts: 0,
}));

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/model-gateway/components/ModelGatewayGate", () => ({
  ModelGatewayGate: ({ children }: { children?: ReactNode }) => <>{children}</>,
}));

vi.mock("~/features/model-gateway/components/GatewayDisabledNotice", () => ({
  GatewayDisabledNotice: () => null,
}));

vi.mock("~/features/model-gateway/components/GatewaySettingsDrawer", () => ({
  GatewaySettingsButton: () => null,
}));

vi.mock("~/features/model-gateway/components/MagpieProviderPluginsDrawer", () => ({
  MagpieProviderPluginsDrawerButton: () => null,
}));

vi.mock("~/features/model-gateway/components/PluginsDrawer", () => ({
  PluginsDrawerButton: () => null,
}));

vi.mock("~/features/model-gateway/components/ProviderEditorSheet", () => ({
  ProviderEditorSheet: ({ onClose }: { onClose: () => void }) => {
    mocks.editorMounts += 1;
    return (
      <div data-testid="lazy-provider-editor">
        <button type="button" onClick={onClose}>
          Close Editor
        </button>
      </div>
    );
  },
}));

afterEach(() => {
  mocks.editorMounts = 0;
  vi.restoreAllMocks();
});

describe("ProvidersPage lazy editor, project query gating, and scoped invalidation", () => {
  it("skips tenantProjectsQuery when all loaded providers are tenant-wide and lazy-loads ProviderEditorSheet only when opened", async () => {
    const user = userEvent.setup();
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
      items: [
        makeGatewayProvider({ id: "mgw_1", name: "Global OpenAI", allowed_project_ids: [] }),
        makeGatewayProvider({ id: "mgw_2", name: "Global Anthropic", allowed_project_ids: [] }),
      ],
    });
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(<ProvidersPage tenant="acme" />);

    expect(await screen.findByRole("button", { name: "Global OpenAI" })).toBeVisible();
    expect(listProjects).not.toHaveBeenCalled();
    expect(mocks.editorMounts).toBe(0);
    expect(screen.queryByTestId("lazy-provider-editor")).toBeNull();

    await user.click(screen.getByRole("button", { name: "Global OpenAI" }));
    expect(await screen.findByTestId("lazy-provider-editor")).toBeVisible();
    expect(mocks.editorMounts).toBe(1);
  });

  it("fetches tenantProjectsQuery when at least one provider has allowed_project_ids", async () => {
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({
      items: [
        makeGatewayProvider({
          id: "mgw_scoped",
          name: "Scoped OpenAI",
          allowed_project_ids: ["prj_1"],
        }),
      ],
    });
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: [
        {
          id: "prj_1",
          tenant_id: "tnt_acme",
          slug: "alpha",
          name: "Alpha Project",
          description: "",
          status: "active",
          created_at: "2026-01-01T00:00:00Z",
          updated_at: "2026-01-01T00:00:00Z",
        } as never,
      ],
    });

    renderWithQueryClient(<ProvidersPage tenant="acme" />);

    expect(await screen.findByText("Alpha Project")).toBeVisible();
    expect(listProjects).toHaveBeenCalledTimes(1);
  });

  it("uses scoped catalogRouteFilters when toggling provider status and preserves immutable revision details", async () => {
    const user = userEvent.setup();
    const provider = makeGatewayProvider({
      id: "mgw_toggle",
      name: "Toggle OpenAI",
      status: "active",
      allowed_project_ids: [],
    });
    vi.spyOn(api.modelGateway, "listProviders").mockResolvedValue({ items: [provider] });
    const updateProvider = vi
      .spyOn(api.modelGateway, "updateProvider")
      .mockResolvedValue({ ...provider, status: "disabled" });

    const { queryClient } = renderWithQueryClient(<ProvidersPage tenant="acme" />);

    const affectedGroupKey = modelGatewayKeys.routeGroup("acme", "mrg_affected");
    const unrelatedGroupKey = modelGatewayKeys.routeGroup("acme", "mrg_unrelated");
    const revDetailKey = [
      ...modelGatewayKeys.revisions("acme", "mrg_affected"),
      "detail",
      "mrr_1",
    ] as const;
    const revPageKey = [...modelGatewayKeys.revisions("acme", "mrg_affected"), "page", ""] as const;

    queryClient.setQueryData(affectedGroupKey, {
      id: "mrg_affected",
      managed_mode: "manual",
      members: [{ provider_id: "mgw_toggle" }],
    });
    queryClient.setQueryData(unrelatedGroupKey, {
      id: "mrg_unrelated",
      managed_mode: "manual",
      members: [{ provider_id: "mgw_other" }],
    });
    queryClient.setQueryData(revDetailKey, { id: "mrr_1" });
    queryClient.setQueryData(revPageKey, { items: [] });

    const toggle = await screen.findByRole("switch", { name: /Toggle OpenAI/ });
    await user.click(toggle);

    await waitFor(() => expect(updateProvider).toHaveBeenCalledTimes(1));
    expect(queryClient.getQueryState(revDetailKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(unrelatedGroupKey)?.isInvalidated).toBe(false);
    expect(queryClient.getQueryState(affectedGroupKey)?.isInvalidated).toBe(true);
    expect(queryClient.getQueryState(revPageKey)?.isInvalidated).toBe(true);
  });
});
