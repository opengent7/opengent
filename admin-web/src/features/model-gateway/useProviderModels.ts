import { useQuery } from "@tanstack/react-query";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  allCatalogEntriesQuery,
  BACKEND_MODEL_RE,
  type CatalogEntry,
  type DetectProtocolsResponse,
  type GatewayPreset,
  type GatewayProvider,
  MODEL_SLUG_RE,
  type Protocol,
  type UpstreamModel,
} from "~/features/model-gateway/api";
import {
  type FamilyGroup,
  groupByModelFamily,
  latestPerFamily,
  type ModelFamily,
} from "~/features/model-gateway/modelFamilies";
import {
  configuredProtocolsForUrls,
  type DraftUrls,
  effectiveConfiguredProtocols,
  officialProbeFallback,
  protocolUrlFromDraft,
} from "~/features/model-gateway/providerDraft";

export type ProviderDraftModel = {
  id: string;
  modelSlug?: string;
  displayName?: string;
  contextTokens?: number;
  price?: CatalogEntry["price"];
  protocols: Protocol[];
  selected: boolean;
  existingEntry?: CatalogEntry;
};

export type ManualDraftModel = {
  id: string;
  modelSlug?: string;
  displayName?: string;
  contextTokens?: number;
  price?: CatalogEntry["price"];
  protocols: Protocol[];
};

export type DiscoveredDraftModel = UpstreamModel & {
  discoveredProtocol: Protocol;
  discoveredBaseUrl: string;
  discoveredModelsUrl: string;
};

type UseProviderModelsOptions = {
  tenant: string;
  initial: GatewayProvider | null;
  editing: boolean;
  duplicateModels?: ManualDraftModel[];
  initialFetchModels: boolean;
  defaultAutoPublishRoutes: boolean;
  autoGroupsEnabled?: boolean;
  baseApi: Protocol;
  currentDraftUrls: () => DraftUrls;
  officialUpstreamForDefaults?: GatewayPreset["upstream_provider"];
};

