import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { GatewayProvider } from "~/features/model-gateway/api";
import { ProviderDetailPage } from "~/features/model-gateway/components/ProviderDetailPage";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";
import { i18n } from "~/i18n";
import { renderWithQueryClient } from "~/test/render";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children?: ReactNode }) => <a href="/">{children}</a>,
  useNavigate: () => vi.fn(),
}));

vi.mock("~/features/model-gateway/components/ModelGatewayGate", () => ({
  ModelGatewayGate: ({ children }: { children: ReactNode }) => <>{children}</>,
}));

vi.mock("~/features/model-gateway/components/AccountsTable", () => ({
  AccountsTable: () => <div data-testid="accounts-table" />,
}));

vi.mock("~/features/model-gateway/components/CatalogTable", () => ({
  CatalogTable: () => <div data-testid="catalog-table" />,
}));

vi.mock("~/features/model-gateway/components/ModelSyncCard", () => ({
  ModelSyncCard: () => <div data-testid="model-sync-card" />,
}));

vi.mock("~/features/model-gateway/components/ConnectionTestButton", () => ({
  ConnectionTestButton: () => null,
}));

vi.mock("~/features/model-gateway/components/ConnectorCompatNotice", () => ({
  ConnectorCompatNotice: () => null,
}));

vi.mock("~/features/model-gateway/components/ProviderEditorSheet", () => ({
  ProviderEditorSheet: () => <div data-testid="lazy-detail-editor" />,
}));

beforeEach(() => {
  vi.spyOn(api.modelGateway, "getProvider").mockResolvedValue(
    makeGatewayProvider({ id: "mgw_1", name: "Primary OpenAI", allowed_project_ids: [] }),
  );
});

afterEach(() => vi.restoreAllMocks());

describe("ProviderDetailPage project map lookup and query gating", () => {
  it("skips tenantProjectsQuery when allowed_project_ids is empty (tenant-wide provider)", async () => {
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({ items: [] });

    renderWithQueryClient(
      <ProviderDetailPage tenant="acme" providerId="mgw_1" onTabChange={vi.fn()} />,
    );

    expect(await screen.findByText("Primary OpenAI")).toBeVisible();
    expect(screen.getByText(i18n.t("config:allProjects"))).toBeVisible();
    expect(listProjects).not.toHaveBeenCalled();
  });

  it.each([
    {
      label: "matches known project IDs and preserves unknown ID fallback",
      allowedIds: ["prj_1", "prj_unknown", "prj_3"],
      projects: [
        { id: "prj_1", name: "Alpha" },
        { id: "prj_2", name: "Beta" },
        { id: "prj_3", name: "Gamma" },
      ],
      expected: ["Alpha", "prj_unknown", "Gamma"],
    },
    {
      label: "falls back to raw IDs when project list is empty",
      allowedIds: ["prj_deleted_1", "prj_deleted_2"],
      projects: [],
      expected: ["prj_deleted_1", "prj_deleted_2"],
    },
  ])("$label via O(1) Map lookup", async ({ allowedIds, projects, expected }) => {
    const provider: GatewayProvider = makeGatewayProvider({
      id: "mgw_scoped",
      name: "Scoped OpenAI",
      allowed_project_ids: allowedIds,
    });
    vi.spyOn(api.modelGateway, "getProvider").mockResolvedValue(provider);
    const listProjects = vi.spyOn(api.projects, "list").mockResolvedValue({
      items: projects.map((p) => ({
        ...p,
        tenant_id: "tnt_acme",
        slug: p.id,
        description: "",
        status: "active",
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:00Z",
      })) as never,
    });

    renderWithQueryClient(
      <ProviderDetailPage tenant="acme" providerId="mgw_scoped" onTabChange={vi.fn()} />,
    );

    const joined = expected.join(i18n.t("modelGateway:listSeparator"));
    expect(await screen.findByText(joined)).toBeVisible();
    await waitFor(() => expect(listProjects).toHaveBeenCalledTimes(1));
  });

  it("renders ModelSyncCard inside the models tab only when fetch_models is not false", async () => {
    const { rerender } = renderWithQueryClient(
      <ProviderDetailPage tenant="acme" providerId="mgw_1" tab="accounts" onTabChange={vi.fn()} />,
    );
    expect(await screen.findByTestId("accounts-table")).toBeVisible();
    expect(screen.queryByTestId("model-sync-card")).toBeNull();

    rerender(
      <ProviderDetailPage tenant="acme" providerId="mgw_1" tab="models" onTabChange={vi.fn()} />,
    );
    expect(await screen.findByTestId("model-sync-card")).toBeVisible();
    expect(screen.getByTestId("catalog-table")).toBeVisible();

    vi.spyOn(api.modelGateway, "getProvider").mockResolvedValue(
      makeGatewayProvider({ id: "mgw_no_fetch", name: "Manual Only", fetch_models: false }),
    );
    renderWithQueryClient(
      <ProviderDetailPage
        tenant="acme"
        providerId="mgw_no_fetch"
        tab="models"
        onTabChange={vi.fn()}
      />,
    );
    expect(await screen.findByText("Manual Only")).toBeVisible();
    expect(screen.getAllByTestId("model-sync-card")).toHaveLength(1);
  });

  it("resolves external connector default and accounts tab to models tab", async () => {
    vi.spyOn(api.modelGateway, "getProvider").mockResolvedValue(
      makeGatewayProvider({
        id: "mgw_ext",
        name: "External Gateway",
        provider_kind: "external_connector",
        plugin_key: "litellm",
        conversion: "backend",
        fetch_models: true,
      }),
    );

    renderWithQueryClient(
      <ProviderDetailPage
        tenant="acme"
        providerId="mgw_ext"
        tab="accounts"
        onTabChange={vi.fn()}
      />,
    );

    expect(await screen.findByTestId("model-sync-card")).toBeVisible();
    expect(screen.getByTestId("catalog-table")).toBeVisible();
    expect(screen.queryByTestId("accounts-table")).toBeNull();
  });

  it("lazy-loads ProviderEditorSheet only when Edit is clicked", async () => {
    const user = userEvent.setup();
    renderWithQueryClient(
      <ProviderDetailPage tenant="acme" providerId="mgw_1" onTabChange={vi.fn()} />,
    );
    expect(await screen.findByText("Primary OpenAI")).toBeVisible();
    expect(screen.queryByTestId("lazy-detail-editor")).toBeNull();

    await user.click(screen.getByRole("button", { name: "编辑" }));
    expect(await screen.findByTestId("lazy-detail-editor")).toBeVisible();
  });
});
