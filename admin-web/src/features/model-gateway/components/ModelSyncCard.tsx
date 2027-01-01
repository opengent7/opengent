import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  CircleCheckIcon,
  CircleXIcon,
  PlusIcon,
  RefreshCwIcon,
  RotateCcwIcon,
  XIcon,
} from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Checkbox } from "~/components/ui/checkbox";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import {
  type GatewayProvider,
  catalogRouteFilters,
  modelGatewayKeys,
  modelSyncQuery,
  type Protocol,
  type SyncResult,
  type UpstreamModel,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";
import type { VirtualWindow } from "~/lib/virtualWindow";

const BATCH_ADD_CONCURRENCY = 6;
const ADDABLE_VIRTUAL_THRESHOLD = 50;
const ADDABLE_ROW_HEIGHT = 48;
const ADDABLE_VIEWPORT_HEIGHT = 256;
const ADDABLE_OVERSCAN = 6;
const EMPTY_HEIGHTS: ReadonlyMap<number, number> = new Map();

function computeMeasuredListWindow(
  scrollTop: number,
  viewportHeight: number,
  totalCount: number,
  estimatedRowHeight: number,
  overscan: number,
  measuredHeights: ReadonlyMap<number, number>,
): VirtualWindow {
  if (totalCount <= 0) {
    return { startIndex: 0, endIndex: 0, topSpacer: 0, bottomSpacer: 0 };
  }
  const safeViewport = viewportHeight > 0 ? viewportHeight : ADDABLE_VIEWPORT_HEIGHT;

  if (measuredHeights.size === 0) {
    const totalHeight = totalCount * estimatedRowHeight;
    const maxScroll = Math.max(0, totalHeight - safeViewport);
    const clampedTop = Math.max(0, Math.min(scrollTop, maxScroll));
    const rawStart = Math.floor(clampedTop / estimatedRowHeight);
    const visibleCount = Math.ceil(safeViewport / estimatedRowHeight);
    const startIndex = Math.max(0, rawStart - overscan);
    const endIndex = Math.min(totalCount, rawStart + visibleCount + overscan);
    return {
      startIndex,
      endIndex,
      topSpacer: startIndex * estimatedRowHeight,
      bottomSpacer: Math.max(0, (totalCount - endIndex) * estimatedRowHeight),
    };
  }

  let totalHeight = totalCount * estimatedRowHeight;
  for (const [idx, h] of measuredHeights) {
    if (idx >= 0 && idx < totalCount) {
      totalHeight += h - estimatedRowHeight;
    }
  }
  const maxScroll = Math.max(0, totalHeight - safeViewport);
  const clampedTop = Math.max(0, Math.min(scrollTop, maxScroll));
  const visibleBottom = clampedTop + safeViewport;

  let rawStart = totalCount;
  let rawEnd = totalCount;
  let offset = 0;
  for (let i = 0; i < totalCount; i++) {
    const h = measuredHeights.get(i) ?? estimatedRowHeight;
    const nextOffset = offset + h;
    if (rawStart === totalCount && nextOffset > clampedTop) {
      rawStart = i;
    }
    if (rawStart !== totalCount && offset >= visibleBottom) {
      rawEnd = i;
      break;
    }
    offset = nextOffset;
  }
  if (rawStart === totalCount) {
    rawStart = Math.max(0, totalCount - 1);
  }
  const startIndex = Math.max(0, rawStart - overscan);
  const endIndex = Math.min(totalCount, Math.max(rawStart + 1, rawEnd) + overscan);

  let topSpacer = startIndex * estimatedRowHeight;
  let bottomSpacer = Math.max(0, (totalCount - endIndex) * estimatedRowHeight);
  for (const [idx, h] of measuredHeights) {
    if (idx < 0 || idx >= totalCount) continue;
    const delta = h - estimatedRowHeight;
    if (idx < startIndex) topSpacer += delta;
    else if (idx >= endIndex) bottomSpacer += delta;
  }
  return {
    startIndex,
    endIndex,
    topSpacer: Math.max(0, topSpacer),
    bottomSpacer: Math.max(0, bottomSpacer),
  };
}

async function runWithConcurrency<T>(
  items: readonly T[],
  concurrency: number,
  worker: (item: T) => Promise<void>,
): Promise<void> {
  if (items.length === 0) return;
  const limit = Math.max(1, Math.min(concurrency, items.length));
  let nextIndex = 0;
  const workers = Array.from({ length: limit }, async () => {
    while (nextIndex < items.length) {
      const current = nextIndex++;
      await worker(items[current]!);
    }
  });
  await Promise.all(workers);
}

type ModelSyncCardProps = {
  tenant: string;
  provider: GatewayProvider;
  onAdd: (model: UpstreamModel) => void;
};

type BatchAddFailure = {
  id: string;
  reason: string;
};

async function runBatchAddModels(args: {
  tenant: string;
  providerId: string;
  targets: UpstreamModel[];
  protocols: Protocol[];
  queryClient: ReturnType<typeof useQueryClient>;
  setBatchAdding: (v: boolean) => void;
  setBatchFailures: (failures: BatchAddFailure[]) => void;
  clearSelected: () => void;
  formatTitle: (added: number, failed: number) => string;
  formatMore: (count: number) => string;
}): Promise<void> {
  args.setBatchAdding(true);
  args.setBatchFailures([]);
  let added = 0;
  const failures: BatchAddFailure[] = [];
  try {
    await runWithConcurrency(args.targets, BATCH_ADD_CONCURRENCY, async (m) => {
      try {
        await api.modelGateway.createModelCatalogEntry({
          headers: { "X-OpenGent-Tenant": args.tenant },
          path: { provider: args.providerId },
          body: {
            backend_model: m.id,
            model_slug: m.id,
            display_name: m.display_name ? m.display_name.slice(0, 128) : undefined,
            context_tokens: m.context_tokens && m.context_tokens > 0 ? m.context_tokens : undefined,
            protocols: args.protocols,
            enabled: true,
          },
        });
        added++;
      } catch (err) {
        const reason =
          err instanceof Error && !("code" in err)
            ? err.message
            : gatewayErrorMessage(err, "modelSave");
        failures.push({ id: m.id, reason });
      }
    });
    args.clearSelected();
    args.setBatchFailures(failures);
    await Promise.all([
      args.queryClient.invalidateQueries({
        queryKey: modelGatewayKeys.models(args.tenant, args.providerId),
      }),
      ...catalogRouteFilters(args.queryClient, args.tenant, args.providerId).map((filter) =>
        args.queryClient.invalidateQueries(filter),
      ),
    ]);
    const preview = failures
      .slice(0, 3)
      .map((f) => `${f.id}: ${f.reason}`)
      .join("; ");
    const description =
      failures.length === 0
        ? undefined
        : failures.length > 3
          ? `${preview}; ${args.formatMore(failures.length - 3)}`
          : preview;
    toast.add({
      type: failures.length === 0 ? "success" : added > 0 ? "warning" : "error",
      title: args.formatTitle(added, failures.length),
      description,
    });
  } finally {
    args.setBatchAdding(false);
  }
}

export function ModelSyncCard({ tenant, provider, onAdd }: ModelSyncCardProps) {
  const { t, i18n } = useTranslation(["modelGateway", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const queryClient = useQueryClient();
  const query = useQuery({
    ...modelSyncQuery(tenant, provider.id),
    enabled: provider.fetch_models !== false,
  });
  const [selectedIds, setSelectedIds] = useState<ReadonlySet<string>>(() => new Set());
  const [batchAdding, setBatchAdding] = useState(false);
  const [batchFailures, setBatchFailures] = useState<BatchAddFailure[]>([]);

  const defaultProtocols = (): Protocol[] => {
    const out: Protocol[] = [];
    if (provider.chat_base_url) out.push("chat");
    if (provider.responses_base_url) out.push("responses");
    if (provider.anthropic_base_url) out.push("anthropic");
    if (provider.gemini_base_url) out.push("gemini");
    if (out.length > 0) return out;
    if (provider.base_api) return [provider.base_api];
    if (provider.upstream_provider === "anthropic") return ["anthropic"];
    if (provider.upstream_provider === "gemini") return ["gemini", "chat"];
    if (provider.upstream_provider === "openai") return ["responses", "chat"];
    return ["chat"];
  };

  const reenable = useApiMutation({
    mutationFn: (entry: { id: string; model_slug: string }) =>
      api.modelGateway.updateModelCatalogEntry({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id, model: entry.id },
        body: { enabled: true },
      }),
    invalidate: [modelGatewayKeys.models(tenant, provider.id)],
    invalidateFilters: () => catalogRouteFilters(queryClient, tenant, provider.id),
    success: (_res, entry) => t("modelGateway:modelSync.reenabled", { model: entry.model_slug }),
    error: (err) => gatewayErrorMessage(err, "modelSave"),
  });

  const handleBatchAdd = async (models: UpstreamModel[]) => {
    const targets = models.filter((m) => selectedIds.has(m.id));
    if (targets.length === 0) return;
    await runBatchAddModels({
      tenant,
      providerId: provider.id,
      targets,
      protocols: defaultProtocols(),
      queryClient,
      setBatchAdding,
      setBatchFailures,
      clearSelected: () => setSelectedIds(new Set()),
      formatTitle: (added, failed) =>
        failed === 0
          ? t("modelGateway:modelSync.batchAdded", { count: added })
          : t("modelGateway:modelSync.batchAddedPartial", { added, failed }),
      formatMore: (count) => t("modelGateway:modelSync.batchFailedMore", { count }),
    });
  };
  const resultText = (result: SyncResult) => {
    if (result === "ok") return t("modelGateway:modelSync.resultOk");
    if (result === "gateway_unavailable") return t("modelGateway:modelSync.gatewayUnavailable");
    return t(`modelGateway:connectionTest.classes.${result}`);
  };
  const sync = useApiMutation({
    mutationFn: () =>
      api.modelGateway.syncProviderModels({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: provider.id },
      }),
    invalidate: [modelGatewayKeys.providers(tenant)],
    invalidateFilters: (_, result) => [
      { queryKey: modelGatewayKeys.provider(tenant, provider.id), exact: true },
      ...(result.disabled_entries?.length
        ? [
            { queryKey: modelGatewayKeys.models(tenant, provider.id) },
            ...catalogRouteFilters(queryClient, tenant, provider.id),
          ]
        : [{ queryKey: modelGatewayKeys.modelSync(tenant, provider.id) }]),
    ],
    error: (err) => gatewayErrorMessage(err, "modelSync"),
    onSuccess: (r) => {
      const ok = r.result === "ok";
      const disabled = r.disabled_entries?.length ?? 0;
      toast.add({
        type: ok ? "success" : "error",
        title: t(ok ? "modelGateway:modelSync.synced" : "modelGateway:modelSync.syncFailed", {
          name: provider.name,
        }),
        description: ok
          ? [
              t("modelGateway:modelSync.summary", {
                addable: r.addable.length,
                disabled,
              }),
              r.auto_disable_skipped
                ? t(`modelGateway:modelSync.skipped.${r.auto_disable_skipped}`)
                : "",
            ]
              .filter(Boolean)
              .join(" ")
          : resultText(r.result ?? "internal"),
      });
    },
  });

  if (provider.fetch_models === false) return null;

  const s = query.data;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("modelGateway:modelSync.title")}</CardTitle>
        <CardDescription>
          {t(
            provider.model_sync === "on"
              ? "modelGateway:modelSync.periodicOn"
              : "modelGateway:modelSync.periodicOff",
          )}
          {t("modelGateway:listSeparator")}
          {t(
            provider.auto_disable_missing
              ? "modelGateway:modelSync.autoDisableOn"
              : "modelGateway:modelSync.autoDisableOff",
          )}
          {provider.auto_disable_missing && provider.disable_on_empty_list
            ? t("modelGateway:listSeparator") + t("modelGateway:modelSync.disableOnEmptyOn")
            : null}
          {provider.auto_disable_missing && provider.notify_email
            ? t("modelGateway:listSeparator") + t("modelGateway:modelSync.notifyEmailOn")
            : null}
        </CardDescription>
        <CardAction>
          <Button
            variant="outline"
            size="sm"
            disabled={sync.isPending}
            onClick={() => sync.mutate()}
          >
            {sync.isPending ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RefreshCwIcon data-icon="inline-start" />
            )}
            {t("modelGateway:modelSync.syncNow")}
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-4 text-sm">
        {query.isPending ? (
          <div className="flex flex-col gap-2" aria-busy="true">
            <Skeleton className="h-5 w-64" />
            <Skeleton className="h-16" />
          </div>
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : s ? (
          <>
            <div
              className="flex flex-wrap items-center gap-2"
              role="status"
              data-testid="model-sync-last"
            >
              <span className="text-muted-foreground">{t("modelGateway:modelSync.lastSync")}</span>
              {s.last_synced_at && s.result ? (
                <>
                  {s.result === "ok" ? (
                    <CircleCheckIcon className="size-3.5 text-success-foreground" aria-hidden />
                  ) : (
                    <CircleXIcon className="size-3.5 text-destructive" aria-hidden />
                  )}
                  <span className={s.result === "ok" ? undefined : "text-destructive"}>
                    {resultText(s.result)}
                  </span>
                  <span className="text-muted-foreground">{formatDateTime(s.last_synced_at)}</span>
                </>
              ) : (
                <span>{t("modelGateway:modelSync.never")}</span>
              )}
            </div>
            {s.reappeared_entries && s.reappeared_entries.length > 0 ? (
              <Alert data-testid="model-sync-reappeared">
                <RotateCcwIcon />
                <AlertTitle>
                  {t("modelGateway:modelSync.reappearedTitle", {
                    count: s.reappeared_entries.length,
                  })}
                </AlertTitle>
                <AlertDescription className="flex flex-col gap-2">
                  <span>{t("modelGateway:modelSync.reappearedHelp")}</span>
                  <div className="flex flex-wrap gap-1.5">
                    {s.reappeared_entries.map((entry) => (
                      <Button
                        key={entry.id}
                        variant="outline"
                        size="sm"
                        className="h-7 text-xs"
                        disabled={reenable.isPending}
                        onClick={() => reenable.mutate(entry)}
                      >
                        <RotateCcwIcon data-icon="inline-start" />
                        {t("modelGateway:modelSync.reenableModel", {
                          model: entry.model_slug,
                        })}
                      </Button>
                    ))}
                  </div>
                </AlertDescription>
              </Alert>
            ) : null}
            <div className="flex flex-col gap-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-col gap-0.5">
                  <span className="font-medium">{t("modelGateway:modelSync.addableTitle")}</span>
                  <span className="text-xs text-muted-foreground">
                    {s.models_checked_at
                      ? t("modelGateway:modelSync.addableHelp", {
                          time: formatDateTime(s.models_checked_at),
                        })
                      : t("modelGateway:modelSync.addableNever")}
                  </span>
                </div>
                {s.addable.length > 1
                  ? (() => {
                      let activeSelectedCount = 0;
                      for (const m of s.addable) {
                        if (selectedIds.has(m.id)) activeSelectedCount++;
                      }
                      const allSelected = activeSelectedCount === s.addable.length;
                      return (
                        <div className="flex items-center gap-2">
                          <Button
                            variant="ghost"
                            size="sm"
                            onClick={() =>
                              setSelectedIds(
                                allSelected ? new Set() : new Set(s.addable.map((m) => m.id)),
                              )
                            }
                          >
                            {allSelected
                              ? t("modelGateway:providerEditor.selectNone")
                              : t("modelGateway:providerEditor.selectAll")}
                          </Button>
                          {activeSelectedCount > 0 ? (
                            <Button
                              size="sm"
                              disabled={batchAdding}
                              onClick={() => void handleBatchAdd(s.addable)}
                            >
                              {batchAdding ? (
                                <Spinner data-icon="inline-start" />
                              ) : (
                                <PlusIcon data-icon="inline-start" />
                              )}
                              {t("modelGateway:modelSync.batchAddButton", {
                                count: activeSelectedCount,
                              })}
                            </Button>
                          ) : null}
                        </div>
                      );
                    })()
                  : null}
              </div>
              {batchFailures.length > 0 ? (
                <Alert variant="destructive" data-testid="model-sync-batch-failures">
                  <AlertTitle className="flex items-center justify-between gap-2">
                    <span>
                      {t("modelGateway:modelSync.batchFailedHeading", {
                        count: batchFailures.length,
                      })}
                    </span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("common:actions.close")}
                      onClick={() => setBatchFailures([])}
                    >
                      <XIcon className="size-3.5" />
                    </Button>
                  </AlertTitle>
                  <AlertDescription>
                    <ul className="flex flex-col gap-1 text-xs">
                      {batchFailures.slice(0, 5).map((f) => (
                        <li key={f.id}>
                          <span className="font-mono">{f.id}</span>: {f.reason}
                        </li>
                      ))}
                      {batchFailures.length > 5 ? (
                        <li>
                          {t("modelGateway:modelSync.batchFailedMore", {
                            count: batchFailures.length - 5,
                          })}
                        </li>
                      ) : null}
                    </ul>
                  </AlertDescription>
                </Alert>
              ) : null}
              {s.truncated ? (
                <span className="text-xs text-muted-foreground">
                  {t("modelGateway:modelSync.truncated")}
                </span>
              ) : null}
              {s.models_checked_at && s.addable.length === 0 ? (
                <span className="text-muted-foreground">
                  {t("modelGateway:modelSync.addableEmpty")}
                </span>
              ) : null}
              {s.addable.length > 0 ? (
                <AddableModelsList
                  items={s.addable}
                  selectedIds={selectedIds}
                  language={i18n.language}
                  onToggle={(id, checked) =>
                    setSelectedIds((prev) => {
                      const next = new Set(prev);
                      if (checked) next.add(id);
                      else next.delete(id);
                      return next;
                    })
                  }
                  onAdd={onAdd}
                />
              ) : null}
            </div>
          </>
        ) : null}
      </CardContent>
    </Card>
  );
}