function sameProtocols(a: readonly string[], b: readonly string[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  if (a.length === 1) return a[0] === b[0];
  if (a.length === 2) {
    return (a[0] === b[0] && a[1] === b[1]) || (a[0] === b[1] && a[1] === b[0]);
  }
  const sortedB = [...b].sort();
  return [...a].sort().every((p, i) => p === sortedB[i]);
}

type PresetDraftModel = {
  id: string;
  protocols: Protocol[];
  defaultSelected: boolean;
};

type BaseDraftModel = {
  id: string;
  idLower: string;
  modelSlug?: string;
  displayName?: string;
  displayNameLower: string;
  contextTokens?: number;
  price?: CatalogEntry["price"];
  defaultProtocols: Protocol[];
  defaultSelected: boolean;
  existingEntry?: CatalogEntry;
};

type IndexedFamilyGroup = {
  family: ModelFamily;
  indices: number[];
};

type BaseModelCatalog = {
  baseModels: BaseDraftModel[];
  baseFamilyGroups: IndexedFamilyGroup[];
};

function buildBaseModelCatalog(
  catalog: readonly CatalogEntry[] | undefined,
  presetModels: readonly PresetDraftModel[],
  discoveredModels: readonly DiscoveredDraftModel[],
  manualModels: readonly ManualDraftModel[],
): BaseModelCatalog {
  const byId = new Map<string, BaseDraftModel>();
  for (const entry of catalog ?? []) {
    const displayName = entry.display_name || undefined;
    const entrySlug =
      entry.model_slug && entry.model_slug !== entry.backend_model ? entry.model_slug : undefined;
    byId.set(entry.backend_model, {
      id: entry.backend_model,
      idLower: entry.backend_model.toLowerCase(),
      modelSlug: entrySlug,
      displayName,
      displayNameLower: displayName ? displayName.toLowerCase() : "",
      contextTokens: entry.context_tokens ?? undefined,
      defaultProtocols: entry.protocols as Protocol[],
      defaultSelected: entry.enabled,
      existingEntry: entry,
    });
  }
  for (const m of presetModels) {
    if (!byId.has(m.id)) {
      byId.set(m.id, {
        id: m.id,
        idLower: m.id.toLowerCase(),
        displayNameLower: "",
        defaultProtocols: m.protocols,
        defaultSelected: m.defaultSelected,
      });
    }
  }
  for (const m of discoveredModels) {
    const existing = byId.get(m.id);
    if (existing) {
      if (!existing.contextTokens && m.context_tokens) existing.contextTokens = m.context_tokens;
      if (!existing.displayName && m.display_name) {
        existing.displayName = m.display_name;
        existing.displayNameLower = m.display_name.toLowerCase();
      }
    } else {
      const displayName = m.display_name || undefined;
      byId.set(m.id, {
        id: m.id,
        idLower: m.id.toLowerCase(),
        displayName,
        displayNameLower: displayName ? displayName.toLowerCase() : "",
        contextTokens: m.context_tokens ?? undefined,
        defaultProtocols: [m.discoveredProtocol],
        defaultSelected: false,
      });
    }
  }
  for (const m of manualModels) {
    const existing = byId.get(m.id);
    if (existing) {
      existing.defaultSelected = true;
    } else {
      byId.set(m.id, {
        id: m.id,
        idLower: m.id.toLowerCase(),
        modelSlug: m.modelSlug,
        displayName: m.displayName,
        displayNameLower: m.displayName ? m.displayName.toLowerCase() : "",
        contextTokens: m.contextTokens,
        price: m.price,
        defaultProtocols: m.protocols,
        defaultSelected: true,
      });
    }
  }
  const baseModels = [...byId.values()];
  const indexed = baseModels.map((model, index) => ({ id: model.id, index }));
  const baseFamilyGroups: IndexedFamilyGroup[] = groupByModelFamily(indexed, (x) => x.id).map(
    (g) => ({
      family: g.family,
      indices: g.items.map((x) => x.index),
    }),
  );
  return { baseModels, baseFamilyGroups };
}

function applyModelOverrides(
  baseModels: readonly BaseDraftModel[],
  selectedOverrides: Readonly<Record<string, boolean>>,
  protocolOverrides: Readonly<Record<string, Protocol[]>>,
  slugOverrides: Readonly<Record<string, string>>,
): { mergedModels: ProviderDraftModel[]; selectedModels: ProviderDraftModel[] } {
  const mergedModels: ProviderDraftModel[] = [];
  const selectedModels: ProviderDraftModel[] = [];
  for (const b of baseModels) {
    const selected = selectedOverrides[b.id] ?? b.defaultSelected;
    const rawSlug = slugOverrides[b.id] !== undefined ? slugOverrides[b.id]! : (b.modelSlug ?? "");
    const model: ProviderDraftModel = {
      id: b.id,
      modelSlug: rawSlug !== "" ? rawSlug : undefined,
      displayName: b.displayName,
      contextTokens: b.contextTokens,
      price: b.price,
      protocols: protocolOverrides[b.id] ?? b.defaultProtocols,
      selected,
      existingEntry: b.existingEntry,
    };
    mergedModels.push(model);
    if (selected) selectedModels.push(model);
  }
  return { mergedModels, selectedModels };
}

function filterSearchModels(
  baseModels: readonly BaseDraftModel[],
  mergedModels: readonly ProviderDraftModel[],
  rawFilter: string,
): ProviderDraftModel[] {
  const query = rawFilter.trim().toLowerCase();
  if (!query) return mergedModels as ProviderDraftModel[];
  const out: ProviderDraftModel[] = [];
  for (let i = 0; i < baseModels.length; i++) {
    const b = baseModels[i]!;
    if (b.idLower.includes(query) || b.displayNameLower.includes(query)) {
      out.push(mergedModels[i]!);
    }
  }
  return out;
}

function projectFamilyGroups(
  baseModels: readonly BaseDraftModel[],
  baseFamilyGroups: readonly IndexedFamilyGroup[],
  mergedModels: readonly ProviderDraftModel[],
  rawFilter: string,
  modelTab: "all" | "selected",
): FamilyGroup<ProviderDraftModel>[] {
  const query = rawFilter.trim().toLowerCase();
  const selectedOnly = modelTab === "selected";
  const out: FamilyGroup<ProviderDraftModel>[] = [];
  for (const group of baseFamilyGroups) {
    const items: ProviderDraftModel[] = [];
    for (const idx of group.indices) {
      const m = mergedModels[idx]!;
      if (selectedOnly && !m.selected) continue;
      if (query) {
        const b = baseModels[idx]!;
        if (!b.idLower.includes(query) && !b.displayNameLower.includes(query)) continue;
      }
      items.push(m);
    }
    if (items.length > 0) {
      out.push({ family: group.family, items });
    }
  }
  return out;
}

function useBaseModelCatalog(
  catalog: readonly CatalogEntry[] | undefined,
  presetModels: readonly PresetDraftModel[],
  discoveredModels: readonly DiscoveredDraftModel[],
  manualModels: readonly ManualDraftModel[],
): BaseModelCatalog {
  "use memo";
  return buildBaseModelCatalog(catalog, presetModels, discoveredModels, manualModels);
}

function useMergedModels(
  baseModels: readonly BaseDraftModel[],
  selectedOverrides: Readonly<Record<string, boolean>>,
  protocolOverrides: Readonly<Record<string, Protocol[]>>,
  slugOverrides: Readonly<Record<string, string>>,
) {
  "use memo";
  return applyModelOverrides(baseModels, selectedOverrides, protocolOverrides, slugOverrides);
}

function computeInvalidAliases(selectedModels: readonly ProviderDraftModel[]): {
  invalidAliasById: Record<string, boolean>;
  hasInvalidAlias: boolean;
} {
  const invalidAliasById: Record<string, boolean> = {};
  let hasInvalidAlias = false;
  for (const m of selectedModels) {
    const alias = m.modelSlug?.trim() ?? "";
    if (alias !== "" && !MODEL_SLUG_RE.test(alias)) {
      invalidAliasById[m.id] = true;
      hasInvalidAlias = true;
    }
  }
  return { invalidAliasById, hasInvalidAlias };
}

function useInvalidAliases(selectedModels: readonly ProviderDraftModel[]) {
  "use memo";
  return computeInvalidAliases(selectedModels);
}

function useModelsChanged(
  mergedModels: readonly ProviderDraftModel[],
  catalog: readonly CatalogEntry[] | undefined,
  duplicateModels: readonly ManualDraftModel[],
): boolean {
  "use memo";
  return modelsDiffer(mergedModels, catalog ?? [], duplicateModels);
}

function useFilteredModelFamilies(
  baseModels: readonly BaseDraftModel[],
  baseFamilyGroups: readonly IndexedFamilyGroup[],
  mergedModels: readonly ProviderDraftModel[],
  deferredFilter: string,
  modelTab: "all" | "selected",
): FamilyGroup<ProviderDraftModel>[] {
  "use memo";
  return projectFamilyGroups(baseModels, baseFamilyGroups, mergedModels, deferredFilter, modelTab);
}

function modelsDiffer(
  merged: readonly ProviderDraftModel[],
  catalog: readonly CatalogEntry[],
  duplicateModels: readonly ManualDraftModel[],
): boolean {
  const base = new Map<
    string,
    { selected: boolean; protocols: readonly string[]; modelSlug: string }
  >();
  for (const entry of catalog) {
    base.set(entry.backend_model, {
      selected: entry.enabled,
      protocols: entry.protocols,
      modelSlug: entry.model_slug,
    });
  }
  for (const m of duplicateModels) {
    if (!base.has(m.id)) {
      base.set(m.id, {
        selected: true,
        protocols: m.protocols,
        modelSlug: m.modelSlug?.trim() || m.id,
      });
    }
  }
  const seen = new Set<string>();
  for (const m of merged) {
    seen.add(m.id);
    const b = base.get(m.id);
    const effectiveSlug = m.modelSlug?.trim() || m.id;
    if (!b) {
      if (m.selected) return true;
      continue;
    }
    if (
      b.selected !== m.selected ||
      !sameProtocols(b.protocols, m.protocols) ||
      b.modelSlug !== effectiveSlug
    ) {
      return true;
    }
  }
  for (const id of base.keys()) {
    if (!seen.has(id)) return true;
  }
  return false;
}

export function useProviderModels({
  tenant,
  initial,
  editing,
  duplicateModels,
  initialFetchModels,
  defaultAutoPublishRoutes,
  autoGroupsEnabled = false,
  baseApi,
  currentDraftUrls,
  officialUpstreamForDefaults,
}: UseProviderModelsOptions) {
  const { t } = useTranslation("modelGateway");

  const catalogQuery = useQuery({
    ...allCatalogEntriesQuery(tenant, initial?.id ?? ""),
    enabled: editing,
  });
  const catalogReady = !editing || catalogQuery.isSuccess;

  const [presetModels, setPresetModels] = useState<
    { id: string; protocols: Protocol[]; defaultSelected: boolean }[]
  >([]);
  const [discoveredModels, setDiscoveredModels] = useState<DiscoveredDraftModel[]>([]);
  const [manualModels, setManualModels] = useState<ManualDraftModel[]>(() => duplicateModels ?? []);
  const [selectedOverrides, setSelectedOverrides] = useState<Record<string, boolean>>({});
  const [protocolOverrides, setProtocolOverrides] = useState<Record<string, Protocol[]>>({});
  const [slugOverrides, setSlugOverrides] = useState<Record<string, string>>({});
  const [modelTab, setModelTab] = useState<"all" | "selected">("all");
  const [modelFilter, setModelFilter] = useState("");
  const [manualModelInput, setManualModelInput] = useState("");
  const [manualModelError, setManualModelError] = useState<string | null>(null);
  const [expandedFamilies, setExpandedFamilies] = useState<Record<string, boolean>>({});
  const [editingCatalogEntry, setEditingCatalogEntry] = useState<CatalogEntry | null>(null);
  const [fetchModels, setFetchModels] = useState(initialFetchModels);
  const [fetchError, setFetchError] = useState<unknown>(null);
  const [autoPublishOverride, setAutoPublishOverride] = useState<boolean | null>(null);
  const effectiveDefaultAutoPublish = defaultAutoPublishRoutes && !autoGroupsEnabled;
  const autoPublishRoutes = autoPublishOverride ?? effectiveDefaultAutoPublish;
  const [baseline] = useState(() => ({
    fetchModels: initialFetchModels,
    duplicateModels: duplicateModels ?? [],
  }));

  const pruneAndClampForProtocols = (
    staleIds: Set<string>,
    configuredProtos: Protocol[],
    catalogIds: Set<string>,
  ) => {
    if (staleIds.size > 0) {
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const id of staleIds) {
          delete next[id];
        }
        return next;
      });
      setSlugOverrides((prev) => {
        const next = { ...prev };
        for (const id of staleIds) {
          delete next[id];
        }
        return next;
      });
    }
    if (staleIds.size > 0 || configuredProtos.length > 0) {
      setProtocolOverrides((prev) => {
        let changed = false;
        const next: Record<string, Protocol[]> = {};
        for (const [id, protos] of Object.entries(prev)) {
          if (staleIds.has(id)) {
            changed = true;
            continue;
          }
          if (configuredProtos.length > 0 && !catalogIds.has(id)) {
            const filtered = protos.filter((p) => configuredProtos.includes(p));
            if (filtered.length !== protos.length) {
              changed = true;
              if (filtered.length > 0) next[id] = filtered;
              continue;
            }
          }
          next[id] = protos;
        }
        return changed ? next : prev;
      });
    }
    if (configuredProtos.length > 0 && manualModels.length > 0) {
      setManualModels((prev) => {
        let changed = false;
        const next = prev.map((m) => {
          const filtered = m.protocols.filter((p) => configuredProtos.includes(p));
          const updated = filtered.length > 0 ? filtered : [configuredProtos[0]!];
          if (
            updated.length !== m.protocols.length ||
            updated.some((p, i) => p !== m.protocols[i])
          ) {
            changed = true;
            return { ...m, protocols: updated };
          }
          return m;
        });
        return changed ? next : prev;
      });
    }
  };

  const reconcileForUrls = (nextUrls: DraftUrls, opts?: { clearPresets?: boolean }) => {
    const clearPresets = Boolean(opts?.clearPresets) && presetModels.length > 0;
    const configured = configuredProtocolsForUrls(nextUrls);
    const hasDiscovered = discoveredModels.length > 0;
    const needsManualClamp =
      configured.length > 0 &&
      manualModels.some((m) => {
        const filtered = m.protocols.filter((p) => configured.includes(p));
        const updated = filtered.length > 0 ? filtered : [configured[0]!];
        return (
          updated.length !== m.protocols.length || updated.some((p, i) => p !== m.protocols[i])
        );
      });
    const needsOverrideClamp =
      configured.length > 0 &&
      Object.values(protocolOverrides).some((protos) =>
        protos.some((p) => !configured.includes(p)),
      );
    if (!clearPresets && !hasDiscovered && !needsManualClamp && !needsOverrideClamp) {
      return;
    }

    const clearedPresetIds = clearPresets
      ? new Set(presetModels.map((m) => m.id))
      : new Set<string>();
    const survivingPresetIds = clearPresets
      ? new Set<string>()
      : new Set(presetModels.map((m) => m.id));
    if (clearPresets) {
      setPresetModels([]);
    }
    const keptDiscovered: DiscoveredDraftModel[] = [];
    const removedDiscoveredIds = new Set<string>();
    for (const m of discoveredModels) {
      const hasExplicitProtoUrl = Boolean(
        nextUrls.chat.trim() ||
        nextUrls.responses.trim() ||
        nextUrls.anthropic.trim() ||
        nextUrls.gemini.trim(),
      );
      const curProtoUrl =
        protocolUrlFromDraft(nextUrls, m.discoveredProtocol) ||
        (!hasExplicitProtoUrl
          ? (officialProbeFallback(officialUpstreamForDefaults, m.discoveredProtocol)?.baseUrl ??
            "")
          : "");
      const endpointIntact =
        curProtoUrl !== "" &&
        curProtoUrl.replace(/\/+$/, "") === m.discoveredBaseUrl.replace(/\/+$/, "") &&
        nextUrls.models.trim() === m.discoveredModelsUrl;
      if (endpointIntact) {
        keptDiscovered.push(m);
      } else {
        removedDiscoveredIds.add(m.id);
      }
    }
    const keptDiscoveredIds = new Set(keptDiscovered.map((m) => m.id));
    if (removedDiscoveredIds.size > 0) {
      setDiscoveredModels(keptDiscovered);
    }
    const needsCatalogIds = clearPresets || removedDiscoveredIds.size > 0 || needsOverrideClamp;
    const catalogIds = needsCatalogIds
      ? new Set((catalogQuery.data ?? []).map((e) => e.backend_model))
      : new Set<string>();
    const staleIds = new Set<string>();
    if (removedDiscoveredIds.size > 0 || clearedPresetIds.size > 0) {
      const manualIds = new Set(manualModels.map((m) => m.id));
      for (const id of [...removedDiscoveredIds, ...clearedPresetIds]) {
        if (
          !catalogIds.has(id) &&
          !manualIds.has(id) &&
          !keptDiscoveredIds.has(id) &&
          !survivingPresetIds.has(id)
        ) {
          staleIds.add(id);
        }
      }
    }
    if (staleIds.size > 0 || needsManualClamp || needsOverrideClamp) {
      pruneAndClampForProtocols(staleIds, configured, catalogIds);
    }
  };

  const applyPresetSelection = (
    recModels: string[],
    defaultProtos: Protocol[],
    configuredProtos: Protocol[],
    canFetch: boolean,
  ) => {
    const manualIds = new Set(manualModels.map((m) => m.id));
    const catalogIds = new Set((catalogQuery.data ?? []).map((e) => e.backend_model));
    const staleIds = new Set<string>();
    for (const id of [...presetModels.map((m) => m.id), ...discoveredModels.map((m) => m.id)]) {
      if (!manualIds.has(id) && !catalogIds.has(id)) {
        staleIds.add(id);
      }
    }
    pruneAndClampForProtocols(staleIds, configuredProtos, catalogIds);
    setFetchModels(canFetch);
    setFetchError(null);
    setDiscoveredModels([]);
    setPresetModels(
      recModels.map((id) => ({
        id,
        protocols: defaultProtos,
        defaultSelected: !canFetch,
      })),
    );
  };

  const applyDetectedProtocols = (probeResult: DetectProtocolsResponse, probeModel: string) => {
    if (probeResult.model_matrix && probeResult.model_matrix.length > 0) {
      setProtocolOverrides((prev) => {
        const next = { ...prev };
        for (const row of probeResult.model_matrix!) {
          const okProtos = row.results.filter((r) => r.ok).map((r) => r.protocol as Protocol);
          if (okProtos.length > 0) next[row.model] = okProtos;
        }
        return next;
      });
      return;
    }
    const byModel = new Map<string, Protocol[]>();
    for (const r of probeResult.results) {
      if (!r.ok) continue;
      const m = r.model?.trim() || probeModel.trim();
      if (!m) continue;
      const list = byModel.get(m) ?? [];
      const proto = r.protocol as Protocol;
      if (!list.includes(proto)) list.push(proto);
      byModel.set(m, list);
    }
    if (byModel.size > 0) {
      setProtocolOverrides((prev) => {
        const next = { ...prev };
        for (const [m, protos] of byModel.entries()) {
          next[m] = protos;
        }
        return next;
      });
    }
  };

  const baseCatalog = useBaseModelCatalog(
    catalogQuery.data,
    presetModels,
    discoveredModels,
    manualModels,
  );
  const { mergedModels, selectedModels } = useMergedModels(
    baseCatalog.baseModels,
    selectedOverrides,
    protocolOverrides,
    slugOverrides,
  );
  const { invalidAliasById, hasInvalidAlias } = useInvalidAliases(selectedModels);
  const modelsChanged = useModelsChanged(mergedModels, catalogQuery.data, baseline.duplicateModels);
  const isDirty =
    fetchModels !== baseline.fetchModels ||
    autoPublishRoutes !== effectiveDefaultAutoPublish ||
    modelsChanged;

  const deferredModelFilter = useDeferredValue(modelFilter);
  const familyGroups = useFilteredModelFamilies(
    baseCatalog.baseModels,
    baseCatalog.baseFamilyGroups,
    mergedModels,
    deferredModelFilter,
    modelTab,
  );

  const onAddManualModel = () => {
    const id = manualModelInput.trim();
    if (!id) return;
    if (!BACKEND_MODEL_RE.test(id)) {
      setManualModelError(t("validation.backendModel"));
      return;
    }
    setManualModelError(null);
    const configured = effectiveConfiguredProtocols(
      currentDraftUrls(),
      officialUpstreamForDefaults,
    );
    const defaultProto =
      configured.length > 0 && !configured.includes(baseApi) ? configured[0]! : baseApi;
    setManualModels((prev) =>
      prev.some((m) => m.id === id) ? prev : [...prev, { id, protocols: [defaultProto] }],
    );
    setSelectedOverrides((prev) => ({ ...prev, [id]: true }));
    setManualModelInput("");
  };

  return {
    isDirty,
    catalogReady,
    catalogError: catalogQuery.isError ? catalogQuery.error : null,
    catalogFetching: catalogQuery.isFetching,
    onRetryCatalog: () => void catalogQuery.refetch(),
    presetModels,
    discoveredModels,
    setDiscoveredModels,
    discoveredCount: discoveredModels.length,
    mergedModels,
    selectedModels,
    selectedCount: selectedModels.length,
    familyGroups,
    modelTab,
    onModelTabChange: (nextTab: "all" | "selected") => {
      setModelTab(nextTab);
      setExpandedFamilies((prev) => (Object.keys(prev).length === 0 ? prev : {}));
    },
    modelFilter,
    onModelFilterChange: (nextFilter: string) => {
      setModelFilter(nextFilter);
      setExpandedFamilies((prev) => (Object.keys(prev).length === 0 ? prev : {}));
    },
    expandedFamilies,
    onToggleFamilyExpanded: (family: string, expanded: boolean) =>
      setExpandedFamilies((prev) => ({ ...prev, [family]: expanded })),
    protocolOverrides,
    setProtocolOverrides,
    setSelectedOverrides,
    invalidAliasById,
    hasInvalidAlias,
    onModelSlugChange: (id: string, alias: string) =>
      setSlugOverrides((prev) => ({ ...prev, [id]: alias })),
    onToggleModelSelected: (id: string, nextSelected: boolean) =>
      setSelectedOverrides((prev) => ({ ...prev, [id]: nextSelected })),
    onSelectLatestPerFamily: () => {
      const scoped = filterSearchModels(baseCatalog.baseModels, mergedModels, modelFilter);
      const picked = new Set(latestPerFamily(scoped, (m) => m.id).map((m) => m.id));
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const m of scoped) {
          next[m.id] = picked.has(m.id);
        }
        return next;
      });
      if (picked.size > 0) {
        setModelTab("selected");
      }
    },
    onSelectAllFiltered: () => {
      const scoped = filterSearchModels(baseCatalog.baseModels, mergedModels, modelFilter);
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const m of scoped) next[m.id] = true;
        return next;
      });
    },
    onSelectNoneFiltered: () => {
      const scoped = filterSearchModels(baseCatalog.baseModels, mergedModels, modelFilter);
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const m of scoped) next[m.id] = false;
        return next;
      });
    },
    editingCatalogEntry,
    onEditCatalogEntry: setEditingCatalogEntry,
    manualModelInput,
    manualModelError,
    onManualModelInputChange: (val: string) => {
      setManualModelInput(val);
      if (manualModelError) setManualModelError(null);
    },
    onAddManualModel,
    fetchModels,
    onFetchModelsToggle: setFetchModels,
    fetchError,
    setFetchError,
    onClearDiscovered: () => setDiscoveredModels([]),
    autoPublishRoutes,
    explicitlyEnabledAutoPublish: !effectiveDefaultAutoPublish && autoPublishRoutes,
    onAutoPublishRoutesChange: (next: boolean) => setAutoPublishOverride(next),
    reconcileForUrls,
    applyPresetSelection,
    applyDetectedProtocols,
  };
}

export type ProviderModelsController = ReturnType<typeof useProviderModels>;
