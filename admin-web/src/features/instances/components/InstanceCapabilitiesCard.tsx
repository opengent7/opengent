import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RotateCcwIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchInput } from "~/components/SearchInput";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { instanceCapabilitiesQuery, instanceKeys } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatNumber } from "~/lib/format";

type Instance = components["schemas"]["Instance"];
type InstanceCapability = components["schemas"]["InstanceCapability"];

const INITIAL_VISIBLE_COUNT = 50;
const VISIBLE_STEP = 50;
const SEARCH_THRESHOLD = 20;
const EMPTY_CAPABILITIES: readonly InstanceCapability[] = [];

type IndexedCapability = { item: InstanceCapability; haystack: string };
type CapabilityIndexEntry = { lang: string; entries: IndexedCapability[] };

const capabilityIndexCache = new WeakMap<readonly InstanceCapability[], CapabilityIndexEntry>();

function getIndexedCapabilities(
  items: readonly InstanceCapability[],
  lang: string,
  t: (key: never) => string,
): IndexedCapability[] {
  const cached = capabilityIndexCache.get(items);
  if (cached && cached.lang === lang) return cached.entries;
  const typeLabels = new Map<string, string>();
  const sourceLabels = new Map<string, string>();
  const modeLabels = new Map<string, string>();
  const entries: IndexedCapability[] = new Array(items.length);
  for (let i = 0; i < items.length; i++) {
    const item = items[i]!;
    let typeLabel = typeLabels.get(item.capability_type);
    if (typeLabel === undefined) {
      typeLabel = t(`instances:capabilities.types.${item.capability_type}` as never).toLowerCase();
      typeLabels.set(item.capability_type, typeLabel);
    }
    let sourceLabel = sourceLabels.get(item.source);
    if (sourceLabel === undefined) {
      sourceLabel = t(`instances:capabilities.sources.${item.source}` as never).toLowerCase();
      sourceLabels.set(item.source, sourceLabel);
    }
    let modeLabel = modeLabels.get(item.mode);
    if (modeLabel === undefined) {
      modeLabel = t(`instances:capabilities.modes.${item.mode}` as never).toLowerCase();
      modeLabels.set(item.mode, modeLabel);
    }
    entries[i] = {
      item,
      haystack:
        `${item.name} ${item.capability_id} ${item.capability_type}`.toLowerCase() +
        ` ${typeLabel} ${sourceLabel} ${modeLabel}`,
    };
  }
  capabilityIndexCache.set(items, { lang, entries });
  return entries;
}

type InstanceCapabilitiesCardProps = {
  tenant: string;
  instance: Instance;
  isOwner: boolean;
};

