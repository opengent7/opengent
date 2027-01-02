import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronLeftIcon, ChevronRightIcon, SearchIcon, XIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { useCan } from "~/features/access/useCan";
import {
  normalizeTarget,
  sandboxDriversQuery,
  targetsQuery,
  useAllNodes,
} from "~/features/machines/api";
import { NodesTable } from "~/features/machines/components/NodesTable";
import { isReadOnlyPool } from "~/features/machines/pool";
import { enabledSandboxCapabilities } from "~/features/machines/sandboxCapabilities";

type Target = components["schemas"]["Target"];
type SandboxDriver = components["schemas"]["SandboxDriver"];

const SANDBOX_PAGE_SIZE = 25;
const EMPTY_DRIVERS: readonly SandboxDriver[] = [];
const EMPTY_TARGETS: readonly Target[] = [];

function selectNormalizedTargets<T extends { items: Target[] }>(data: T) {
  return { ...data, items: data.items.map(normalizeTarget) };
}

const sandboxListCache = new WeakMap<readonly Target[], Map<string, readonly Target[]>>();

function getSandboxTargets(
  items: readonly Target[] | undefined,
  tenant: string,
): readonly Target[] {
  if (!items || items.length === 0) return EMPTY_TARGETS;
  let byTenant = sandboxListCache.get(items);
  if (!byTenant) {
    byTenant = new Map();
    sandboxListCache.set(items, byTenant);
  }
  let cached = byTenant.get(tenant);
  if (!cached) {
    cached = items.filter((x) => !isReadOnlyPool(x, tenant) && x.type === "sandbox");
    byTenant.set(tenant, cached);
  }
  return cached;
}

function sandboxDriversKey(drivers: readonly SandboxDriver[]): string {
  if (drivers.length === 0) return "";
  const parts: string[] = [];
  for (const d of drivers) {
    parts.push(`${d.driver}\0${d.display_name ?? ""}`);
  }
  return parts.join("\x1f");
}

type IndexedSandbox = { target: Target; haystack: string };
type SandboxIndexCacheEntry = {
  lang: string;
  driversKey: string;
  entries: IndexedSandbox[];
};

const sandboxIndexCache = new WeakMap<readonly Target[], SandboxIndexCacheEntry>();

function getIndexedSandboxes(
  items: readonly Target[],
  driversKey: string,
  lang: string,
  driverName: (driver: string) => string,
): IndexedSandbox[] {
  const cached = sandboxIndexCache.get(items);
  if (cached && cached.lang === lang && cached.driversKey === driversKey) {
    return cached.entries;
  }
  const entries = items.map((target) => {
    const sb = target.sandbox;
    return {
      target,
      haystack: [target.name, target.id, target.status, sb?.driver, sb ? driverName(sb.driver) : ""]
        .filter(Boolean)
        .join(" ")
        .toLowerCase(),
    };
  });
  sandboxIndexCache.set(items, { lang, driversKey, entries });
  return entries;
}

type NodesPageProps = { tenant: string };

export function NodesPage({ tenant }: NodesPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("items.nodes")} />
      <NodesTableSection tenant={tenant} />
      <ManagedSandboxesCard tenant={tenant} />
    </div>
  );
}

function NodesTableSection({ tenant }: { tenant: string }) {
  const { t } = useTranslation("machines");
  const targets = useQuery({ ...targetsQuery(tenant), select: selectNormalizedTargets });
  const ownTargets = targets.data?.items.filter((x) => !isReadOnlyPool(x, tenant));
  const all = useAllNodes(tenant, ownTargets, { poll: true });

  return (
    <NodesTable
      tenant={tenant}
      showTarget
      nodes={targets.data ? all.nodes : undefined}
      isPending={targets.isPending || all.isPending}
      error={targets.error ?? all.error}
      onRetry={() => {
        void targets.refetch();
        all.refetch();
      }}
      empty={{
        title: t("emptyNodes.title"),
        description: t("emptyNodes.allDescription"),
      }}
    />
  );
}

