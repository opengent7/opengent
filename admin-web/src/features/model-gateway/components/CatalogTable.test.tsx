import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";

import { api } from "~/api/client";
import type { CatalogEntry } from "~/features/model-gateway/api";
import { CatalogTable } from "~/features/model-gateway/components/CatalogTable";
import { makeGatewayProvider } from "~/features/model-gateway/components/providerTestFixtures";

afterEach(() => {
  vi.restoreAllMocks();
});

const PROVIDER = makeGatewayProvider({
  id: "mgw_cat",
  name: "Catalog Provider",
  upstream_provider: "openai",
  upstream_base_url: "https://api.openai.com/v1",
  created_at: "2026-12-05T08:00:00Z",
  updated_at: "2026-12-05T08:00:00Z",
});

function makeEntry(idx: number): CatalogEntry {
  return {
    id: `mce_${idx}`,
    provider_id: "mgw_cat",
    backend_model: `upstream-model-${idx}`,
    backend_route_ref: idx === 120 ? "special-channel" : "",
    model_slug: `slug-model-${idx}`,
    display_name: `Display Model ${idx}`,
    protocols: ["chat"],
    source: "manual",
    enabled: true,
    created_at: "2026-12-05T08:00:00Z",
    updated_at: "2026-12-05T08:00:00Z",
  };
}

describe("CatalogTable", () => {
  it("debounces search before triggering allCatalogEntriesQuery and filters precomputed haystacks across slug, display name, backend model, and route ref", async () => {
    const allEntries = Array.from({ length: 200 }, (_, i) => makeEntry(i));
    const listCatalog = vi
      .spyOn(api.modelGateway, "listModelCatalogEntries")
      .mockImplementation(async (req) => {
        if (req?.query?.page_size === 200) {
          return { items: allEntries };
        }
        return { items: allEntries.slice(0, 50) };
      });
    const qc = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });

    render(
      <QueryClientProvider client={qc}>
        <CatalogTable tenant="acme" provider={PROVIDER} />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(listCatalog).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("slug-model-0")).toBeInTheDocument();

    const input = screen.getByLabelText("按模型名、上游 ID 或别名搜索…");
    fireEvent.change(input, { target: { value: "s" } });
    fireEvent.change(input, { target: { value: "sp" } });
    fireEvent.change(input, { target: { value: "SPECIAL-CHANNEL" } });

    expect(listCatalog).toHaveBeenCalledTimes(1);

    await waitFor(() => expect(listCatalog).toHaveBeenCalledTimes(2));
    expect(await screen.findByText("slug-model-120")).toBeInTheDocument();
    expect(screen.queryByText("slug-model-0")).not.toBeInTheDocument();

    fireEvent.change(input, { target: { value: "upstream-model-199" } });
    expect(await screen.findByText("slug-model-199")).toBeInTheDocument();
    expect(screen.queryByText("slug-model-120")).not.toBeInTheDocument();
    expect(listCatalog).toHaveBeenCalledTimes(2);

    fireEvent.click(screen.getByRole("button", { name: "清空" }));
    expect(await screen.findByText("slug-model-0")).toBeInTheDocument();
  });
});
