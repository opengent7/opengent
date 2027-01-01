import {
  CheckIcon,
  ChevronRightIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  SearchIcon,
  XIcon,
} from "~/components/icons";
import { type MouseEvent, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import type { DetectProtocolsResponse, Protocol } from "~/features/model-gateway/api";
import { ProviderProbeResultsPanel } from "~/features/model-gateway/components/ProviderProbeResultsPanel";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { formatContextTokens } from "~/features/model-gateway/modelFamilies";
import type { ProviderModelsController } from "~/features/model-gateway/useProviderModels";
import { cn } from "~/lib/utils";

const FAMILY_PREVIEW_LIMIT = 12;
const FAMILY_BATCH_SIZE = 48;

function protoShortTag(p: Protocol): string {
  if (p === "chat") return "C";
  if (p === "responses") return "R";
  if (p === "gemini") return "G";
  return "A";
}

type ProviderModelsSectionProps = {
  editing: boolean;
  baseApi: Protocol;
  models: ProviderModelsController;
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
    onFetchModelsToggle,
    discoveredCount,
    onClearDiscovered,
    autoPublishRoutes,
    onAutoPublishRoutesChange,
  } = models;
  const { t } = useTranslation(["modelGateway", "common"]);
  const [familyExtraCounts, setFamilyExtraCounts] = useState<Record<string, number>>({});
  const [draftAliasIds, setDraftAliasIds] = useState<string[]>([]);
  const filterKey = `${modelTab}\u0000${modelFilter}`;
  const [prevFilterKey, setPrevFilterKey] = useState(filterKey);
  if (filterKey !== prevFilterKey) {
    setPrevFilterKey(filterKey);
    if (Object.keys(familyExtraCounts).length > 0) {
      setFamilyExtraCounts({});
    }
  }
  const selectedById = new Map(selectedModels.map((m) => [m.id, m]));
  const aliasRowIds: string[] = [];
  const aliasRowSet = new Set<string>();
  for (const m of selectedModels) {
    const trimmedSlug = m.modelSlug?.trim() ?? "";
    if (trimmedSlug !== "" && trimmedSlug !== m.id) {
      aliasRowIds.push(m.id);
      aliasRowSet.add(m.id);
    }
  }
  for (const id of draftAliasIds) {
    if (selectedById.has(id) && !aliasRowSet.has(id)) {
      aliasRowIds.push(id);
      aliasRowSet.add(id);
    }
  }
  const unaliasedSelected = selectedModels.filter((m) => !aliasRowSet.has(m.id));
  const handleAddAliasRow = () => {
    const next = unaliasedSelected[0];
    if (!next) return;
    setDraftAliasIds((prev) => (prev.includes(next.id) ? prev : [...prev, next.id]));
  };
  const handleRemoveAliasRow = (id: string) => {
    onModelSlugChange(id, "");
    setDraftAliasIds((prev) => prev.filter((item) => item !== id));
  };
  const handleReassignAliasRow = (oldId: string, nextId: string) => {
    if (oldId === nextId || !selectedById.has(nextId)) return;
    const prevValue = selectedById.get(oldId)?.modelSlug ?? "";
    onModelSlugChange(oldId, "");
    onModelSlugChange(nextId, prevValue);
    setDraftAliasIds((prev) => [
      ...prev.filter((item) => item !== oldId && item !== nextId),
      nextId,
    ]);
  };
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
          <ProviderProbeResultsPanel
            probeResult={probeMatrixResult}
            probeStale={probeStale}
            onUseDetected={onUseDetected}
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

        {familyGroups.length > 0 ? (
          <div className="flex flex-col gap-3 rounded-lg border bg-muted/15 p-3">
            {familyGroups.map((group) => {
              const expanded = expandedFamilies[group.family] ?? false;
              const extraCount =
                familyExtraCounts[group.family] ?? (expanded ? FAMILY_BATCH_SIZE : 0);
              const visibleLimit = FAMILY_PREVIEW_LIMIT + extraCount;
              const visibleItems =
                group.items.length > visibleLimit
                  ? group.items.slice(0, visibleLimit)
                  : group.items;
              const hiddenCount = group.items.length - visibleItems.length;
              const nextBatchCount = Math.min(FAMILY_BATCH_SIZE, hiddenCount);
              const canCollapse = visibleItems.length > FAMILY_PREVIEW_LIMIT;
              return (
                <div key={group.family} className="flex flex-col gap-1.5">
                  <span className="text-xs font-medium text-muted-foreground">
                    {group.family === "other"
                      ? t("modelGateway:providerEditor.otherFamily")
                      : group.family}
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
                            onClick={() => onToggleModelSelected(m.id, !m.selected)}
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
                              aria-label={t("modelGateway:providerEditor.editModelMeta")}
                              title={t("modelGateway:providerEditor.editModelDetails", {
                                model: m.id,
                              })}
                              onClick={() => onEditCatalogEntry(m.existingEntry!)}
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
                        onClick={() => {
                          setFamilyExtraCounts((prev) => ({
                            ...prev,
                            [group.family]:
                              (prev[group.family] ?? (expanded ? FAMILY_BATCH_SIZE : 0)) +
                              FAMILY_BATCH_SIZE,
                          }));
                          onToggleFamilyExpanded(group.family, true);
                        }}
                        className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground hover:border-foreground/40 hover:text-foreground"
                      >
                        {hiddenCount > FAMILY_BATCH_SIZE
                          ? t("modelGateway:providerEditor.showMoreBatch", {
                              next: nextBatchCount,
                              remaining: hiddenCount,
                            })
                          : t("modelGateway:providerEditor.showMore", { count: hiddenCount })}
                      </button>
                    ) : null}
                    {canCollapse ? (
                      <button
                        type="button"
                        onClick={() => {
                          setFamilyExtraCounts((prev) => {
                            const next = { ...prev };
                            delete next[group.family];
                            return next;
                          });
                          onToggleFamilyExpanded(group.family, false);
                        }}
                        className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground hover:border-foreground/40 hover:text-foreground"
                      >
                        {t("modelGateway:providerEditor.showLess")}
                      </button>
                    ) : null}
                  </div>
                </div>
              );
            })}
          </div>
        ) : (
          <p className="rounded-lg border border-dashed px-3 py-3 text-xs text-muted-foreground">
            {t("modelGateway:providerEditor.noModelsHint")}
          </p>
        )}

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

        {selectedCount > 0 ? (
          <div className="flex flex-col gap-2">
            {aliasRowIds.length === 0 ? (
              <div>
                <Button type="button" variant="outline" size="sm" onClick={handleAddAliasRow}>
                  <PlusIcon data-icon="inline-start" />
                  {t("modelGateway:providerEditor.addModelAlias")}
                </Button>
              </div>
            ) : (
              <div className="flex flex-col gap-2 rounded-lg border bg-muted/15 p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">
                    {t("modelGateway:providerEditor.modelAliasesTitle")}
                  </span>
                  {unaliasedSelected.length > 0 ? (
                    <Button type="button" variant="outline" size="sm" onClick={handleAddAliasRow}>
                      <PlusIcon data-icon="inline-start" />
                      {t("modelGateway:providerEditor.addModelAlias")}
                    </Button>
                  ) : null}
                </div>
                {aliasRowIds.map((modelId) => {
                  const rowModel = selectedById.get(modelId);
                  if (!rowModel) return null;
                  const rowAlias = rowModel.modelSlug ?? "";
                  const options = [rowModel, ...unaliasedSelected].map((item) => ({
                    value: item.id,
                    label: item.id,
                  }));
                  return (
                    <div key={modelId} className="flex flex-wrap items-center gap-2 sm:flex-nowrap">
                      <div className="min-w-44 flex-1">
                        <OptionSelect
                          label={t("modelGateway:providerEditor.modelAliasSourceLabel")}
                          value={modelId}
                          options={options}
                          searchable
                          onChange={(nextId) => handleReassignAliasRow(modelId, nextId)}
                        />
                      </div>
                      <ChevronRightIcon className="hidden size-3.5 shrink-0 text-muted-foreground sm:block" />
                      <Input
                        className="h-8 min-w-40 flex-1 font-mono text-xs"
                        aria-label={t("modelGateway:providerEditor.modelAliasInputLabel", {
                          model: modelId,
                        })}
                        aria-invalid={Boolean(invalidAliasById[modelId])}
                        value={rowAlias}
                        onChange={(e) => {
                          setDraftAliasIds((prev) =>
                            prev.includes(modelId) ? prev : [...prev, modelId],
                          );
                          onModelSlugChange(modelId, e.target.value);
                        }}
                        placeholder={t("modelGateway:providerEditor.modelAliasPlaceholder")}
                      />
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("modelGateway:providerEditor.removeModelAlias", {
                          model: modelId,
                        })}
                        onClick={() => handleRemoveAliasRow(modelId)}
                      >
                        <XIcon className="size-3.5" />
                      </Button>
                    </div>
                  );
                })}
                {hasInvalidAlias ? (
                  <p role="alert" className="text-xs text-destructive">
                    {t("modelGateway:validation.modelSlug")}
                  </p>
                ) : null}
              </div>
            )}
          </div>
        ) : null}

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
