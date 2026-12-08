import { CheckIcon, PencilIcon, RefreshCwIcon, SearchIcon } from "lucide-react";
import type { MouseEvent, ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import type { CatalogEntry, Protocol } from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { formatContextTokens } from "~/features/model-gateway/modelFamilies";
import { cn } from "~/lib/utils";

export type ProviderDraftModel = {
  id: string;
  displayName?: string;
  contextTokens?: number;
  protocols: Protocol[];
  selected: boolean;
  existingEntry?: CatalogEntry;
};

type ModelFamilyGroup = {
  family: string;
  items: ProviderDraftModel[];
};

const FAMILY_PREVIEW_LIMIT = 12;

function protoShortTag(p: Protocol): string {
  if (p === "chat") return "C";
  if (p === "responses") return "R";
  return "A";
}

type ProviderModelsSectionProps = {
  editing: boolean;
  baseApi: Protocol;
  modelTab: "all" | "selected" | "latest";
  onModelTabChange: (next: "all" | "selected" | "latest") => void;
  modelFilter: string;
  onModelFilterChange: (next: string) => void;
  mergedModels: ProviderDraftModel[];
  selectedCount: number;
  familyGroups: ModelFamilyGroup[];
  expandedFamilies: Record<string, boolean>;
  onToggleFamilyExpanded: (family: string, expanded: boolean) => void;
  protocolOverrides: Record<string, Protocol[]>;
  onToggleModelSelected: (id: string, nextSelected: boolean) => void;
  onSelectAllFiltered: () => void;
  onSelectNoneFiltered: () => void;
  onEditCatalogEntry: (entry: CatalogEntry) => void;
  catalogError: unknown;
  catalogFetching: boolean;
  onRetryCatalog: () => void;
  fetchError: unknown;
  manualModelInput: string;
  manualModelError: string | null;
  onManualModelInputChange: (val: string) => void;
  onAddManualModel: () => void;
  fetchModels: boolean;
  onFetchModelsToggle: (next: boolean) => void;
  fetchModelsPending: boolean;
  discoveredCount: number;
  onFetchModelsClick: (e: MouseEvent<HTMLButtonElement>) => void;
  onClearDiscovered: () => void;
  autoGroupsEnabled: boolean;
  autoPublishRoutes: boolean;
  onAutoPublishRoutesChange: (next: boolean) => void;
  children?: ReactNode;
};

export function ProviderModelsSection({
  editing,
  baseApi,
  modelTab,
  onModelTabChange,
  modelFilter,
  onModelFilterChange,
  mergedModels,
  selectedCount,
  familyGroups,
  expandedFamilies,
  onToggleFamilyExpanded,
  protocolOverrides,
  onToggleModelSelected,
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
  fetchModelsPending,
  discoveredCount,
  onFetchModelsClick,
  onClearDiscovered,
  autoGroupsEnabled,
  autoPublishRoutes,
  onAutoPublishRoutesChange,
  children,
}: ProviderModelsSectionProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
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
              const next = vals[0] as "all" | "selected" | "latest" | undefined;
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
            <ToggleGroupItem value="latest">
              {t("modelGateway:providerEditor.modelTabs.latest")}
            </ToggleGroupItem>
          </ToggleGroup>
          {selectedCount > 0 ? (
            <Badge variant="secondary" className="tabular-nums">
              {t("modelGateway:providerEditor.modelSelectedCount", {
                count: selectedCount,
              })}
            </Badge>
          ) : null}
        </div>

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
              const visibleItems = expanded
                ? group.items
                : group.items.slice(0, FAMILY_PREVIEW_LIMIT);
              const hiddenCount = group.items.length - visibleItems.length;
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
                            {ctx ? (
                              <span className="rounded bg-muted px-1 text-[10px] font-normal text-muted-foreground tabular-nums">
                                {ctx}
                              </span>
                            ) : null}
                            {price ? (
                              <span className="rounded bg-muted px-1 text-[10px] font-normal text-muted-foreground tabular-nums">
                                ${price.input_per_mtok}/${price.output_per_mtok}
                              </span>
                            ) : null}
                            {m.protocols.length > 1 ||
                            protocolOverrides[m.id] ||
                            m.protocols[0] !== baseApi ? (
                              <span className="text-[10px] text-muted-foreground">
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
                        onClick={() => onToggleFamilyExpanded(group.family, true)}
                        className="inline-flex items-center rounded-full border border-dashed px-2.5 py-1 text-xs text-muted-foreground hover:border-foreground/40 hover:text-foreground"
                      >
                        {t("modelGateway:providerEditor.showMore", { count: hiddenCount })}
                      </button>
                    ) : expanded && group.items.length > FAMILY_PREVIEW_LIMIT ? (
                      <button
                        type="button"
                        onClick={() => onToggleFamilyExpanded(group.family, false)}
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
          {!editing ? (
            autoGroupsEnabled ? (
              <p className="mt-1 rounded-md border bg-muted/20 px-2.5 py-1.5 text-xs text-muted-foreground">
                {t("modelGateway:providerEditor.autoGroupsManagedHint")}
              </p>
            ) : (
              <label className="mt-1 inline-flex w-fit cursor-pointer items-center gap-2 rounded-md border bg-muted/20 px-2.5 py-1.5 text-xs">
                <Checkbox
                  checked={autoPublishRoutes}
                  onCheckedChange={(v) => onAutoPublishRoutesChange(Boolean(v))}
                />
                <span>{t("modelGateway:providerEditor.autoPublishRoutesLabel")}</span>
              </label>
            )
          ) : null}
        </div>
        {children}
      </div>
    </div>
  );
}
