import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import {
  allCatalogEntriesQuery,
  BACKEND_MODEL_RE,
  type CatalogEntry,
  type DetectProtocolsResponse,
  type GatewayPreset,
  type GatewayProvider,
  type Protocol,
  type UpstreamModel,
} from "~/features/model-gateway/api";
import { groupByModelFamily, latestPerFamily } from "~/features/model-gateway/modelFamilies";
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
  baseApi: Protocol;
  currentDraftUrls: () => DraftUrls;
  officialUpstreamForDefaults?: GatewayPreset["upstream_provider"];
};

function sameProtocols(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false;
  const sortedB = [...b].sort();
  return [...a].sort().every((p, i) => p === sortedB[i]);
}

/** 当前合并后的模型视图与「服务端目录 + 复制模板」基线相比是否有差异（只关心会被保存的字段）。 */
function modelsDiffer(
  merged: ProviderDraftModel[],
  catalog: CatalogEntry[],
  duplicateModels: ManualDraftModel[],
): boolean {
  const base = new Map<string, { selected: boolean; protocols: readonly string[] }>();
  for (const entry of catalog) {
    base.set(entry.backend_model, { selected: entry.enabled, protocols: entry.protocols });
  }
  for (const m of duplicateModels) {
    if (!base.has(m.id)) base.set(m.id, { selected: true, protocols: m.protocols });
  }
  const seen = new Set<string>();
  for (const m of merged) {
    seen.add(m.id);
    const b = base.get(m.id);
    if (!b) {
      if (m.selected) return true;
      continue;
    }
    if (b.selected !== m.selected || !sameProtocols(b.protocols, m.protocols)) return true;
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
  const [modelTab, setModelTab] = useState<"all" | "selected">("all");
  const [modelFilter, setModelFilter] = useState("");
  const [manualModelInput, setManualModelInput] = useState("");
  const [manualModelError, setManualModelError] = useState<string | null>(null);
  const [expandedFamilies, setExpandedFamilies] = useState<Record<string, boolean>>({});
  const [editingCatalogEntry, setEditingCatalogEntry] = useState<CatalogEntry | null>(null);
  const [fetchModels, setFetchModels] = useState(initialFetchModels);
  const [fetchError, setFetchError] = useState<unknown>(null);
  const [autoPublishRoutes, setAutoPublishRoutes] = useState(!editing && defaultAutoPublishRoutes);
  // 初始化后的快照：用于判断「模型」区是否存在未保存修改。
  const [baseline] = useState(() => ({
    fetchModels: initialFetchModels,
    autoPublishRoutes: !editing && defaultAutoPublishRoutes,
    duplicateModels: duplicateModels ?? [],
  }));

  const reconcileForUrls = (nextUrls: DraftUrls, opts?: { clearPresets?: boolean }) => {
    const configured = configuredProtocolsForUrls(nextUrls);
    const catalogIds = new Set((catalogQuery.data ?? []).map((e) => e.backend_model));
    const manualIds = new Set(manualModels.map((m) => m.id));
    const clearPresets = Boolean(opts?.clearPresets);
    const clearedPresetIds = clearPresets
      ? new Set(presetModels.map((m) => m.id))
      : new Set<string>();
    const survivingPresetIds = clearPresets
      ? new Set<string>()
      : new Set(presetModels.map((m) => m.id));
    if (clearPresets && presetModels.length > 0) {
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
    const staleIds = new Set<string>();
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
    if (staleIds.size > 0) {
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const id of staleIds) {
          delete next[id];
        }
        return next;
      });
    }
    if (staleIds.size > 0 || configured.length > 0) {
      setProtocolOverrides((prev) => {
        let changed = false;
        const next: Record<string, Protocol[]> = {};
        for (const [id, protos] of Object.entries(prev)) {
          if (staleIds.has(id)) {
            changed = true;
            continue;
          }
          if (configured.length > 0 && !catalogIds.has(id)) {
            const filtered = protos.filter((p) => configured.includes(p));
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
    if (configured.length > 0 && manualModels.length > 0) {
      setManualModels((prev) => {
        let changed = false;
        const next = prev.map((m) => {
          const filtered = m.protocols.filter((p) => configured.includes(p));
          const updated = filtered.length > 0 ? filtered : [configured[0]!];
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

  const applyPresetSelection = (
    recModels: string[],
    defaultProtos: Protocol[],
    configuredProtos: Protocol[],
    canFetch: boolean,
  ) => {
    const prevTransientIds = new Set([
      ...presetModels.map((m) => m.id),
      ...discoveredModels.map((m) => m.id),
    ]);
    const manualIds = new Set(manualModels.map((m) => m.id));
    const catalogIds = new Set((catalogQuery.data ?? []).map((e) => e.backend_model));
    if (prevTransientIds.size > 0) {
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const id of prevTransientIds) {
          if (!manualIds.has(id) && !catalogIds.has(id)) delete next[id];
        }
        return next;
      });
    }
    if (prevTransientIds.size > 0 || configuredProtos.length > 0) {
      setProtocolOverrides((prev) => {
        let changed = false;
        const next: Record<string, Protocol[]> = {};
        for (const [id, protos] of Object.entries(prev)) {
          if (prevTransientIds.has(id) && !manualIds.has(id) && !catalogIds.has(id)) {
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

  const mergedModelsMap = new Map<string, ProviderDraftModel>();
  for (const entry of catalogQuery.data ?? []) {
    mergedModelsMap.set(entry.backend_model, {
      id: entry.backend_model,
      displayName: entry.display_name || undefined,
      contextTokens: entry.context_tokens ?? undefined,
      protocols: protocolOverrides[entry.backend_model] ?? (entry.protocols as Protocol[]),
      selected: selectedOverrides[entry.backend_model] ?? entry.enabled,
      existingEntry: entry,
    });
  }
  for (const m of presetModels) {
    if (!mergedModelsMap.has(m.id)) {
      mergedModelsMap.set(m.id, {
        id: m.id,
        protocols: protocolOverrides[m.id] ?? m.protocols,
        selected: selectedOverrides[m.id] ?? m.defaultSelected,
      });
    }
  }
  for (const m of discoveredModels) {
    const existing = mergedModelsMap.get(m.id);
    if (existing) {
      if (!existing.contextTokens && m.context_tokens) existing.contextTokens = m.context_tokens;
      if (!existing.displayName && m.display_name) existing.displayName = m.display_name;
    } else {
      mergedModelsMap.set(m.id, {
        id: m.id,
        displayName: m.display_name || undefined,
        contextTokens: m.context_tokens ?? undefined,
        protocols: protocolOverrides[m.id] ?? [m.discoveredProtocol],
        selected: selectedOverrides[m.id] ?? false,
      });
    }
  }
  for (const m of manualModels) {
    const existing = mergedModelsMap.get(m.id);
    if (existing) {
      existing.selected = selectedOverrides[m.id] ?? true;
      if (protocolOverrides[m.id]) existing.protocols = protocolOverrides[m.id]!;
    } else {
      mergedModelsMap.set(m.id, {
        id: m.id,
        modelSlug: m.modelSlug,
        displayName: m.displayName,
        contextTokens: m.contextTokens,
        price: m.price,
        protocols: protocolOverrides[m.id] ?? m.protocols,
        selected: selectedOverrides[m.id] ?? true,
      });
    }
  }
  const mergedModels: ProviderDraftModel[] = [...mergedModelsMap.values()];
  const selectedModels = mergedModels.filter((m) => m.selected);
  const isDirty =
    fetchModels !== baseline.fetchModels ||
    autoPublishRoutes !== baseline.autoPublishRoutes ||
    modelsDiffer(mergedModels, catalogQuery.data ?? [], baseline.duplicateModels);

  const modelFilterQuery = modelFilter.trim().toLowerCase();
  const searchFilteredModels = modelFilterQuery
    ? mergedModels.filter(
        (m) =>
          m.id.toLowerCase().includes(modelFilterQuery) ||
          (m.displayName?.toLowerCase().includes(modelFilterQuery) ?? false),
      )
    : mergedModels;
  const filteredModels =
    modelTab === "selected" ? searchFilteredModels.filter((m) => m.selected) : searchFilteredModels;
  const familyGroups = groupByModelFamily(filteredModels, (m) => m.id);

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
    onModelTabChange: setModelTab,
    modelFilter,
    onModelFilterChange: setModelFilter,
    expandedFamilies,
    onToggleFamilyExpanded: (family: string, expanded: boolean) =>
      setExpandedFamilies((prev) => ({ ...prev, [family]: expanded })),
    protocolOverrides,
    setProtocolOverrides,
    setSelectedOverrides,
    onToggleModelSelected: (id: string, nextSelected: boolean) =>
      setSelectedOverrides((prev) => ({ ...prev, [id]: nextSelected })),
    onSelectLatestPerFamily: () => {
      const picked = new Set(latestPerFamily(searchFilteredModels, (m) => m.id).map((m) => m.id));
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const m of searchFilteredModels) {
          next[m.id] = picked.has(m.id);
        }
        return next;
      });
      if (picked.size > 0) {
        setModelTab("selected");
      }
    },
    onSelectAllFiltered: () => {
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const m of searchFilteredModels) next[m.id] = true;
        return next;
      });
    },
    onSelectNoneFiltered: () => {
      setSelectedOverrides((prev) => {
        const next = { ...prev };
        for (const m of searchFilteredModels) next[m.id] = false;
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
    onAutoPublishRoutesChange: setAutoPublishRoutes,
    reconcileForUrls,
    applyPresetSelection,
    applyDetectedProtocols,
  };
}

export type ProviderModelsController = ReturnType<typeof useProviderModels>;
