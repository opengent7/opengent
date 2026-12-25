import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vite-plus/test";

import type { Protocol } from "~/features/model-gateway/api";
import { ProviderModelsSection } from "~/features/model-gateway/components/ProviderModelsSection";
import type {
  ProviderDraftModel,
  ProviderModelsController,
} from "~/features/model-gateway/useProviderModels";

function makeModelsController(items: ProviderDraftModel[]): ProviderModelsController {
  return {
    isDirty: false,
    catalogReady: true,
    catalogError: null,
    catalogFetching: false,
    onRetryCatalog: vi.fn(),
    presetModels: [],
    discoveredModels: [],
    setDiscoveredModels: vi.fn(),
    discoveredCount: 0,
    mergedModels: items,
    selectedModels: items.filter((m) => m.selected),
    selectedCount: items.filter((m) => m.selected).length,
    familyGroups: [{ family: "Gemini", items }],
    modelTab: "all",
    onModelTabChange: vi.fn(),
    modelFilter: "",
    onModelFilterChange: vi.fn(),
    expandedFamilies: {},
    onToggleFamilyExpanded: vi.fn(),
    protocolOverrides: {},
    setProtocolOverrides: vi.fn(),
    setSelectedOverrides: vi.fn(),
    onToggleModelSelected: vi.fn(),
    onSelectLatestPerFamily: vi.fn(),
    onSelectAllFiltered: vi.fn(),
    onSelectNoneFiltered: vi.fn(),
    editingCatalogEntry: null,
    onEditCatalogEntry: vi.fn(),
    manualModelInput: "",
    manualModelError: null,
    onManualModelInputChange: vi.fn(),
    onAddManualModel: vi.fn(),
    fetchModels: true,
    onFetchModelsToggle: vi.fn(),
    fetchError: null,
    setFetchError: vi.fn(),
    onClearDiscovered: vi.fn(),
    autoPublishRoutes: false,
    onAutoPublishRoutesChange: vi.fn(),
    reconcileForUrls: vi.fn(),
    applyPresetSelection: vi.fn(),
    applyDetectedProtocols: vi.fn(),
  };
}

function renderSection(baseApi: Protocol, items: ProviderDraftModel[]) {
  render(
    <ProviderModelsSection
      editing={false}
      baseApi={baseApi}
      models={makeModelsController(items)}
      fetchModelsPending={false}
      onFetchModelsClick={vi.fn()}
      autoGroupsEnabled={false}
    />,
  );
}

describe("ProviderModelsSection protocol short tags", () => {
  it("renders G for gemini instead of mislabeling it as Anthropic (A)", () => {
    renderSection("chat", [
      { id: "gemini-2.5-pro", protocols: ["gemini", "chat"], selected: true },
      { id: "gemini-2.5-flash", protocols: ["gemini"], selected: false },
      { id: "claude-sonnet-4-5", protocols: ["anthropic", "responses"], selected: false },
    ]);

    expect(screen.getByRole("button", { name: /gemini-2\.5-pro/ })).toHaveTextContent("G/C");
    expect(screen.getByRole("button", { name: /gemini-2\.5-pro/ })).not.toHaveTextContent("A/C");
    expect(screen.getByRole("button", { name: /gemini-2\.5-flash/ })).toHaveTextContent("G");
    expect(screen.getByRole("button", { name: /gemini-2\.5-flash/ })).not.toHaveTextContent("A");
    expect(screen.getByRole("button", { name: /claude-sonnet-4-5/ })).toHaveTextContent("A/R");
  });
});
