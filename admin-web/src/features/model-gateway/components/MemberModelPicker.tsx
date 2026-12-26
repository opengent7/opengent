import { useQueries, useQuery } from "@tanstack/react-query";
import { CheckIcon, PlusIcon, SearchIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import {
  allCatalogEntriesQuery,
  allGatewayProvidersQuery,
  type Protocol,
  type RouteMemberInput,
} from "~/features/model-gateway/api";
import { formatContextTokens } from "~/features/model-gateway/modelFamilies";

type MemberModelPickerProps = {
  tenant: string;
  existing: readonly RouteMemberInput[];
  disabled?: boolean;
  onAdd: (member: RouteMemberInput) => void;
};

type PickerOption = {
  key: string;
  providerId: string;
  providerName: string;
  backendModel: string;
  backendRouteRef: string;
  protocol: Protocol;
  contextTokens?: number;
  alreadyAdded: boolean;
};

const MAX_VISIBLE_MEMBER_OPTIONS = 60;

function createCatalogQueue() {
  const pending: Array<() => void> = [];
  let active = 0;
  return async <T,>(signal: AbortSignal, load: () => Promise<T>) => {
    if (active >= 4) await new Promise<void>((resolve) => pending.push(resolve));
    else active++;
    try {
      signal.throwIfAborted();
      return await load();
    } finally {
      const next = pending.shift();
      if (next) next();
      else active--;
    }
  };
}

export function MemberModelPicker({ tenant, existing, disabled, onAdd }: MemberModelPickerProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const [enqueue] = useState(createCatalogQueue);
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState("");
  const deferredSearch = useDeferredValue(search);

  const providersQuery = useQuery({
    ...allGatewayProvidersQuery(tenant),
    enabled: open,
  });

  const activeProviders = (providersQuery.data ?? []).filter((p) => p.status === "active");

  const catalogQueries = useQueries({
    queries: open ? activeProviders.map((p) => allCatalogEntriesQuery(tenant, p.id, enqueue)) : [],
  });

  const failures = [providersQuery, ...catalogQueries].filter((query) => query.isError);
  const loading = providersQuery.isPending || catalogQueries.some((q) => q.isPending);

  const options: PickerOption[] = [];
  if (open) {
    const existingKeys = new Set<string>();
    for (const m of existing) {
      existingKeys.add(
        [m.provider_id, m.backend_model, m.backend_route_ref ?? "", m.protocol].join("\u0000"),
      );
    }

    activeProviders.forEach((prov, idx) => {
      const entries = catalogQueries[idx]?.data ?? [];
      for (const entry of entries) {
        if (!entry.enabled) continue;
        for (const proto of entry.protocols as Protocol[]) {
          const key = [prov.id, entry.backend_model, entry.backend_route_ref ?? "", proto].join(
            "\u0000",
          );
          options.push({
            key,
            providerId: prov.id,
            providerName: prov.name,
            backendModel: entry.backend_model,
            backendRouteRef: entry.backend_route_ref ?? "",
            protocol: proto,
            contextTokens: entry.context_tokens ?? undefined,
            alreadyAdded: existingKeys.has(key),
          });
        }
      }
    });
  }

  const q = deferredSearch.trim().toLowerCase();
  const filtered = !q
    ? options
    : options.filter(
        (o) =>
          o.providerName.toLowerCase().includes(q) ||
          o.backendModel.toLowerCase().includes(q) ||
          o.protocol.toLowerCase().includes(q),
      );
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
        {failures.length > 0 ? (
          <div
            role="status"
            className="flex items-center justify-between gap-2 px-2 text-xs text-muted-foreground"
          >
            {t("routeEditor.catalogLoadFailed")}
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={failures.some((query) => query.isFetching)}
              onClick={() => {
                for (const query of failures) void query.refetch();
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
          ) : filtered.length === 0 && !failures.length ? (
            <p className="px-2 py-6 text-center text-xs text-muted-foreground">
              {t("routeEditor.noCatalogModels")}
            </p>
          ) : (
            <div className="flex flex-col gap-0.5">
              {visibleOptions.map((o) => {
                const ctx = formatContextTokens(o.contextTokens);
                return (
                  <button
                    key={o.key}
                    type="button"
                    disabled={o.alreadyAdded}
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
                      {o.alreadyAdded ? (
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
