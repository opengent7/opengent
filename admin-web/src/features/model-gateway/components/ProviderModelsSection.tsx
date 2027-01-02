import {
  CheckIcon,
  ChevronRightIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  XIcon,
} from "~/components/icons";
import {
  Fragment,
  memo,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import type { CatalogEntry, DetectProtocolsResponse, Protocol } from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { type FamilyGroup, formatContextTokens } from "~/features/model-gateway/modelFamilies";
import type {
  ProviderDraftModel,
  ProviderModelsController,
} from "~/features/model-gateway/useProviderModels";
import { useRowWindow } from "~/hooks/useRowWindow";
import { cn } from "~/lib/utils";

const loadProviderProbeResultsPanel = () =>
  import("~/features/model-gateway/components/ProviderProbeResultsPanel").then((m) => ({
    default: m.ProviderProbeResultsPanel,
  }));

const FAMILY_PREVIEW_LIMIT = 12;
const FAMILY_BATCH_SIZE = 48;
const ALIAS_VIRTUAL_THRESHOLD = 25;
const ALIAS_ROW_HEIGHT = 40;
const ALIAS_NARROW_ROW_HEIGHT = 84;
const ALIAS_VIEWPORT_HEIGHT = 320;
const ALIAS_WIDE_MEDIA_QUERY = "(min-width: 640px)";

function defaultAliasRowHeight(): number {
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    return window.matchMedia(ALIAS_WIDE_MEDIA_QUERY).matches
      ? ALIAS_ROW_HEIGHT
      : ALIAS_NARROW_ROW_HEIGHT;
  }
  return ALIAS_ROW_HEIGHT;
}

type AliasOption = { value: string; label: string };
type AliasRowSlot = { key: string; modelId: string };
const EMPTY_OPTIONS: AliasOption[] = [];

function protoShortTag(p: Protocol): string {
  if (p === "chat") return "C";
  if (p === "responses") return "R";
  if (p === "gemini") return "G";
  return "A";
}

function computeWindowWithPinnedIndices(
  totalCount: number,
  startIndex: number,
  endIndex: number,
  pinnedIndices: readonly number[],
): number[] {
  const indexSet = new Set<number>();
  for (let i = startIndex; i < endIndex; i += 1) {
    indexSet.add(i);
  }
  for (const idx of pinnedIndices) {
    if (idx >= 0 && idx < totalCount) {
      indexSet.add(idx);
    }
  }
  return Array.from(indexSet).sort((a, b) => a - b);
}

type FamilyListActions = {
  onToggleModelSelected: (id: string, nextSelected: boolean) => void;
  onEditCatalogEntry: (entry: CatalogEntry) => void;
  onShowMoreFamily: (family: string, expanded: boolean) => void;
  onCollapseFamily: (family: string) => void;
};

type ModelFamiliesListProps = {
  editing: boolean;
  baseApi: Protocol;
  familyGroups: readonly FamilyGroup<ProviderDraftModel>[];
  expandedFamilies: Readonly<Record<string, boolean>>;
  familyExtraCounts: Readonly<Record<string, number>>;
  protocolOverrides: Readonly<Record<string, Protocol[]>>;
  actionsRef: RefObject<FamilyListActions>;
};