type AddableModelsListProps = {
  items: readonly UpstreamModel[];
  selectedIds: ReadonlySet<string>;
  language: string;
  onToggle: (id: string, checked: boolean) => void;
  onAdd: (model: UpstreamModel) => void;
};

function AddableModelsList({
  items,
  selectedIds,
  language,
  onToggle,
  onAdd,
}: AddableModelsListProps) {
  const { t } = useTranslation("modelGateway");
  const scrollerRef = useRef<HTMLUListElement>(null);
  const measuredHeightsRef = useRef<Map<number, number>>(new Map());
  const lastItemsRef = useRef<readonly UpstreamModel[] | null>(null);
  const lastWindowRef = useRef<VirtualWindow | null>(null);
  const scheduleSyncRef = useRef<(() => void) | null>(null);
  const [windowState, setWindowState] = useState<{
    items: readonly UpstreamModel[];
    window: VirtualWindow;
  } | null>(null);
  const totalCount = items.length;
  const isVirtualized = totalCount > ADDABLE_VIRTUAL_THRESHOLD;
  const showCheckboxes = totalCount > 1;

  const virtualWindow = isVirtualized
    ? windowState?.items === items
      ? windowState.window
      : computeMeasuredListWindow(
          0,
          ADDABLE_VIEWPORT_HEIGHT,
          totalCount,
          ADDABLE_ROW_HEIGHT,
          ADDABLE_OVERSCAN,
          EMPTY_HEIGHTS,
        )
    : null;

  useEffect(() => {
    if (!isVirtualized) {
      scheduleSyncRef.current = null;
      return;
    }
    const scroller = scrollerRef.current;
    if (!scroller) return;
    if (lastItemsRef.current !== items) {
      lastItemsRef.current = items;
      measuredHeightsRef.current.clear();
      lastWindowRef.current = null;
    }
    let rafId: number | null = null;
    const sync = () => {
      const viewportHeight = scroller.clientHeight || ADDABLE_VIEWPORT_HEIGHT;
      const rowEls = scroller.querySelectorAll<HTMLElement>("[data-virtual-index]");
      for (const el of rowEls) {
        const idx = Number(el.dataset.virtualIndex);
        if (!Number.isInteger(idx) || idx < 0 || idx >= totalCount) continue;
        const measured = Math.round(el.getBoundingClientRect().height || el.offsetHeight);
        if (measured > 0 && measuredHeightsRef.current.get(idx) !== measured) {
          measuredHeightsRef.current.set(idx, measured);
        }
      }
      const next = computeMeasuredListWindow(
        scroller.scrollTop,
        viewportHeight,
        totalCount,
        ADDABLE_ROW_HEIGHT,
        ADDABLE_OVERSCAN,
        measuredHeightsRef.current,
      );
      const prev = lastWindowRef.current;
      if (
        !prev ||
        next.startIndex !== prev.startIndex ||
        next.endIndex !== prev.endIndex ||
        next.topSpacer !== prev.topSpacer ||
        next.bottomSpacer !== prev.bottomSpacer
      ) {
        lastWindowRef.current = next;
        setWindowState({ items, window: next });
      }
    };
    const scheduleSync = () => {
      if (rafId !== null) return;
      rafId = requestAnimationFrame(() => {
        rafId = null;
        sync();
      });
    };
    scheduleSyncRef.current = scheduleSync;
    scheduleSync();
    scroller.addEventListener("scroll", scheduleSync, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(scheduleSync) : null;
    observer?.observe(scroller);
    return () => {
      scheduleSyncRef.current = null;
      if (rafId !== null) cancelAnimationFrame(rafId);
      scroller.removeEventListener("scroll", scheduleSync);
      observer?.disconnect();
    };
  }, [isVirtualized, totalCount, items]);

  const startOffset = virtualWindow?.startIndex ?? 0;
  const endOffset = virtualWindow?.endIndex ?? totalCount;

  useEffect(() => {
    if (!isVirtualized || startOffset >= endOffset) return;
    scheduleSyncRef.current?.();
  }, [isVirtualized, startOffset, endOffset]);

  const visibleItems = virtualWindow
    ? items.slice(virtualWindow.startIndex, virtualWindow.endIndex)
    : items;

  return (
    <ul
      ref={scrollerRef}
      className="max-h-64 overflow-y-auto border-y"
      aria-label={t("modelSync.addableTitle")}
    >
      {virtualWindow && virtualWindow.topSpacer > 0 ? (
        <li
          aria-hidden="true"
          data-slot="list-spacer"
          style={{ height: virtualWindow.topSpacer }}
        />
      ) : null}
      {visibleItems.map((m, i) => {
        const checked = selectedIds.has(m.id);
        return (
          <li
            key={m.id}
            data-virtual-index={isVirtualized ? startOffset + i : undefined}
            className="flex min-h-12 items-center justify-between gap-3 border-b px-3 py-1.5 last:border-b-0"
          >
            <div className="flex min-w-0 items-center gap-2.5">
              {showCheckboxes ? (
                <Checkbox
                  aria-label={m.id}
                  checked={checked}
                  onCheckedChange={(c) => onToggle(m.id, Boolean(c))}
                />
              ) : null}
              <div className="flex min-w-0 flex-col">
                <span className="truncate font-mono">{m.id}</span>
                {m.display_name || m.context_tokens ? (
                  <span className="truncate text-xs text-muted-foreground">
                    {[
                      m.display_name,
                      m.context_tokens
                        ? t("upstreamModels.context", {
                            tokens: formatNumber(m.context_tokens, language),
                          })
                        : "",
                    ]
                      .filter(Boolean)
                      .join(", ")}
                  </span>
                ) : null}
              </div>
            </div>
            <Button
              variant="ghost"
              size="sm"
              aria-label={t("modelSync.addModel", { model: m.id })}
              onClick={() => onAdd(m)}
            >
              <PlusIcon data-icon="inline-start" />
              {t("modelSync.add")}
            </Button>
          </li>
        );
      })}
      {virtualWindow && virtualWindow.bottomSpacer > 0 ? (
        <li
          aria-hidden="true"
          data-slot="list-spacer"
          style={{ height: virtualWindow.bottomSpacer }}
        />
      ) : null}
    </ul>
  );
}
