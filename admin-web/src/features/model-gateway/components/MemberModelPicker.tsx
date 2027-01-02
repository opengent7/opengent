import { collect } from "@opengent/sdk";
import { queryOptions, useQueries, useQuery, type UseQueryResult } from "@tanstack/react-query";
import { CheckIcon, PlusIcon, SearchIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import {
  allGatewayProvidersQuery,
  type CatalogEntry,
  type GatewayProvider,
  modelGatewayKeys,
  type Protocol,
  type RouteMemberInput,
} from "~/features/model-gateway/api";
import { formatContextTokens } from "~/features/model-gateway/modelFamilies";

type MemberModelPickerProps = {
  tenant: string;
  existing: readonly RouteMemberInput[];
  disabled?: boolean;
  defaultOpen?: boolean;
  onAdd: (member: RouteMemberInput) => void;
};

type CatalogPage = Awaited<ReturnType<typeof api.modelGateway.listModelCatalogEntries>>;

type RestTarget = {
  providerId: string;
  startToken: string;
};

export type BasePickerOption = {
  key: string;
  providerId: string;
  providerName: string;
  backendModel: string;
  backendRouteRef: string;
  protocol: Protocol;
  contextTokens?: number;
  searchText: string;
};

export type CatalogQueue = <T>(signal: AbortSignal, load: () => Promise<T>) => Promise<T>;

const MAX_VISIBLE_MEMBER_OPTIONS = 60;
const CATALOG_QUEUE_CONCURRENCY = 4;
const PICKER_CATALOG_PAGE_SIZE = 200;
export const EAGER_PROVIDER_LIMIT = 8;

const EMPTY_PROVIDERS: GatewayProvider[] = [];
const EMPTY_REST_TARGETS: RestTarget[] = [];
const EMPTY_OPTIONS: BasePickerOption[] = [];

function toAbortError(signal: AbortSignal): unknown {
  return signal.reason ?? new DOMException("Aborted", "AbortError");
}

export function createCatalogQueue(maxConcurrent = CATALOG_QUEUE_CONCURRENCY): CatalogQueue {
  type Waiter = {
    resolve: () => void;
    reject: (reason: unknown) => void;
    cleanup: () => void;
  };
  const pending: Waiter[] = [];
  let active = 0;

  const releaseSlot = () => {
    const next = pending.shift();
    if (next) {
      next.cleanup();
      next.resolve();
    } else {
      active -= 1;
    }
  };

  return async <T,>(signal: AbortSignal, load: () => Promise<T>): Promise<T> => {
    if (signal.aborted) {
      throw toAbortError(signal);
    }
    if (active >= maxConcurrent) {
      await new Promise<void>((resolve, reject) => {
        const waiter: Waiter = {
          resolve,
          reject,
          cleanup: () => signal.removeEventListener("abort", onAbort),
        };
        const onAbort = () => {
          const idx = pending.indexOf(waiter);
          if (idx >= 0) pending.splice(idx, 1);
          waiter.cleanup();
          reject(toAbortError(signal));
        };
        pending.push(waiter);
        signal.addEventListener("abort", onAbort, { once: true });
      });
    } else {
      active += 1;
    }
    try {
      if (signal.aborted) {
        throw toAbortError(signal);
      }
      return await load();
    } finally {
      releaseSlot();
    }
  };
}

function pickerFirstPageCatalogQuery(tenant: string, providerId: string, enqueue: CatalogQueue) {
  return queryOptions({
    queryKey: [...modelGatewayKeys.models(tenant, providerId), "picker-page-1"],
    queryFn: ({ signal }) =>
      enqueue(signal, () =>
        api.modelGateway.listModelCatalogEntries({
          headers: { "X-OpenGent-Tenant": tenant },
          path: { provider: providerId },
          query: { page_size: PICKER_CATALOG_PAGE_SIZE },
          signal,
        }),
      ),
  });
}

function pickerRemainingPagesCatalogQuery(
  tenant: string,
  providerId: string,
  startToken: string,
  enqueue: CatalogQueue,
) {
  return queryOptions({
    queryKey: [...modelGatewayKeys.models(tenant, providerId), "picker-rest", startToken],
    queryFn: ({ signal }) =>
      enqueue(signal, () =>
        collect((page_token) =>
          api.modelGateway.listModelCatalogEntries({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { provider: providerId },
            query: { page_size: PICKER_CATALOG_PAGE_SIZE, page_token: page_token ?? startToken },
            signal,
          }),
        ),
      ),
  });
}

function combineFirstPages(results: UseQueryResult<CatalogPage, Error>[]) {
  return {
    pages: results.map((q) => q.data),
    isPending: results.some((q) => q.isPending),
    failedQueries: results.filter((q) => q.isError),
  };
}

function combineRestPages(results: UseQueryResult<CatalogEntry[], Error>[]) {
  return {
    entries: results.map((q) => q.data),
    isPending: results.some((q) => q.isPending),
    failedQueries: results.filter((q) => q.isError),
  };
}

function usePickerProviders(tenant: string, open: boolean, selectedProviderId: string) {
  const providersQuery = useQuery({
    ...allGatewayProvidersQuery(tenant),
    enabled: open,
  });
  const data = providersQuery.data;
  const activeProviders =
    data && data.length > 0 ? data.filter((p) => p.status === "active") : EMPTY_PROVIDERS;
  const providerScoped = activeProviders.length > EAGER_PROVIDER_LIMIT;
  const effectiveProviderId = providerScoped
    ? activeProviders.some((p) => p.id === selectedProviderId)
      ? selectedProviderId
      : (activeProviders[0]?.id ?? "")
    : "";
  const targetProviders =
    !open || activeProviders.length === 0
      ? EMPTY_PROVIDERS
      : providerScoped
        ? activeProviders.filter((p) => p.id === effectiveProviderId)
        : activeProviders;

  return {
    providersQuery,
    activeProviders,
    providerScoped,
    effectiveProviderId,
    targetProviders,
  };
}

function useFirstCatalogPages(
  tenant: string,
  targetProviders: readonly GatewayProvider[],
  open: boolean,
  hasSearch: boolean,
  enqueue: CatalogQueue,
) {
  const firstPages = useQueries({
    queries: targetProviders.map((p) => pickerFirstPageCatalogQuery(tenant, p.id, enqueue)),
    combine: combineFirstPages,
  });
  const pages = firstPages.pages;
  const hasMorePages = pages.some((page) => Boolean(page?.next_page_token));
  const firstPageHasEnabled = pages.some((page) => page?.items.some((entry) => entry.enabled));
  const loadRemainingPages =
    open && hasMorePages && (hasSearch || (!firstPages.isPending && !firstPageHasEnabled));
  const restTargets = loadRemainingPages
    ? targetProviders.flatMap((p, idx) => {
        const token = pages[idx]?.next_page_token;
        return token ? [{ providerId: p.id, startToken: token }] : [];
      })
    : EMPTY_REST_TARGETS;

  return { firstPages, restTargets };
}

function useCatalogOptions(
  tenant: string,
  open: boolean,
  targetProviders: readonly GatewayProvider[],
  firstPageList: readonly (CatalogPage | undefined)[],
  restTargets: readonly RestTarget[],
  enqueue: CatalogQueue,
) {
  const restPages = useQueries({
    queries: restTargets.map((target) =>
      pickerRemainingPagesCatalogQuery(tenant, target.providerId, target.startToken, enqueue),
    ),
    combine: combineRestPages,
  });
  const restEntryList = restPages.entries;
  const baseOptions: BasePickerOption[] =
    !open || targetProviders.length === 0
      ? EMPTY_OPTIONS
      : targetProviders.flatMap((prov, idx) => {
          const firstItems = firstPageList[idx]?.items ?? [];
          const restIdx = restTargets.findIndex((rt) => rt.providerId === prov.id);
          const extraItems = restIdx >= 0 ? restEntryList[restIdx] : undefined;
          const entries =
            extraItems && extraItems.length > 0 ? firstItems.concat(extraItems) : firstItems;
          const provNameLower = prov.name.toLowerCase();
          return entries.flatMap((entry) => {
            if (!entry.enabled) return [];
            const routeRef = entry.backend_route_ref ?? "";
            const modelLower = entry.backend_model.toLowerCase();
            return (entry.protocols as Protocol[]).map((proto) => ({
              key: `${prov.id}\u0000${entry.backend_model}\u0000${routeRef}\u0000${proto}`,
              providerId: prov.id,
              providerName: prov.name,
              backendModel: entry.backend_model,
              backendRouteRef: routeRef,
              protocol: proto,
              contextTokens: entry.context_tokens ?? undefined,
              searchText: `${provNameLower}\u0000${modelLower}\u0000${proto.toLowerCase()}`,
            }));
          });
        });

  return { restPages, baseOptions };
}

export function MemberModelPicker({
  tenant,
  existing,
  disabled,
  defaultOpen = false,
  onAdd,
}: MemberModelPickerProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [enqueue] = useState(() => createCatalogQueue());
  const [open, setOpen] = useState(defaultOpen);
  const [search, setSearch] = useState("");
  const [selectedProviderId, setSelectedProviderId] = useState("");
  const deferredSearch = useDeferredValue(search);
  const trimmedSearch = deferredSearch.trim();

  const { providersQuery, activeProviders, providerScoped, effectiveProviderId, targetProviders } =
    usePickerProviders(tenant, open, selectedProviderId);

  const { firstPages, restTargets } = useFirstCatalogPages(
    tenant,
    targetProviders,
    open,
    trimmedSearch.length > 0,
    enqueue,
  );

  const { restPages, baseOptions } = useCatalogOptions(
    tenant,
    open,
    targetProviders,
    firstPages.pages,
    restTargets,
    enqueue,
  );

  const failedCatalogQueries = [...firstPages.failedQueries, ...restPages.failedQueries];
  const hasFailure = providersQuery.isError || failedCatalogQueries.length > 0;
  const retryPending =
    (providersQuery.isError && providersQuery.isFetching) ||
    failedCatalogQueries.some((query) => query.isFetching);
  const loading = providersQuery.isPending || firstPages.isPending || restPages.isPending;

  const existingKeys = new Set(
    existing.map(
      (m) =>
        `${m.provider_id}\u0000${m.backend_model}\u0000${m.backend_route_ref ?? ""}\u0000${m.protocol}`,
    ),
  );

  const q = trimmedSearch.toLowerCase();
  const filtered = !q ? baseOptions : baseOptions.filter((o) => o.searchText.includes(q));
  const visibleOptions =
    filtered.length > MAX_VISIBLE_MEMBER_OPTIONS
      ? filtered.slice(0, MAX_VISIBLE_MEMBER_OPTIONS)
      : filtered;

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button type="button" variant="outline" size="sm" disabled={disabled}>
            <PlusIcon data-icon="inline-start" />
            {t("members.add")}
          </Button>
        }
      />
      <PopoverContent align="start" className="w-96 gap-2 p-2.5">
        {providerScoped ? (
          <select
            aria-label={t("members.selectProvider")}
            className="h-8 w-full rounded-md border border-input bg-background px-2 text-xs text-foreground outline-none focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/40"
            value={effectiveProviderId}
            onChange={(e) => setSelectedProviderId(e.target.value)}
          >
            {activeProviders.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
          </select>
        ) : null}
        <div className="relative">
          <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            autoFocus
            className="h-8 pl-8 text-xs"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t("routeEditor.addMemberPlaceholder")}
          />
        </div>
        {hasFailure ? (
          <div
            role="status"
            className="flex items-center justify-between gap-2 px-2 text-xs text-muted-foreground"
          >
            {t("routeEditor.catalogLoadFailed")}
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={retryPending}
              onClick={() => {
                if (providersQuery.isError) void providersQuery.refetch();
                for (const query of failedCatalogQueries) void query.refetch();
              }}
            >
              {t("common:actions.retry")}
            </Button>
          </div>
        ) : null}
        <div className="max-h-64 overflow-y-auto">
          {loading && filtered.length === 0 ? (
            <div className="flex items-center justify-center py-6 text-muted-foreground">
              <Spinner />
            </div>
          ) : filtered.length === 0 && !hasFailure ? (
            <p className="px-2 py-6 text-center text-xs text-muted-foreground">
              {t("routeEditor.noCatalogModels")}
            </p>
          ) : (
            <div className="flex flex-col gap-0.5">
              {visibleOptions.map((o) => {
                const alreadyAdded = existingKeys.has(o.key);
                const ctx = formatContextTokens(o.contextTokens);
                return (
                  <button
                    key={o.key}
                    type="button"
                    disabled={alreadyAdded}
                    onClick={() => {
                      onAdd({
                        provider_id: o.providerId,
                        backend_model: o.backendModel,
                        backend_route_ref: o.backendRouteRef || undefined,
                        protocol: o.protocol,
                        weight: 1,
                        enabled: true,
                      });
                    }}
                    className="flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors hover:bg-muted disabled:cursor-not-allowed disabled:opacity-45"
                  >
                    <div className="flex min-w-0 items-center gap-2">
                      {alreadyAdded ? (
                        <CheckIcon className="size-3.5 shrink-0 text-primary" />
                      ) : null}
                      <div className="flex min-w-0 flex-col">
                        <span className="truncate font-mono font-medium">{o.backendModel}</span>
                        <span className="truncate text-xs text-muted-foreground">
                          {o.providerName}
                          {o.backendRouteRef ? ` / ${o.backendRouteRef}` : ""}
                        </span>
                      </div>
                    </div>
                    <div className="flex shrink-0 items-center gap-1">
                      {ctx ? (
                        <Badge variant="outline" className="h-4 px-1 text-xs tabular-nums">
                          {ctx}
                        </Badge>
                      ) : null}
                      <Badge variant="secondary" className="h-4 px-1.5 text-xs">
                        {o.protocol}
                      </Badge>
                    </div>
                  </button>
                );
              })}
              {filtered.length > visibleOptions.length ? (
                <p className="px-2 py-1.5 text-xs text-muted-foreground">
                  {t("common:search.refineCount", {
                    count: visibleOptions.length,
                    total: filtered.length,
                  })}
                </p>
              ) : null}
            </div>
          )}
        </div>
        <div className="flex items-center justify-between border-t pt-2">
          <span className="text-xs text-muted-foreground">{t("routeEditor.pickerMultiHint")}</span>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="h-7 px-2 text-xs"
            onClick={() => {
              setOpen(false);
              setSearch("");
            }}
          >
            {t("routeEditor.pickerDone")}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}