const ModelFamiliesList = memo(function ModelFamiliesList({
  editing,
  baseApi,
  familyGroups,
  expandedFamilies,
  familyExtraCounts,
  protocolOverrides,
  actionsRef,
}: ModelFamiliesListProps) {
  const { t } = useTranslation("modelGateway");
  if (familyGroups.length === 0) {
    return (
      <p className="rounded-lg border border-dashed px-3 py-3 text-xs text-muted-foreground">
        {t("providerEditor.noModelsHint")}
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-3 rounded-lg border bg-muted/15 p-3">
      {familyGroups.map((group) => {
        const expanded = expandedFamilies[group.family] ?? false;
        const extraCount = familyExtraCounts[group.family] ?? (expanded ? FAMILY_BATCH_SIZE : 0);
        const visibleLimit = FAMILY_PREVIEW_LIMIT + extraCount;
        const visibleItems =
          group.items.length > visibleLimit ? group.items.slice(0, visibleLimit) : group.items;
        const hiddenCount = group.items.length - visibleItems.length;
        const nextBatchCount = Math.min(FAMILY_BATCH_SIZE, hiddenCount);
        const canCollapse = visibleItems.length > FAMILY_PREVIEW_LIMIT;
        return (
          <div key={group.family} className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">
              {group.family === "other" ? t("providerEditor.otherFamily") : group.family}
            </span>
            <div className="flex flex-wrap gap-1.5">
              {visibleItems.map((m) => {
                const ctx = formatContextTokens(m.contextTokens);
                const price = m.existingEntry?.price;
                return (
                  <div
                    key={m.id}
                    className={cn(
                      "inline-flex items-center rounded-full border text-xs transition-colors",
                      m.selected
                        ? "border-primary/60 bg-primary/10 font-medium text-foreground"
                        : "border-border bg-background/70 text-muted-foreground hover:border-foreground/30 hover:text-foreground",
                    )}
                  >
                    <button
                      type="button"
                      aria-pressed={m.selected}
                      onClick={() => actionsRef.current.onToggleModelSelected(m.id, !m.selected)}
                      className="inline-flex items-center gap-1.5 px-2.5 py-1"
                    >
                      {m.selected ? <CheckIcon className="size-3 text-primary" /> : null}
                      <span className="font-mono">{m.id}</span>
                      {m.modelSlug?.trim() && m.modelSlug.trim() !== m.id ? (
                        <>
                          <ChevronRightIcon className="size-3 text-muted-foreground" />
                          <span className="font-mono text-primary">{m.modelSlug.trim()}</span>
                        </>
                      ) : null}
                      {ctx ? (
                        <span className="rounded bg-muted px-1 text-xs font-normal text-muted-foreground tabular-nums">
                          {ctx}
                        </span>
                      ) : null}
                      {price ? (
                        <span className="rounded bg-muted px-1 text-xs font-normal text-muted-foreground tabular-nums">
                          ${price.input_per_mtok}/${price.output_per_mtok}
                        </span>
                      ) : null}
                      {m.protocols.length > 1 ||
                      protocolOverrides[m.id] ||
                      m.protocols[0] !== baseApi ? (
                        <span className="text-xs text-muted-foreground">
                          {m.protocols.map(protoShortTag).join("/")}
                        </span>
                      ) : null}
                    </button>
                    {editing && m.existingEntry ? (
                      <button
                        type="button"
                        aria-label={t("providerEditor.editModelMeta")}
                        title={t("providerEditor.editModelDetails", {
                          model: m.id,
                        })}
                        onClick={() => actionsRef.current.onEditCatalogEntry(m.existingEntry!)}
                        className="mr-1 rounded-full p-1 text-muted-foreground hover:bg-muted hover:text-foreground"
                      >
                        <PencilIcon className="size-3" />
                      </button>
                    ) : null}
                  </div>
                );
              })}
              {hiddenCount > 0 ? (
                <button
                  type="button"
                  onClick={() => actionsRef.current.onShowMoreFamily(group.family, expanded)}
                  className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground hover:border-foreground/40 hover:text-foreground"
                >
                  {hiddenCount > FAMILY_BATCH_SIZE
                    ? t("providerEditor.showMoreBatch", {
                        next: nextBatchCount,
                        remaining: hiddenCount,
                      })
                    : t("providerEditor.showMore", { count: hiddenCount })}
                </button>
              ) : null}
              {canCollapse ? (
                <button
                  type="button"
                  onClick={() => actionsRef.current.onCollapseFamily(group.family)}
                  className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground hover:border-foreground/40 hover:text-foreground"
                >
                  {t("providerEditor.showLess")}
                </button>
              ) : null}
            </div>
          </div>
        );
      })}
    </div>
  );
});

type AliasRowActions = {
  onReassign: (oldId: string, nextId: string) => void;
  onAliasChange: (modelId: string, value: string) => void;
  onRemove: (modelId: string) => void;
  onPickerOpenChange: (modelId: string, open: boolean) => void;
  onFocusRow: (modelId: string) => void;
  onBlurRow: (modelId: string) => void;
};

type AliasRowProps = {
  modelId: string;
  alias: string;
  isInvalid: boolean;
  isPickerOpen: boolean;
  unaliasedOptions: AliasOption[];
  virtualized: boolean;
  actionsRef: RefObject<AliasRowActions>;
};

const AliasRow = memo(function AliasRow({
  modelId,
  alias,
  isInvalid,
  isPickerOpen,
  unaliasedOptions,
  virtualized,
  actionsRef,
}: AliasRowProps) {
  const { t } = useTranslation("modelGateway");
  const selfOption: AliasOption = { value: modelId, label: modelId };
  const options = isPickerOpen ? [selfOption, ...unaliasedOptions] : [selfOption];
  return (
    <div
      data-alias-row={modelId}
      className={cn(
        "flex flex-col gap-2 sm:flex-row sm:items-center",
        virtualized && "py-1.5 sm:py-1",
      )}
    >
      <div className="min-w-0 sm:flex-1">
        <OptionSelect
          label={t("providerEditor.modelAliasSourceLabel")}
          value={modelId}
          options={options}
          searchable
          onOpenChange={(open) => actionsRef.current.onPickerOpenChange(modelId, open)}
          onChange={(nextId) => actionsRef.current.onReassign(modelId, nextId)}
        />
      </div>
      <ChevronRightIcon className="hidden size-3.5 shrink-0 text-muted-foreground sm:block" />
      <div className="flex min-w-0 items-center gap-2 sm:flex-1">
        <Input
          className="h-8 min-w-0 flex-1 font-mono text-xs"
          aria-label={t("providerEditor.modelAliasInputLabel", {
            model: modelId,
          })}
          aria-invalid={isInvalid}
          value={alias}
          onFocus={() => actionsRef.current.onFocusRow(modelId)}
          onBlur={() => actionsRef.current.onBlurRow(modelId)}
          onChange={(e) => actionsRef.current.onAliasChange(modelId, e.target.value)}
          placeholder={t("providerEditor.modelAliasPlaceholder")}
        />
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          aria-label={t("providerEditor.removeModelAlias", {
            model: modelId,
          })}
          onClick={() => actionsRef.current.onRemove(modelId)}
        >
          <XIcon className="size-3.5" />
        </Button>
      </div>
    </div>
  );
});

type ModelAliasesSectionActions = {
  onModelSlugChange: (id: string, alias: string) => void;
};

type ModelAliasesSectionProps = {
  selectedModels: readonly ProviderDraftModel[];
  invalidAliasById: Readonly<Record<string, boolean>>;
  hasInvalidAlias: boolean;
  actionsRef: RefObject<ModelAliasesSectionActions>;
};

const ModelAliasesSection = memo(function ModelAliasesSection({
  selectedModels,
  invalidAliasById,
  hasInvalidAlias,
  actionsRef,
}: ModelAliasesSectionProps) {
  const { t } = useTranslation("modelGateway");
  const [draftAliasIds, setDraftAliasIds] = useState<string[]>([]);
  const [rowSlots, setRowSlots] = useState<AliasRowSlot[]>([]);
  const [openPickerModelId, setOpenPickerModelId] = useState<string | null>(null);
  const [focusedModelId, setFocusedModelId] = useState<string | null>(null);
  const [pinnedAddedId, setPinnedAddedId] = useState<string | null>(null);
  const [rowHeight, setRowHeight] = useState<number>(defaultAliasRowHeight);
  const [reassignFocusRequest, setReassignFocusRequest] = useState<{
    id: string;
    seq: number;
  } | null>(null);
  const sectionRef = useRef<HTMLDivElement>(null);
  const nextSlotSeqRef = useRef(0);
  const pendingScrollIdRef = useRef<string | null>(null);
  const lastScrolledRowHeightRef = useRef<number>(rowHeight);

  const selectedById = new Map<string, ProviderDraftModel>();
  const aliasedInModelOrder: string[] = [];
  const activeSet = new Set<string>();
  for (const m of selectedModels) {
    selectedById.set(m.id, m);
    const trimmedSlug = m.modelSlug?.trim() ?? "";
    if (trimmedSlug !== "" && trimmedSlug !== m.id) {
      aliasedInModelOrder.push(m.id);
      activeSet.add(m.id);
    }
  }
  for (const id of draftAliasIds) {
    if (selectedById.has(id)) {
      activeSet.add(id);
    }
  }

  const resolvedRows: AliasRowSlot[] = [];
  const aliasRowSet = new Set<string>();
  const usedSlotKeys = new Set<string>();
  for (const slot of rowSlots) {
    if (activeSet.has(slot.modelId) && !aliasRowSet.has(slot.modelId)) {
      resolvedRows.push(slot);
      aliasRowSet.add(slot.modelId);
      usedSlotKeys.add(slot.key);
    }
  }
  const appendFallbackSlot = (id: string) => {
    if (aliasRowSet.has(id)) return;
    let key = id;
    while (usedSlotKeys.has(key)) {
      key = `row:${key}`;
    }
    resolvedRows.push({ key, modelId: id });
    aliasRowSet.add(id);
    usedSlotKeys.add(key);
  };
  for (const id of aliasedInModelOrder) {
    appendFallbackSlot(id);
  }
  for (const id of draftAliasIds) {
    if (activeSet.has(id)) {
      appendFallbackSlot(id);
    }
  }

  const unaliasedSelected: ProviderDraftModel[] = [];
  for (const m of selectedModels) {
    if (!aliasRowSet.has(m.id)) {
      unaliasedSelected.push(m);
    }
  }

  const activeOpenPickerId =
    openPickerModelId !== null && aliasRowSet.has(openPickerModelId) ? openPickerModelId : null;
  const sharedUnaliasedOptions: AliasOption[] =
    activeOpenPickerId !== null
      ? unaliasedSelected.map((item) => ({ value: item.id, label: item.id }))
      : EMPTY_OPTIONS;

  const {
    range,
    ref: scroller,
    enabled: virtualEnabled,
    scrollToRow,
  } = useRowWindow<HTMLDivElement>(
    resolvedRows.length,
    rowHeight,
    ALIAS_VIEWPORT_HEIGHT,
    ALIAS_VIRTUAL_THRESHOLD,
  );

  useLayoutEffect(() => {
    const node = scroller.current;
    if (!node || !virtualEnabled) return;
    const measure = () => {
      const sample = node.querySelector<HTMLElement>("[data-alias-row]");
      const measured = sample ? Math.round(sample.getBoundingClientRect().height) : 0;
      const nextHeight = measured > 0 ? measured : defaultAliasRowHeight();
      setRowHeight((prev) => (prev === nextHeight ? prev : nextHeight));
    };
    const frame = requestAnimationFrame(measure);
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(measure) : null;
    observer?.observe(node);
    const media =
      typeof window !== "undefined" && typeof window.matchMedia === "function"
        ? window.matchMedia(ALIAS_WIDE_MEDIA_QUERY)
        : null;
    media?.addEventListener("change", measure);
    return () => {
      cancelAnimationFrame(frame);
      observer?.disconnect();
      media?.removeEventListener("change", measure);
    };
  }, [scroller, virtualEnabled]);

  const handleAddAliasRow = () => {
    const next = unaliasedSelected[0];
    if (!next) return;
    nextSlotSeqRef.current += 1;
    pendingScrollIdRef.current = next.id;
    setPinnedAddedId(next.id);
    setRowSlots([...resolvedRows, { key: `slot:${nextSlotSeqRef.current}`, modelId: next.id }]);
    setDraftAliasIds((prev) => (prev.includes(next.id) ? prev : [...prev, next.id]));
  };

  const handleRemoveAliasRow = (id: string) => {
    actionsRef.current.onModelSlugChange(id, "");
    setRowSlots(resolvedRows.filter((slot) => slot.modelId !== id));
    setDraftAliasIds((prev) => prev.filter((item) => item !== id));
    setOpenPickerModelId((prev) => (prev === id ? null : prev));
    setFocusedModelId((prev) => (prev === id ? null : prev));
    setPinnedAddedId((prev) => (prev === id ? null : prev));
  };

  const handleReassignAliasRow = (oldId: string, nextId: string) => {
    if (oldId === nextId || !selectedById.has(nextId)) return;
    const prevValue = selectedById.get(oldId)?.modelSlug ?? "";
    actionsRef.current.onModelSlugChange(oldId, "");
    actionsRef.current.onModelSlugChange(nextId, prevValue);
    setRowSlots(
      resolvedRows
        .filter((slot) => slot.modelId !== nextId)
        .map((slot) => (slot.modelId === oldId ? { key: slot.key, modelId: nextId } : slot)),
    );
    setDraftAliasIds((prev) => [
      ...prev.filter((item) => item !== oldId && item !== nextId),
      nextId,
    ]);
    setOpenPickerModelId(null);
    nextSlotSeqRef.current += 1;
    setReassignFocusRequest({ id: nextId, seq: nextSlotSeqRef.current });
    setPinnedAddedId((prev) => (prev === oldId ? nextId : prev));
    setFocusedModelId((prev) => (prev === oldId ? nextId : prev));
  };

  const handleAliasChange = (modelId: string, value: string) => {
    setRowSlots((prev) => (prev.some((slot) => slot.modelId === modelId) ? prev : resolvedRows));
    setDraftAliasIds((prev) => (prev.includes(modelId) ? prev : [...prev, modelId]));
    actionsRef.current.onModelSlugChange(modelId, value);
  };

  const handlePickerOpenChange = (modelId: string, open: boolean) => {
    setOpenPickerModelId((prev) => (open ? modelId : prev === modelId ? null : prev));
  };

  const handleFocusRow = (modelId: string) => {
    setFocusedModelId(modelId);
    setPinnedAddedId(null);
  };

  const handleBlurRow = (modelId: string) => {
    setFocusedModelId((prev) => (prev === modelId ? null : prev));
  };

  const rowActionsRef = useRef<AliasRowActions>({
    onReassign: handleReassignAliasRow,
    onAliasChange: handleAliasChange,
    onRemove: handleRemoveAliasRow,
    onPickerOpenChange: handlePickerOpenChange,
    onFocusRow: handleFocusRow,
    onBlurRow: handleBlurRow,
  });

  useLayoutEffect(() => {
    rowActionsRef.current = {
      onReassign: handleReassignAliasRow,
      onAliasChange: handleAliasChange,
      onRemove: handleRemoveAliasRow,
      onPickerOpenChange: handlePickerOpenChange,
      onFocusRow: handleFocusRow,
      onBlurRow: handleBlurRow,
    };
  });

  useLayoutEffect(() => {
    const heightChanged = lastScrolledRowHeightRef.current !== rowHeight;
    lastScrolledRowHeightRef.current = rowHeight;
    const target = pendingScrollIdRef.current ?? (heightChanged ? pinnedAddedId : null);
    if (!target) return;
    const idx = resolvedRows.findIndex((slot) => slot.modelId === target);
    if (idx >= 0) {
      pendingScrollIdRef.current = null;
      if (virtualEnabled) {
        scrollToRow(idx);
      }
    }
  }, [pinnedAddedId, resolvedRows, rowHeight, scrollToRow, virtualEnabled]);

  useLayoutEffect(() => {
    if (!reassignFocusRequest) return;
    const focusRowTrigger = (onlyIfFocusLost: boolean) => {
      const container = sectionRef.current;
      if (!container) return;
      if (onlyIfFocusLost) {
        const active = document.activeElement;
        const focusLost =
          !active || active === document.body || active.getAttribute("role") === "dialog";
        if (!focusLost) return;
      }
      for (const row of container.querySelectorAll<HTMLElement>("[data-alias-row]")) {
        if (row.getAttribute("data-alias-row") === reassignFocusRequest.id) {
          row.querySelector<HTMLElement>('[role="combobox"]')?.focus();
          break;
        }
      }
    };
    focusRowTrigger(false);
    const frame = requestAnimationFrame(() => focusRowTrigger(true));
    return () => cancelAnimationFrame(frame);
  }, [reassignFocusRequest]);

  if (selectedModels.length === 0) return null;

  if (resolvedRows.length === 0) {
    return (
      <div className="flex flex-col gap-2">
        <div>
          <Button type="button" variant="outline" size="sm" onClick={handleAddAliasRow}>
            <PlusIcon data-icon="inline-start" />
            {t("providerEditor.addModelAlias")}
          </Button>
        </div>
      </div>
    );
  }

  const renderRow = (slot: AliasRowSlot, virtualized: boolean) => {
    const rowModel = selectedById.get(slot.modelId);
    if (!rowModel) return null;
    const isPickerOpen = activeOpenPickerId === slot.modelId;
    return (
      <AliasRow
        key={slot.key}
        modelId={slot.modelId}
        alias={rowModel.modelSlug ?? ""}
        isInvalid={Boolean(invalidAliasById[slot.modelId])}
        isPickerOpen={isPickerOpen}
        unaliasedOptions={isPickerOpen ? sharedUnaliasedOptions : EMPTY_OPTIONS}
        virtualized={virtualized}
        actionsRef={rowActionsRef}
      />
    );
  };

  let rowsContent: ReactNode;
  if (!virtualEnabled) {
    rowsContent = (
      <div className="flex flex-col gap-2">
        {resolvedRows.map((slot) => renderRow(slot, false))}
      </div>
    );
  } else {
    const pinnedIndices: number[] = [];
    for (let i = 0; i < resolvedRows.length; i += 1) {
      const id = resolvedRows[i]!.modelId;
      if (id === activeOpenPickerId || id === focusedModelId || id === pinnedAddedId) {
        pinnedIndices.push(i);
      }
    }
    const renderedIndices = computeWindowWithPinnedIndices(
      resolvedRows.length,
      range.startIndex,
      range.endIndex,
      pinnedIndices,
    );
    const lastIndex = renderedIndices[renderedIndices.length - 1] ?? -1;
    const trailingCount = Math.max(0, resolvedRows.length - 1 - lastIndex);
    rowsContent = (
      <div
        ref={scroller}
        data-testid="model-aliases-scroller"
        className="max-h-80 overflow-y-auto pr-1"
      >
        <div className="flex flex-col">
          {renderedIndices.map((idx, pos) => {
            const prevIdx = pos === 0 ? -1 : renderedIndices[pos - 1]!;
            const gapCount = idx - prevIdx - 1;
            const slot = resolvedRows[idx]!;
            return (
              <Fragment key={slot.key}>
                {gapCount > 0 ? (
                  <div aria-hidden="true" style={{ height: gapCount * rowHeight }} />
                ) : null}
                {renderRow(slot, true)}
              </Fragment>
            );
          })}
          {trailingCount > 0 ? (
            <div aria-hidden="true" style={{ height: trailingCount * rowHeight }} />
          ) : null}
        </div>
      </div>
    );
  }

  return (
    <div ref={sectionRef} className="flex flex-col gap-2">
      <div className="flex flex-col gap-2 rounded-lg border bg-muted/15 p-3">
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs font-medium text-muted-foreground">
            {t("providerEditor.modelAliasesTitle")}
          </span>
          {unaliasedSelected.length > 0 ? (
            <Button type="button" variant="outline" size="sm" onClick={handleAddAliasRow}>
              <PlusIcon data-icon="inline-start" />
              {t("providerEditor.addModelAlias")}
            </Button>
          ) : null}
        </div>
        {rowsContent}
        {hasInvalidAlias ? (
          <p role="alert" className="text-xs text-destructive">
            {t("validation.modelSlug")}
          </p>
        ) : null}
      </div>
    </div>
  );
});

type ProviderModelsSectionProps = {
  editing: boolean;
  baseApi: Protocol;
  models: ProviderModelsController;
  onFetchModelsToggle?: (next: boolean) => void;
  fetchModelsPending: boolean;
  onFetchModelsClick: (e: MouseEvent<HTMLButtonElement>) => void;
  autoGroupsEnabled?: boolean;
  detectPending?: boolean;
  onProbeSelectedModels?: (e: MouseEvent<HTMLButtonElement>) => void;
  probeMatrixResult?: DetectProtocolsResponse | null;
  probeStale?: boolean;
  onUseDetected?: () => void;
};

export function ProviderModelsSection({
  editing,
  baseApi,
  models,
  onFetchModelsToggle: onFetchModelsToggleProp,
  fetchModelsPending,
  onFetchModelsClick,
  autoGroupsEnabled = false,
  detectPending = false,
  onProbeSelectedModels,
  probeMatrixResult = null,
  probeStale = false,
  onUseDetected,
}: ProviderModelsSectionProps) {
  const {
    modelTab,
    onModelTabChange,
    modelFilter,
    onModelFilterChange,
    mergedModels,
    selectedModels,
    selectedCount,
    familyGroups,
    expandedFamilies,
    onToggleFamilyExpanded,
    protocolOverrides,
    invalidAliasById,
    hasInvalidAlias,
    onModelSlugChange,
    onToggleModelSelected,
    onSelectLatestPerFamily,
    onSelectAllFiltered,
    onSelectNoneFiltered,
    onEditCatalogEntry,
    catalogError,
    catalogFetching,
    onRetryCatalog,
    fetchError,
    manualModelInput,
    manualModelError,
    onManualModelInputChange,
    onAddManualModel,
    fetchModels,
    onFetchModelsToggle: modelFetchToggle,
    discoveredCount,
    onClearDiscovered,
    autoPublishRoutes,
    onAutoPublishRoutesChange,
  } = models;
  const onFetchModelsToggle = onFetchModelsToggleProp ?? modelFetchToggle;
  const { t } = useTranslation(["modelGateway", "common"]);
  const [familyExtraCounts, setFamilyExtraCounts] = useState<Record<string, number>>({});
  const filterKey = `${modelTab}\u0000${modelFilter}`;
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey);
  if (filterKey !== prevFilterKey) {
    setPrevFilterKey(filterKey);
    if (Object.keys(familyExtraCounts).length > 0) {
      setFamilyExtraCounts({});
    }
  }

  const handleShowMoreFamily = (family: string, expanded: boolean) => {
    setFamilyExtraCounts((prev) => ({
      ...prev,
      [family]: (prev[family] ?? (expanded ? FAMILY_BATCH_SIZE : 0)) + FAMILY_BATCH_SIZE,
    }));
    onToggleFamilyExpanded(family, true);
  };

  const handleCollapseFamily = (family: string) => {
    setFamilyExtraCounts((prev) => {
      const next = { ...prev };
      delete next[family];
      return next;
    });
    onToggleFamilyExpanded(family, false);
  };

  const familyActionsRef = useRef<FamilyListActions>({
    onToggleModelSelected,
    onEditCatalogEntry,
    onShowMoreFamily: handleShowMoreFamily,
    onCollapseFamily: handleCollapseFamily,
  });
  const aliasActionsRef = useRef<ModelAliasesSectionActions>({
    onModelSlugChange,
  });

  useLayoutEffect(() => {
    familyActionsRef.current = {
      onToggleModelSelected,
      onEditCatalogEntry,
      onShowMoreFamily: handleShowMoreFamily,
      onCollapseFamily: handleCollapseFamily,
    };
    aliasActionsRef.current = {
      onModelSlugChange,
    };
  });

  return (
    <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
      <Label className="text-muted-foreground sm:pt-2">
        {t("modelGateway:providerEditor.modelsTitle")}
      </Label>
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <ToggleGroup
            value={[modelTab]}
            onValueChange={(vals) => {
              const next = vals[0] as "all" | "selected" | undefined;
              if (next) onModelTabChange(next);
            }}
            variant="outline"
            size="sm"
            spacing={1}
          >
            <ToggleGroupItem value="all">
              {t("modelGateway:providerEditor.modelTabs.all")}
            </ToggleGroupItem>
            <ToggleGroupItem value="selected">
              {t("modelGateway:providerEditor.modelTabs.selected")}
            </ToggleGroupItem>
          </ToggleGroup>
          {selectedCount > 0 ? (
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant="secondary" className="tabular-nums">
                {t("modelGateway:providerEditor.modelSelectedCount", {
                  count: selectedCount,
                })}
              </Badge>
              {onProbeSelectedModels ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  disabled={detectPending}
                  onClick={onProbeSelectedModels}
                >
                  {detectPending ? (
                    <Spinner data-icon="inline-start" />
                  ) : (
                    <SearchIcon data-icon="inline-start" />
                  )}
                  {t("modelGateway:providerEditor.probeSelectedModels")}
                </Button>
              ) : null}
            </div>
          ) : null}
        </div>

        {probeMatrixResult?.model_matrix &&
        probeMatrixResult.model_matrix.length > 0 &&
        onUseDetected ? (
          <LazyPanelBoundary
            load={loadProviderProbeResultsPanel}
            fallback={<Skeleton className="h-24 w-full" />}
            componentProps={{
              probeResult: probeMatrixResult,
              probeStale,
              onUseDetected,
            }}
          />
        ) : null}

        {mergedModels.length > 0 ? (
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative min-w-44 flex-1">
              <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                className="h-8 pl-8 text-xs"
                value={modelFilter}
                onChange={(e) => onModelFilterChange(e.target.value)}
                placeholder={t("modelGateway:providerEditor.filterModelsPlaceholder", {
                  count: mergedModels.length,
                })}
              />
            </div>
            <Button type="button" variant="outline" size="sm" onClick={onSelectLatestPerFamily}>
              {t("modelGateway:providerEditor.selectLatest")}
            </Button>
            <Button type="button" variant="outline" size="sm" onClick={onSelectAllFiltered}>
              {t("modelGateway:providerEditor.selectAll")}
            </Button>
            <Button type="button" variant="outline" size="sm" onClick={onSelectNoneFiltered}>
              {t("modelGateway:providerEditor.selectNone")}
            </Button>
          </div>
        ) : null}

        {editing && catalogError ? (
          <div className="flex flex-col gap-2">
            <ErrorAlert error={catalogError} />
            <div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={catalogFetching}
                onClick={onRetryCatalog}
              >
                {catalogFetching ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <RefreshCwIcon data-icon="inline-start" />
                )}
                {t("common:actions.retry")}
              </Button>
            </div>
          </div>
        ) : null}

        {fetchError ? (
          <ErrorAlert
            error={fetchError}
            message={gatewayErrorMessage(fetchError, "upstreamModels")}
          />
        ) : null}

        <ModelFamiliesList
          editing={editing}
          baseApi={baseApi}
          familyGroups={familyGroups}
          expandedFamilies={expandedFamilies}
          familyExtraCounts={familyExtraCounts}
          protocolOverrides={protocolOverrides}
          actionsRef={familyActionsRef}
        />

        <div className="flex flex-wrap items-center gap-2">
          <Input
            className="h-8 min-w-44 flex-1 font-mono text-xs"
            value={manualModelInput}
            aria-invalid={Boolean(manualModelError)}
            onChange={(e) => onManualModelInputChange(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                onAddManualModel();
              }
            }}
            placeholder={t("modelGateway:providerEditor.addModelPlaceholder")}
          />
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={!manualModelInput.trim()}
            onClick={onAddManualModel}
          >
            {t("modelGateway:providerEditor.addModelButton")}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={fetchModelsPending || !fetchModels}
            onClick={onFetchModelsClick}
          >
            {fetchModelsPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RefreshCwIcon data-icon="inline-start" />
            )}
            {fetchModelsPending
              ? t("modelGateway:providerEditor.fetchingModels")
              : discoveredCount > 0
                ? t("modelGateway:providerEditor.refetchModels")
                : t("modelGateway:providerEditor.fetchModels")}
          </Button>
          {discoveredCount > 0 ? (
            <Button type="button" variant="ghost" size="sm" onClick={onClearDiscovered}>
              {t("modelGateway:providerEditor.clearModels")}
            </Button>
          ) : null}
        </div>

        <ModelAliasesSection
          selectedModels={selectedModels}
          invalidAliasById={invalidAliasById}
          hasInvalidAlias={hasInvalidAlias}
          actionsRef={aliasActionsRef}
        />

        <div className="flex flex-col gap-1.5 pt-1">
          <label className="inline-flex w-fit cursor-pointer items-center gap-2 text-xs">
            <Checkbox
              checked={fetchModels}
              onCheckedChange={(v) => onFetchModelsToggle(Boolean(v))}
            />
            <span>{t("modelGateway:providerEditor.fetchModelsToggle")}</span>
          </label>
          {!fetchModels ? (
            <p className="text-xs text-muted-foreground">
              {t("modelGateway:providerEditor.fetchModelsDisabledHint")}
            </p>
          ) : null}
          <p className="text-xs text-muted-foreground">
            {t("modelGateway:providerEditor.routeGroupOnlyHint")}
          </p>
          {manualModelError ? (
            <p role="alert" className="text-xs text-destructive">
              {manualModelError}
            </p>
          ) : null}
          <label className="mt-1 inline-flex w-fit cursor-pointer items-center gap-2 rounded-md border bg-muted/20 px-2.5 py-1.5 text-xs">
            <Checkbox
              checked={autoPublishRoutes}
              onCheckedChange={(v) => onAutoPublishRoutesChange(Boolean(v))}
            />
            <span>{t("modelGateway:providerEditor.autoPublishRoutesLabel")}</span>
          </label>
          {autoGroupsEnabled ? (
            <p className="text-xs text-muted-foreground" data-testid="auto-groups-publish-note">
              {t("modelGateway:providerEditor.autoPublishAutoGroupsNote")}
            </p>
          ) : null}
        </div>
      </div>
    </div>
  );
}