export function InstanceCapabilitiesCard({
  tenant,
  instance,
  isOwner,
}: InstanceCapabilitiesCardProps) {
  const { t, i18n } = useTranslation(["instances", "common"]);
  const queryClient = useQueryClient();
  const [listState, setListState] = useState<{
    instanceId: string;
    searchText: string;
    visibleCount: number;
  }>(() => ({
    instanceId: instance.id,
    searchText: "",
    visibleCount: INITIAL_VISIBLE_COUNT,
  }));
  const searchText = listState.instanceId === instance.id ? listState.searchText : "";
  const visibleCount =
    listState.instanceId === instance.id ? listState.visibleCount : INITIAL_VISIBLE_COUNT;
  const deferredSearch = useDeferredValue(searchText);
  const query = useQuery({
    ...instanceCapabilitiesQuery(tenant, instance.id),
    enabled: isOwner,
    retry: false,
  });

  const update = useApiMutation({
    mutationFn: (item: {
      capability_type: InstanceCapability["capability_type"];
      capability_id: string;
      enabled?: boolean;
    }) =>
      api.capabilities.setInstance({
        path: { instance: instance.id },
        headers: { "X-OpenGent-Tenant": tenant },
        body: { items: [item] },
      }),
    onSuccess: (next) => {
      queryClient.setQueryData(instanceCapabilitiesQuery(tenant, instance.id).queryKey, next);
      void queryClient.invalidateQueries({
        queryKey: instanceKeys.detail(tenant, instance.id),
        exact: true,
      });
    },
    success: t("capabilities.updated"),
  });

  if (!isOwner) return null;

  const items = query.data?.items ?? EMPTY_CAPABILITIES;
  const showSearch = items.length > SEARCH_THRESHOLD;
  const needle = showSearch ? deferredSearch.trim().toLowerCase() : "";
  const lang = i18n.resolvedLanguage ?? i18n.language;
  let filteredItems: readonly InstanceCapability[];
  if (!needle) {
    filteredItems = items;
  } else {
    const indexed = getIndexedCapabilities(items, lang, t);
    const matched: InstanceCapability[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(needle)) matched.push(entry.item);
    }
    filteredItems = matched;
  }
  const visibleItems = filteredItems.slice(0, visibleCount);
  const hasMore = filteredItems.length > visibleItems.length;

  const handleSearchChange = (next: string) =>
    setListState({
      instanceId: instance.id,
      searchText: next,
      visibleCount: INITIAL_VISIBLE_COUNT,
    });

  return (
    <Card>
      <CardHeader className="border-b">
        <CardTitle className="flex flex-wrap items-center gap-2">
          <span>{t("instances:capabilities.title")}</span>
          {query.data?.managed_only ? (
            <Badge variant="secondary">{t("instances:capabilities.managedOnly")}</Badge>
          ) : null}
        </CardTitle>
        <CardDescription>
          {query.data?.managed_only
            ? t("instances:capabilities.managedOnlyDescription")
            : t("instances:capabilities.description")}
        </CardDescription>
        {instance.capability_sync_revision !== undefined &&
        instance.capability_sync_revision > 0 ? (
          <CardAction>
            <Badge variant="outline" className="font-mono text-xs tabular-nums">
              {t("instances:capabilities.syncRevision", {
                rev: instance.capability_sync_revision,
              })}
            </Badge>
          </CardAction>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {query.isPending ? (
          <div className="flex flex-col gap-2">
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
          </div>
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : items.length === 0 ? (
          <p className="text-xs text-muted-foreground">{t("instances:capabilities.empty")}</p>
        ) : (
          <>
            {showSearch ? (
              <SearchInput
                value={searchText}
                onChange={handleSearchChange}
                placeholder={t("instances:capabilities.searchPlaceholder")}
                className="w-full sm:w-64"
              />
            ) : null}
            {filteredItems.length === 0 ? (
              <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                <span>{t("common:table.noMatch")}</span>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  onClick={() => handleSearchChange("")}
                >
                  {t("common:actions.clear")}
                </Button>
              </div>
            ) : (
              <>
                <ul className="divide-y" aria-label={t("instances:capabilities.title")}>
                  {visibleItems.map((item) => (
                    <li
                      key={`${item.capability_type}:${item.capability_id}`}
                      className="flex flex-wrap items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                    >
                      <div className="flex min-w-0 flex-col gap-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Badge variant="outline" className="text-xs">
                            {t(`instances:capabilities.types.${item.capability_type}`)}
                          </Badge>
                          <span className="text-sm font-medium">{item.name}</span>
                          <Badge variant="secondary" className="text-xs">
                            {t(`instances:capabilities.sources.${item.source}`)}
                          </Badge>
                          <Badge variant="outline" className="text-xs">
                            {t(`instances:capabilities.modes.${item.mode}`)}
                          </Badge>
                          <span className="font-mono text-xs text-muted-foreground tabular-nums">
                            {t("instances:capabilities.version", { version: item.version })}
                          </span>
                        </div>
                      </div>
                      <div className="flex items-center gap-2">
                        {item.member_set ? (
                          <Button
                            type="button"
                            variant="ghost"
                            size="xs"
                            disabled={update.isPending}
                            onClick={() =>
                              update.mutate({
                                capability_type: item.capability_type,
                                capability_id: item.capability_id,
                              })
                            }
                          >
                            <RotateCcwIcon data-icon="inline-start" />
                            {t("instances:capabilities.resetDefault")}
                          </Button>
                        ) : null}
                        <Switch
                          aria-label={t("instances:capabilities.toggle", { name: item.name })}
                          checked={item.enabled}
                          disabled={update.isPending}
                          onCheckedChange={(checked) =>
                            update.mutate({
                              capability_type: item.capability_type,
                              capability_id: item.capability_id,
                              enabled: checked,
                            })
                          }
                        />
                      </div>
                    </li>
                  ))}
                </ul>
                {hasMore ? (
                  <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-3 text-xs text-muted-foreground">
                    <span className="tabular-nums">
                      {t("common:table.showingOf", {
                        shown: formatNumber(visibleItems.length),
                        total: formatNumber(filteredItems.length),
                      })}
                    </span>
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      onClick={() =>
                        setListState({
                          instanceId: instance.id,
                          searchText,
                          visibleCount: visibleCount + VISIBLE_STEP,
                        })
                      }
                    >
                      {t("common:actions.showMore")}
                    </Button>
                  </div>
                ) : null}
              </>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}
