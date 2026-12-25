import { useQuery } from "@tanstack/react-query";
import {
  CheckIcon,
  ExternalLinkIcon,
  LockIcon,
  RefreshCwIcon,
  SearchIcon,
  XIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { VendorLogo } from "~/components/VendorLogo";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  type GatewayPreset,
  type GatewayPresetRegion,
  gatewayPresetsQuery,
} from "~/features/model-gateway/api";
import { cn } from "~/lib/utils";

type CategoryFilter = "all" | "vendor" | "relay" | "subscription";

type ProviderPresetPickerProps = {
  tenant: string;
  selectedPresetId: string | null;
  selectedRegionId: string | null;
  onSelectPreset: (preset: GatewayPreset, region: GatewayPresetRegion | null) => void;
  onClearPreset: () => void;
  disabled?: boolean;
  subscriptionAllowed?: boolean;
};

function safeHttpsUrl(raw?: string): string | undefined {
  if (!raw) return undefined;
  const trimmed = raw.trim();
  return trimmed.startsWith("https://") ? trimmed : undefined;
}

export function ProviderPresetPicker({
  tenant,
  selectedPresetId,
  selectedRegionId,
  onSelectPreset,
  onClearPreset,
  disabled,
  subscriptionAllowed,
}: ProviderPresetPickerProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const presetsQuery = useQuery(gatewayPresetsQuery(tenant));
  const [category, setCategory] = useState<CategoryFilter>("all");
  const [search, setSearch] = useState("");

  const presets = presetsQuery.data?.items ?? [];

  const q = search.trim().toLowerCase();
  const filtered = presets.filter((p) => {
    if (category !== "all" && p.category !== category) return false;
    if (!q) return true;
    return (
      p.name.toLowerCase().includes(q) ||
      (p.short_name?.toLowerCase().includes(q) ?? false) ||
      p.id.toLowerCase().includes(q) ||
      (p.note?.toLowerCase().includes(q) ?? false)
    );
  });

  const activePreset = selectedPresetId
    ? (presets.find((p) => p.id === selectedPresetId) ?? null)
    : null;

  const activeRegion = activePreset?.regions?.length
    ? (activePreset.regions.find((r) => r.id === selectedRegionId) ??
      activePreset.regions[0] ??
      null)
    : null;

  if (presetsQuery.isPending) {
    return (
      <div className="rounded-lg bg-muted/30 p-3.5" aria-busy="true">
        <Skeleton className="mb-2.5 h-4 w-32" />
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
          <Skeleton className="h-9" />
          <Skeleton className="h-9" />
          <Skeleton className="h-9" />
          <Skeleton className="h-9" />
        </div>
      </div>
    );
  }

  if (presetsQuery.isError) {
    return (
      <div
        className="flex flex-col gap-2.5 rounded-lg bg-muted/30 p-3.5"
        data-testid="provider-preset-picker"
      >
        <div className="flex items-center justify-between gap-2">
          <div className="text-xs font-medium text-foreground">
            <span>{t("providerPresets.title")}</span>
          </div>
          <Button
            type="button"
            variant="outline"
            size="sm"
            disabled={presetsQuery.isFetching}
            onClick={() => void presetsQuery.refetch()}
          >
            {presetsQuery.isFetching ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RefreshCwIcon data-icon="inline-start" />
            )}
            {t("common:actions.retry")}
          </Button>
        </div>
        <ErrorAlert error={presetsQuery.error} />
      </div>
    );
  }

  if (presets.length === 0) {
    return null;
  }

  const docsUrl = safeHttpsUrl(activeRegion?.website_url || activePreset?.website_url);
  const keysUrl = safeHttpsUrl(activeRegion?.keys_url || activePreset?.keys_url);
  const recommendedCount = activeRegion
    ? (activeRegion.recommended_models?.length ?? 0)
    : (activePreset?.recommended_models?.length ?? 0);

  return (
    <div
      className="flex flex-col gap-3 rounded-lg bg-muted/30 p-3.5"
      data-testid="provider-preset-picker"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="text-xs font-medium text-foreground">
          <span>{t("providerPresets.title")}</span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <ToggleGroup
            value={[category]}
            onValueChange={(vals) => {
              const next = vals[0] as CategoryFilter | undefined;
              if (next) setCategory(next);
            }}
            variant="outline"
            size="sm"
            spacing={0}
          >
            <ToggleGroupItem value="all" className="h-7 px-2 text-xs">
              {t("providerPresets.categories.all")}
            </ToggleGroupItem>
            <ToggleGroupItem value="vendor" className="h-7 px-2 text-xs">
              {t("providerPresets.categories.vendor")}
            </ToggleGroupItem>
            <ToggleGroupItem value="relay" className="h-7 px-2 text-xs">
              {t("providerPresets.categories.relay")}
            </ToggleGroupItem>
            <ToggleGroupItem value="subscription" className="h-7 px-2 text-xs">
              {t("providerPresets.categories.subscription")}
            </ToggleGroupItem>
          </ToggleGroup>
          <div className="relative w-44">
            <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              className="h-7 pl-8 text-xs"
              value={search}
              disabled={disabled}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={t("providerPresets.searchPlaceholder")}
              aria-label={t("providerPresets.searchPlaceholder")}
            />
          </div>
        </div>
      </div>

      <p className="text-xs text-muted-foreground">{t("providerPresets.description")}</p>

      {filtered.length === 0 ? (
        <p className="py-3 text-center text-xs text-muted-foreground">
          {t("providerPresets.empty")}
        </p>
      ) : (
        <div className="grid max-h-40 grid-cols-2 gap-1.5 overflow-y-auto pr-0.5 sm:grid-cols-3 md:grid-cols-4">
          {filtered.map((preset) => {
            const selected = preset.id === selectedPresetId;
            return (
              <button
                key={preset.id}
                type="button"
                disabled={disabled}
                onClick={() => {
                  if (selected) return;
                  onSelectPreset(preset, preset.regions?.[0] ?? null);
                }}
                className={cn(
                  "flex items-center justify-between gap-1.5 rounded-md border px-2.5 py-1.5 text-left text-xs font-medium transition-colors",
                  selected
                    ? "border-primary bg-primary/10 text-foreground"
                    : "border-border/80 bg-background text-muted-foreground hover:border-foreground/30 hover:text-foreground",
                  disabled && "cursor-not-allowed opacity-50",
                )}
                data-preset-id={preset.id}
              >
                <span className="flex min-w-0 items-center gap-1.5">
                  <VendorLogo vendor={preset.upstream_provider || preset.id} />
                  <span className="truncate">{preset.short_name || preset.name}</span>
                </span>
                {selected ? (
                  <CheckIcon className="size-3 shrink-0 text-primary" />
                ) : preset.category === "subscription" && subscriptionAllowed === false ? (
                  <LockIcon
                    className="size-3 shrink-0 text-muted-foreground/80"
                    aria-label={t("providerPresets.subscriptionLockedBadge")}
                  />
                ) : preset.regions?.length ? (
                  <span className="shrink-0 text-xs text-muted-foreground/80">
                    {preset.regions.length}
                  </span>
                ) : null}
              </button>
            );
          })}
        </div>
      )}

      {activePreset ? (
        <div className="flex flex-col gap-2.5 border-t pt-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                <VendorLogo vendor={activePreset.upstream_provider || activePreset.id} />
                {t("providerPresets.selected", { name: activePreset.name })}
              </span>
              {activePreset.note ? (
                <span className="text-muted-foreground">{activePreset.note}</span>
              ) : null}
            </div>
            <div className="flex flex-wrap items-center gap-2 text-xs">
              {docsUrl ? (
                <a
                  href={docsUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 text-muted-foreground transition-colors hover:text-foreground"
                >
                  <span>{t("providerPresets.officialDocs")}</span>
                  <ExternalLinkIcon className="size-3" />
                </a>
              ) : null}
              {keysUrl ? (
                <a
                  href={keysUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 text-primary hover:underline"
                >
                  <span>{t("providerPresets.getApiKey")}</span>
                  <ExternalLinkIcon className="size-3" />
                </a>
              ) : null}
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="h-6 px-2 text-xs text-muted-foreground"
                disabled={disabled}
                onClick={onClearPreset}
              >
                <XIcon className="mr-1 size-3" />
                {t("providerPresets.clear")}
              </Button>
            </div>
          </div>

          {activePreset.regions?.length ? (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs text-muted-foreground">
                {t(`providerPresets.regionLabel.${activePreset.region_label ?? "region"}`)}:
              </span>
              <ToggleGroup
                value={activeRegion ? [activeRegion.id] : []}
                onValueChange={(vals) => {
                  const id = vals[0];
                  if (!id) return;
                  const reg = activePreset.regions?.find((r) => r.id === id);
                  if (reg) onSelectPreset(activePreset, reg);
                }}
                variant="outline"
                size="sm"
                spacing={1}
                className="flex-wrap"
              >
                {activePreset.regions.map((r) => (
                  <ToggleGroupItem
                    key={r.id}
                    value={r.id}
                    disabled={disabled}
                    className="h-7 px-2.5 text-xs"
                  >
                    {r.name}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
            </div>
          ) : null}

          {activePreset.category === "subscription" && subscriptionAllowed === false ? (
            <p className="text-xs text-warning">{t("providerPresets.subscriptionDisabledHint")}</p>
          ) : null}

          {recommendedCount > 0 ? (
            <p className="text-xs text-muted-foreground">
              {t("providerPresets.recommendedLoaded", { count: recommendedCount })}
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