function ManagedSandboxesCard({ tenant }: { tenant: string }) {
  const { t, i18n } = useTranslation(["machines", "common"]);
  const canViewInstances = useCan("instances.view");
  const targets = useQuery({ ...targetsQuery(tenant), select: selectNormalizedTargets });
  const sandboxTargets = getSandboxTargets(targets.data?.items, tenant);
  const driversQuery = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: sandboxTargets.length > 0,
    retry: false,
  });
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const [page, setPage] = useState(0);
  const [prevSearchScope, setPrevSearchScope] = useState("");

  if (sandboxTargets.length === 0) return null;

  const driverItems = driversQuery.data?.items ?? EMPTY_DRIVERS;
  const driverNameByKey = new Map<string, string>();
  for (const d of driverItems) {
    const trimmed = d.display_name?.trim();
    if (trimmed) driverNameByKey.set(d.driver, trimmed);
  }
  const driverName = (driver: string) => {
    const mapped = driverNameByKey.get(driver);
    if (mapped) return mapped;
    return i18n.exists(`machines:sandbox.drivers.${driver}`)
      ? t(`machines:sandbox.drivers.${driver}` as never)
      : driver;
  };

  const needle = deferredSearch.trim().toLowerCase();
  const urgentNeedle = searchText.trim().toLowerCase();
  if (prevSearchScope !== urgentNeedle) {
    setPrevSearchScope(urgentNeedle);
    if (page !== 0) setPage(0);
  }

  let filteredSandboxes: readonly Target[];
  if (!needle) {
    filteredSandboxes = sandboxTargets;
  } else {
    const indexed = getIndexedSandboxes(
      sandboxTargets,
      sandboxDriversKey(driverItems),
      i18n.language,
      driverName,
    );
    const matched: Target[] = [];
    for (const entry of indexed) {
      if (entry.haystack.includes(needle)) matched.push(entry.target);
    }
    filteredSandboxes = matched;
  }

  const totalPages = Math.max(1, Math.ceil(filteredSandboxes.length / SANDBOX_PAGE_SIZE));
  const currentPage = Math.min(prevSearchScope === urgentNeedle ? page : 0, totalPages - 1);
  const startIndex = currentPage * SANDBOX_PAGE_SIZE;
  const visibleTargets =
    filteredSandboxes.length > SANDBOX_PAGE_SIZE
      ? filteredSandboxes.slice(startIndex, startIndex + SANDBOX_PAGE_SIZE)
      : filteredSandboxes;
  const showControls = sandboxTargets.length > SANDBOX_PAGE_SIZE || Boolean(searchText);

  return (
    <Card>
      <CardHeader className="border-b">
        <CardTitle>{t("machines:managedSandboxes.title")}</CardTitle>
        <CardDescription>{t("machines:managedSandboxes.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {showControls ? (
          <InputGroup className="max-w-sm">
            <InputGroupInput
              placeholder={t("machines:searchTargetsPlaceholder")}
              aria-label={t("machines:searchTargetsPlaceholder")}
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
            />
            <InputGroupAddon>
              <SearchIcon />
            </InputGroupAddon>
            {searchText ? (
              <InputGroupAddon align="inline-end">
                <InputGroupButton
                  size="icon-xs"
                  aria-label={t("common:actions.clear")}
                  onClick={() => setSearchText("")}
                >
                  <XIcon />
                </InputGroupButton>
              </InputGroupAddon>
            ) : null}
          </InputGroup>
        ) : null}
        {visibleTargets.length === 0 ? (
          <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed p-4">
            <p className="text-xs text-muted-foreground">{t("common:table.noMatch")}</p>
            {searchText ? (
              <Button type="button" variant="outline" size="sm" onClick={() => setSearchText("")}>
                {t("common:actions.clear")}
              </Button>
            ) : null}
          </div>
        ) : (
          <ul className="divide-y text-xs">
            {visibleTargets.map((target) => {
              const sb = target.sandbox;
              const caps = enabledSandboxCapabilities(sb?.capabilities);
              return (
                <li
                  key={target.id}
                  className="flex flex-wrap items-center justify-between gap-3 py-2.5 first:pt-0 last:pb-0"
                >
                  <div className="flex min-w-0 flex-col gap-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Link
                        to="/t/$tenantSlug/targets/$targetId"
                        params={{ tenantSlug: tenant, targetId: target.id }}
                        className="font-medium hover:underline"
                      >
                        {target.name}
                      </Link>
                      <StatusBadge kind="target" status={target.status} />
                      {sb ? <Badge variant="secondary">{driverName(sb.driver)}</Badge> : null}
                      {sb ? (
                        <Badge variant="outline">
                          {t(`machines:sandbox.hostings.${sb.hosting}`)}
                        </Badge>
                      ) : null}
                    </div>
                    {sb ? (
                      <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
                        <span className="tabular-nums">
                          {t("machines:sandbox.concurrency")}:{" "}
                          {t("machines:sandbox.concurrencyValue", {
                            running: sb.running_instances,
                            max: sb.max_concurrency,
                          })}
                        </span>
                        {caps.map((flag) => (
                          <Badge key={flag} variant="outline">
                            {t(`machines:sandbox.capabilities.${flag}`)}
                          </Badge>
                        ))}
                      </div>
                    ) : null}
                  </div>
                  {canViewInstances ? (
                    <Button
                      variant="outline"
                      size="sm"
                      nativeButton={false}
                      render={
                        <Link
                          to="/t/$tenantSlug/instances"
                          params={{ tenantSlug: tenant }}
                          search={{ target: target.id }}
                        />
                      }
                    >
                      {t("machines:actions.viewInstances")}
                    </Button>
                  ) : null}
                </li>
              );
            })}
          </ul>
        )}
        {totalPages > 1 ? (
          <div className="flex flex-wrap items-center justify-between gap-2 border-t pt-3">
            <span className="text-xs text-muted-foreground tabular-nums">
              {t("common:table.showingOf", {
                shown: visibleTargets.length,
                total: filteredSandboxes.length,
              })}{" "}
              ({currentPage + 1} / {totalPages})
            </span>
            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={currentPage === 0}
                onClick={() => setPage(currentPage - 1)}
              >
                <ChevronLeftIcon data-icon="inline-start" />
                {t("common:table.prev")}
              </Button>
              <Button
                type="button"
                variant="outline"
                size="sm"
                disabled={currentPage >= totalPages - 1}
                onClick={() => setPage(currentPage + 1)}
              >
                {t("common:table.next")}
                <ChevronRightIcon data-icon="inline-end" />
              </Button>
            </div>
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}
