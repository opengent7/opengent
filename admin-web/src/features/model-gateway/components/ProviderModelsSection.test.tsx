import { useState } from "react";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { fillInput } from "~/test/render";

afterEach(() => vi.restoreAllMocks());

import type { Protocol } from "~/features/model-gateway/api";
import { ProviderModelsSection } from "~/features/model-gateway/components/ProviderModelsSection";
import type {
  ProviderDraftModel,
  ProviderModelsController,
} from "~/features/model-gateway/useProviderModels";

function makeModelsController(
  items: ProviderDraftModel[],
  overrides: Partial<ProviderModelsController> = {},
): ProviderModelsController {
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
    invalidAliasById: {},
    hasInvalidAlias: false,
    onModelSlugChange: vi.fn(),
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
    explicitlyEnabledAutoPublish: false,
    onAutoPublishRoutesChange: vi.fn(),
    reconcileForUrls: vi.fn(),
    applyPresetSelection: vi.fn(),
    applyDetectedProtocols: vi.fn(),
    ...overrides,
  };
}

function renderSection(
  baseApi: Protocol,
  items: ProviderDraftModel[],
  overrides: Partial<ProviderModelsController> = {},
  editing = false,
) {
  const controller = makeModelsController(items, overrides);
  const view = render(
    <ProviderModelsSection
      editing={editing}
      baseApi={baseApi}
      models={controller}
      fetchModelsPending={false}
      onFetchModelsClick={vi.fn()}
    />,
  );
  return { ...view, controller };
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

describe("ProviderModelsSection progressive family batching", () => {
  const makeItems = (count: number): ProviderDraftModel[] =>
    Array.from({ length: count }, (_, i) => ({
      id: `gemini-model-${String(i).padStart(4, "0")}`,
      protocols: ["gemini"],
      selected: false,
    }));

  it("renders all 12 items at preview limit without show-more controls", () => {
    renderSection("gemini", makeItems(12));
    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(12);
    expect(screen.queryByRole("button", { name: /显示|收起/ })).toBeNull();
  });

  it("expands a 30-model family in one step and collapses cleanly", async () => {
    const user = userEvent.setup();
    renderSection("gemini", makeItems(30));

    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(12);
    await user.click(screen.getByRole("button", { name: "显示其余 18 个" }));
    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(30);
    expect(screen.queryByRole("button", { name: /显示/ })).toBeNull();

    await user.click(screen.getByRole("button", { name: "收起" }));
    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(12);
  });

  it("batches 2,000 models in increments of 48, preserves pill toggles, and resets on filter change", async () => {
    const user = userEvent.setup();
    const items = makeItems(2000);
    const onToggleModelSelected = vi.fn();
    const { rerender } = renderSection("gemini", items, { onToggleModelSelected });

    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(12);
    expect(screen.getByRole("button", { name: "再显示 48 个（剩余 1988 个）" })).toBeVisible();

    await user.click(screen.getByRole("button", { name: "再显示 48 个（剩余 1988 个）" }));
    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(60);
    expect(screen.getByRole("button", { name: "再显示 48 个（剩余 1940 个）" })).toBeVisible();
    expect(screen.getByRole("button", { name: "收起" })).toBeVisible();

    await user.click(screen.getByRole("button", { name: "再显示 48 个（剩余 1940 个）" }));
    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(108);

    await user.click(screen.getByRole("button", { name: "gemini-model-0059" }));
    expect(onToggleModelSelected).toHaveBeenCalledWith("gemini-model-0059", true);

    rerender(
      <ProviderModelsSection
        editing={false}
        baseApi="gemini"
        models={makeModelsController(items, { modelFilter: "gemini", onToggleModelSelected })}
        fetchModelsPending={false}
        onFetchModelsClick={vi.fn()}
      />,
    );
    expect(screen.getAllByRole("button", { name: /gemini-model-/ })).toHaveLength(12);
  });

  it("shows the auto-publish route groups checkbox on both create and edit", async () => {
    const user = userEvent.setup();
    const onAutoPublishRoutesChange = vi.fn();
    renderSection(
      "chat",
      [{ id: "qwen4-35b-a3b", protocols: ["chat"], selected: true }],
      { autoPublishRoutes: true, onAutoPublishRoutesChange },
      true,
    );

    const checkbox = screen.getByRole("checkbox", {
      name: "为所选模型创建或更新同名路由组，并在保存后立即发布",
    });
    expect(checkbox).toBeChecked();
    await user.click(checkbox);
    expect(onAutoPublishRoutesChange).toHaveBeenCalledWith(false);
  });

  it("adds, displays, edits, and removes model aliases inline", async () => {
    const user = userEvent.setup();
    const onModelSlugChange = vi.fn();
    const { rerender } = renderSection(
      "chat",
      [
        {
          id: "deepseek-v4-1-flash-1017",
          protocols: ["chat"],
          selected: true,
        },
      ],
      { onModelSlugChange },
      false,
    );

    await user.click(screen.getByRole("button", { name: "添加模型别名" }));
    const aliasInput = screen.getByLabelText("deepseek-v4-1-flash-1017 的模型别名");
    await fillInput(user, aliasInput, "deepseek-flash");
    expect(onModelSlugChange).toHaveBeenCalled();

    rerender(
      <ProviderModelsSection
        editing
        baseApi="chat"
        models={makeModelsController(
          [
            {
              id: "deepseek-v4-1-flash-1017",
              modelSlug: "deepseek-flash",
              protocols: ["chat"],
              selected: true,
            },
          ],
          { onModelSlugChange },
        )}
        fetchModelsPending={false}
        onFetchModelsClick={vi.fn()}
      />,
    );

    expect(
      screen.getByRole("button", { name: /deepseek-v4-1-flash-1017.*deepseek-flash/ }),
    ).toBeVisible();
    await user.click(screen.getByRole("button", { name: "移除 deepseek-v4-1-flash-1017 的别名" }));
    expect(onModelSlugChange).toHaveBeenLastCalledWith("deepseek-v4-1-flash-1017", "");
  });

  it("shows the auto-groups explanatory note and selected-model probe action when provided", async () => {
    const user = userEvent.setup();
    const onProbeSelectedModels = vi.fn();
    render(
      <ProviderModelsSection
        editing={false}
        baseApi="chat"
        models={makeModelsController([{ id: "gpt-5", protocols: ["chat"], selected: true }], {
          autoPublishRoutes: false,
        })}
        autoGroupsEnabled
        fetchModelsPending={false}
        onFetchModelsClick={vi.fn()}
        onProbeSelectedModels={onProbeSelectedModels}
      />,
    );

    expect(screen.getByTestId("auto-groups-publish-note")).toBeVisible();
    const probeBtn = screen.getByRole("button", { name: "逐个检测已选模型" });
    expect(probeBtn).toBeVisible();
    await user.click(probeBtn);
    expect(onProbeSelectedModels).toHaveBeenCalledOnce();
  });

  it("windows large alias lists (>25 rows), lazily loads options on picker open, and pins newly added rows", async () => {
    const user = userEvent.setup();
    const onModelSlugChange = vi.fn();
    const items: ProviderDraftModel[] = Array.from({ length: 120 }, (_, i) => ({
      id: `model-${String(i).padStart(3, "0")}`,
      modelSlug: i < 80 ? `alias-${String(i).padStart(3, "0")}` : undefined,
      protocols: ["chat"],
      selected: true,
    }));

    renderSection("chat", items, { onModelSlugChange }, true);

    expect(screen.getByTestId("model-aliases-scroller")).toBeVisible();
    const comboboxes = screen.getAllByRole("combobox", { name: "供应商模型" });
    expect(comboboxes.length).toBeLessThan(30);

    await user.click(comboboxes[0]!);
    expect(await screen.findByRole("option", { name: "model-080" })).toBeVisible();
    await user.click(screen.getByRole("option", { name: "model-080" }));
    expect(onModelSlugChange).toHaveBeenCalledWith("model-000", "");
    expect(onModelSlugChange).toHaveBeenCalledWith("model-080", "alias-000");

    await user.click(screen.getByRole("button", { name: "添加模型别名" }));
    expect(screen.getByLabelText("model-081 的模型别名")).toBeVisible();
  });

  it("adapts virtualized alias row stride to measured narrow-screen row height and keeps add working", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "matchMedia").mockImplementation(
      (query) =>
        ({
          matches: false,
          media: query,
          onchange: null,
          addEventListener: vi.fn(),
          removeEventListener: vi.fn(),
          addListener: vi.fn(),
          removeListener: vi.fn(),
          dispatchEvent: vi.fn(),
        }) as unknown as MediaQueryList,
    );
    const origGetRect = HTMLElement.prototype.getBoundingClientRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
      this: HTMLElement,
    ) {
      if (this.hasAttribute("data-alias-row")) {
        return {
          width: 340,
          height: 88,
          top: 0,
          left: 0,
          bottom: 88,
          right: 340,
          x: 0,
          y: 0,
          toJSON: () => {},
        };
      }
      return origGetRect.call(this);
    });

    const items: ProviderDraftModel[] = Array.from({ length: 45 }, (_, i) => ({
      id: `narrow-model-${String(i).padStart(3, "0")}`,
      modelSlug: i < 40 ? `narrow-alias-${String(i).padStart(3, "0")}` : undefined,
      protocols: ["chat"],
      selected: true,
    }));

    renderSection("chat", items, {}, true);

    const scroller = screen.getByTestId("model-aliases-scroller");
    await waitFor(() => {
      const spacers = Array.from(scroller.querySelectorAll<HTMLElement>('[aria-hidden="true"]'));
      const totalSpacerHeight = spacers.reduce(
        (sum, el) => sum + Number.parseInt(el.style.height || "0", 10),
        0,
      );
      expect(totalSpacerHeight).toBeGreaterThan(0);
      expect(totalSpacerHeight % 88).toBe(0);
    });

    await user.click(screen.getByRole("button", { name: "添加模型别名" }));
    expect(screen.getByLabelText("narrow-model-040 的模型别名")).toBeVisible();
  });

  it("keeps newly added alias rows at the bottom on first keystroke, model reassignment, and Tab navigation", async () => {
    const user = userEvent.setup();
    const initialItems: ProviderDraftModel[] = Array.from({ length: 81 }, (_, i) => ({
      id: `model-${String(i).padStart(3, "0")}`,
      modelSlug: i >= 1 && i <= 79 ? `alias-${String(i).padStart(3, "0")}` : undefined,
      protocols: ["chat"],
      selected: true,
    }));

    function StatefulHarness() {
      const [slugs, setSlugs] = useState<Record<string, string>>(() => {
        const init: Record<string, string> = {};
        for (const item of initialItems) {
          if (item.modelSlug) init[item.id] = item.modelSlug;
        }
        return init;
      });
      const items = initialItems.map((item) => ({
        ...item,
        modelSlug: slugs[item.id],
      }));
      const controller = makeModelsController(items, {
        onModelSlugChange: (id, value) => {
          setSlugs((prev) => ({ ...prev, [id]: value }));
        },
      });
      return (
        <ProviderModelsSection
          editing
          baseApi="chat"
          models={controller}
          fetchModelsPending={false}
          onFetchModelsClick={vi.fn()}
        />
      );
    }

    render(<StatefulHarness />);

    await user.click(screen.getByRole("button", { name: "添加模型别名" }));
    const scroller = screen.getByTestId("model-aliases-scroller");
    const getRenderedRowIds = () =>
      Array.from(scroller.querySelectorAll<HTMLElement>("[data-alias-row]")).map((el) =>
        el.getAttribute("data-alias-row"),
      );

    expect(getRenderedRowIds().at(-1)).toBe("model-000");

    const aliasInput = screen.getByLabelText("model-000 的模型别名");
    await user.click(aliasInput);
    await user.keyboard("a");

    expect(aliasInput).toHaveValue("a");
    expect(getRenderedRowIds().at(-1)).toBe("model-000");
    expect(getRenderedRowIds()[0]).not.toBe("model-000");

    const lastRowEl = scroller.querySelector<HTMLElement>('[data-alias-row="model-000"]')!;
    const trigger = lastRowEl.querySelector<HTMLButtonElement>('[role="combobox"]')!;
    await user.click(trigger);
    await user.click(await screen.findByRole("option", { name: "model-080" }));

    expect(getRenderedRowIds().at(-1)).toBe("model-080");
    const reassignedInput = screen.getByLabelText("model-080 的模型别名");
    expect(reassignedInput).toHaveValue("a");

    const reassignedTrigger = scroller
      .querySelector<HTMLElement>('[data-alias-row="model-080"]')!
      .querySelector<HTMLButtonElement>('[role="combobox"]')!;
    await waitFor(() => expect(document.activeElement).toBe(reassignedTrigger));
    await user.tab();
    expect(document.activeElement).toBe(reassignedInput);
  });
});
