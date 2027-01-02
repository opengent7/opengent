import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  PencilIcon,
  PlusIcon,
  SearchIcon,
  ServerIcon,
  Trash2Icon,
  TriangleAlertIcon,
} from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { PageHeader } from "~/components/PageHeader";
import { SearchInput } from "~/components/SearchInput";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { instanceClassesQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  nodeMutationFilters,
  normalizeTarget,
  sandboxDriversQuery,
  targetsQuery,
  tenantHeaders,
} from "~/features/machines/api";
import { PoolBadge } from "~/features/machines/components/PoolBadge";
import { TrustedHostBadge } from "~/features/machines/components/TrustedHostBadge";
import { isPoolTenant, isReadOnlyPool } from "~/features/machines/pool";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type SandboxDriver = components["schemas"]["SandboxDriver"];
type TargetsSearch = {
  q?: string;
  type?: string;
  driver?: string;
};

const MAX_VISIBLE_PROJECT_BADGES = 3;
const MAX_VISIBLE_LABEL_BADGES = 3;
const MAX_OVERFLOW_TITLE_ITEMS = 20;
const EMPTY_DRIVERS: readonly SandboxDriver[] = [];

function selectNormalizedTargets<T extends { items: Target[] }>(data: T) {
  return { ...data, items: data.items.map(normalizeTarget) };
}

function sandboxDriversKey(drivers: readonly SandboxDriver[]): string {
  if (drivers.length === 0) return "";
  const parts: string[] = [];
  for (const d of drivers) {
    parts.push(`${d.driver}\0${d.display_name ?? ""}`);
  }
  return parts.join("\x1f");
}

type IndexedTarget = { target: Target; haystack: string };
type TargetIndexCacheEntry = {
  lang: string;
  driversKey: string;
  entries: IndexedTarget[];
};
type TargetListSummary = {
  tenant: string;
  hasSandboxTargets: boolean;
  needsProjectNames: boolean;
  targetDriverKeys: string[];
  presentTypes: Target["type"][];
};

const targetIndexCache = new WeakMap<readonly Target[], TargetIndexCacheEntry>();
const targetSummaryCache = new WeakMap<readonly Target[], TargetListSummary>();

function getTargetListSummary(items: readonly Target[], tenant: string): TargetListSummary {
  const cached = targetSummaryCache.get(items);
  if (cached && cached.tenant === tenant) return cached;
  let hasSandboxTargets = false;
  let needsProjectNames = false;
  const driverSet = new Set<string>();
  const typeSet = new Set<Target["type"]>();
  for (const item of items) {
    typeSet.add(item.type);
    if (item.type === "sandbox") hasSandboxTargets = true;
    if (item.sandbox?.driver) driverSet.add(item.sandbox.driver);
    if (
      !needsProjectNames &&
      !isReadOnlyPool(item, tenant) &&
      (item.visibility === "projects" || item.project_ids.length > 0)
    ) {
      needsProjectNames = true;
    }
  }
  const summary: TargetListSummary = {
    tenant,
    hasSandboxTargets,
    needsProjectNames,
    targetDriverKeys: Array.from(driverSet),
    presentTypes: Array.from(typeSet),
  };
  targetSummaryCache.set(items, summary);
  return summary;
}

function buildDriverNameMap(drivers?: readonly SandboxDriver[]): Map<string, string> {
  const map = new Map<string, string>();
  if (!drivers) return map;
  for (const d of drivers) {
    const trimmed = d.display_name?.trim();
    if (trimmed) map.set(d.driver, trimmed);
  }
  return map;
}

function getIndexedTargets(
  items: readonly Target[],
  driversKey: string,
  lang: string,
  typeLabels: Readonly<Record<string, string>>,
  resolveDriver: (driver: string) => string,
): IndexedTarget[] {
  const cached = targetIndexCache.get(items);
  if (cached && cached.lang === lang && cached.driversKey === driversKey) {
    return cached.entries;
  }
  const driverLabelCache = new Map<string, string>();
  const entries = items.map((item) => {
    let labelStr = "";
    const labels = item.labels;
    if (labels) {
      const parts: string[] = [];
      for (const [k, v] of Object.entries(labels)) {
        parts.push(`${k}=${String(v)}`);
      }
      labelStr = parts.join(" ");
    }
    const driverKey = item.sandbox?.driver;
    let resolvedDriver: string | undefined;
    if (driverKey) {
      resolvedDriver = driverLabelCache.get(driverKey);
      if (resolvedDriver === undefined) {
        resolvedDriver = resolveDriver(driverKey);
        driverLabelCache.set(driverKey, resolvedDriver);
      }
    }
    return {
      target: item,
      haystack: [
        item.name,
        item.id,
        item.type,
        typeLabels[item.type],
        driverKey,
        resolvedDriver,
        item.status,
        labelStr,
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase(),
    };
  });
  targetIndexCache.set(items, { lang, driversKey, entries });
  return entries;
}

const loadConnectTargetWizard = () =>
  import("~/features/machines/components/ConnectTargetWizard").then((m) => ({
    default: m.ConnectTargetWizard,
  }));

function formatOverflowTitle<T>(
  items: readonly T[],
  start: number,
  formatItem: (item: T) => string,
): string {
  const overflowCount = items.length - start;
  const preview = items
    .slice(start, start + MAX_OVERFLOW_TITLE_ITEMS)
    .map(formatItem)
    .join(", ");
  const remaining = overflowCount - MAX_OVERFLOW_TITLE_ITEMS;
  return remaining > 0 ? `${preview}, +${remaining}` : preview;
}

type TargetsPageProps = {
  tenant: string;
  search?: TargetsSearch;
  onSearchChange?: (next: TargetsSearch) => void;
};

export function TargetsPage({ tenant, search, onSearchChange }: TargetsPageProps) {
  const { t, i18n } = useTranslation(["machines", "nav", "common"]);
  const navigate = useNavigate();
  const canConfig = useCan("config.view");
  const query = useQuery({ ...targetsQuery(tenant), select: selectNormalizedTargets });
  const classes = useQuery({ ...instanceClassesQuery(tenant), enabled: canConfig });
  const managePool = isPoolTenant(tenant);
  const allItems = query.data?.items;
  const listSummary = allItems ? getTargetListSummary(allItems, tenant) : null;
  const hasSandboxTargets = listSummary?.hasSandboxTargets ?? false;
  const driversQuery = useQuery({
    ...sandboxDriversQuery(tenant),
    enabled: !managePool && hasSandboxTargets,
    retry: false,
  });
  const sandboxDrivers = driversQuery.data?.items ?? EMPTY_DRIVERS;
  const driverNameByKey = buildDriverNameMap(sandboxDrivers);
  const driverLabel = (driver: string) => {
    const mapped = driverNameByKey.get(driver);
    if (mapped) return mapped;
    return i18n.exists(`machines:sandbox.drivers.${driver}`)
      ? t(`machines:sandbox.drivers.${driver}` as never)
      : driver;
  };
  const [wizard, setWizard] = useState(false);
  const [deleting, setDeleting] = useState<Target | null>(null);
  const [localSearchText, setLocalSearchText] = useState("");
  const [localTypeFilter, setLocalTypeFilter] = useState<string>("all");
  const [localDriverFilter, setLocalDriverFilter] = useState<string>("all");
  const searchText = search ? (search.q ?? "") : localSearchText;
  const deferredSearch = useDeferredValue(searchText);
  const typeFilter = search ? (search.type ?? "all") : localTypeFilter;
  const rawDriverFilter = search ? (search.driver ?? "all") : localDriverFilter;
  const driverFilter = typeFilter === "all" || typeFilter === "sandbox" ? rawDriverFilter : "all";
  const updateFilters = (patch: Partial<TargetsSearch>) => {
    const nextQ = "q" in patch ? patch.q : searchText || undefined;
    const nextType = "type" in patch ? (patch.type ?? "all") : typeFilter;
    const rawNextDriver = "driver" in patch ? (patch.driver ?? "all") : driverFilter;
    const nextDriver = nextType === "all" || nextType === "sandbox" ? rawNextDriver : "all";
    if ("q" in patch) setLocalSearchText(patch.q ?? "");
    if ("type" in patch) setLocalTypeFilter(nextType);
    if ("driver" in patch || nextDriver !== driverFilter) setLocalDriverFilter(nextDriver);
    onSearchChange?.({
      q: nextQ || undefined,
      type: nextType && nextType !== "all" ? nextType : undefined,
      driver: nextDriver && nextDriver !== "all" ? nextDriver : undefined,
    });
  };
  const setSearchText = (next: string) => updateFilters({ q: next });
  const setDriverFilter = (next: string) => updateFilters({ driver: next });
  const driverKeySet = new Set<string>();
  for (const d of sandboxDrivers) driverKeySet.add(d.driver);
  for (const driver of listSummary?.targetDriverKeys ?? []) driverKeySet.add(driver);
  const availableDriverKeys = Array.from(driverKeySet);
  const needle = deferredSearch.trim().toLowerCase();
  const hasFilters = Boolean(needle) || typeFilter !== "all" || driverFilter !== "all";
  let filteredTargets: Target[] | undefined;
  if (!allItems) {
    filteredTargets = undefined;
  } else if (!hasFilters) {
    filteredTargets = allItems;
  } else if (!needle) {
    filteredTargets = allItems.filter((item) => {
      if (typeFilter !== "all" && item.type !== typeFilter) return false;
      if (driverFilter !== "all" && item.sandbox?.driver !== driverFilter) return false;
      return true;
    });
  } else {
    const typeLabels: Record<string, string> = {
      docker: t("machines:types.docker"),
      kubernetes: t("machines:types.kubernetes"),
      ssh: t("machines:types.ssh"),
      sandbox: t("machines:types.sandbox"),
    };
    const indexed = getIndexedTargets(
      allItems,
      sandboxDriversKey(sandboxDrivers),
      i18n.language,
      typeLabels,
      driverLabel,
    );
    const matched: Target[] = [];
    for (const { target: item, haystack } of indexed) {
      if (typeFilter !== "all" && item.type !== typeFilter) continue;
      if (driverFilter !== "all" && item.sandbox?.driver !== driverFilter) continue;
      if (haystack.includes(needle)) matched.push(item);
    }
    filteredTargets = matched;
  }
  const remove = useApiMutation({
    mutationFn: (target: Target) =>
      api.targets.delete({ path: { target: target.id }, headers: tenantHeaders(tenant) }),
    invalidateFilters: (target) => nodeMutationFilters(tenant, target.id),
    success: t("machines:deleted"),
    onSuccess: () => setDeleting(null),
  });
  const needsProjectNames = listSummary?.needsProjectNames ?? false;
  const baseColumns = useTargetColumns(tenant, { sandboxDrivers, needsProjectNames });
  const columns: ColumnDef<Target>[] = [
    ...baseColumns,
    {
      id: "actions",
      header: t("common:table.actions"),
      meta: { className: "w-1 text-right" },
      cell: ({ row }) => {
        const target = row.original;
        const readOnly = isReadOnlyPool(target, tenant);
        const detailLink = managePool ? (
          <Link to="/platform/pool/$targetId" params={{ targetId: target.id }} />
        ) : (
          <Link
            to="/t/$tenantSlug/targets/$targetId"
            params={{ tenantSlug: tenant, targetId: target.id }}
          />
        );
        return (
          <div className="flex justify-end gap-1">
            <Button variant="outline" size="sm" nativeButton={false} render={detailLink}>
              {readOnly ? null : <PencilIcon data-icon="inline-start" />}
              {readOnly ? t("machines:actions.view") : t("common:actions.edit")}
            </Button>
            {readOnly ? null : (
              <Button
                variant="ghost"
                size="sm"
                disabled={
                  target.nodes_total > 0 ||
                  (target.type === "sandbox" && (target.sandbox?.running_instances ?? 0) > 0)
                }
                title={
                  target.nodes_total > 0
                    ? t("machines:delete.hasNodes")
                    : target.type === "sandbox" && (target.sandbox?.running_instances ?? 0) > 0
                      ? t("machines:delete.hasInstances")
                      : undefined
                }
                onClick={() => setDeleting(target)}
              >
                <Trash2Icon data-icon="inline-start" />
                {t("common:actions.delete")}
              </Button>
            )}
          </div>
        );
      },
    },
  ];
  const uncoveredTypes: Target["type"][] = [];
  if (listSummary && classes.data && listSummary.presentTypes.length > 0) {
    const presentSet = new Set<string>(listSummary.presentTypes);
    const coveredTypes = new Set<string>();
    for (const cls of classes.data.items) {
      for (const allowedType of cls.allowed_target_types) {
        if (presentSet.has(allowedType)) {
          coveredTypes.add(allowedType);
        }
      }
      if (coveredTypes.size >= presentSet.size) break;
    }
    for (const type of listSummary.presentTypes) {
      if (!coveredTypes.has(type)) uncoveredTypes.push(type);
    }
  }
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.targets")}
        actions={
          <Button onClick={() => setWizard(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("machines:connect")}
          </Button>
        }
      />
      {uncoveredTypes.length > 0 ? (
        <Alert>
          <TriangleAlertIcon />
          <AlertTitle>{t("machines:classMismatch.title")}</AlertTitle>
          <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
            <span>
              {t("machines:classMismatch.description", {
                types: uncoveredTypes
                  .map((type) => t(`machines:types.${type}`))
                  .join(i18n.language.startsWith("zh") ? "、" : ", "),
              })}
            </span>
            <Link
              to="/t/$tenantSlug/config/instance-classes"
              params={{ tenantSlug: tenant }}
              className="font-medium underline underline-offset-4"
            >
              {t("machines:classMismatch.action")}
            </Link>
          </AlertDescription>
        </Alert>
      ) : null}
      <DataTable
        columns={columns}
        data={filteredTargets}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(x) => x.id}
        onRowClick={(row) =>
          void navigate(
            managePool
              ? { to: "/platform/pool/$targetId", params: { targetId: row.id } }
              : {
                  to: "/t/$tenantSlug/targets/$targetId",
                  params: { tenantSlug: tenant, targetId: row.id },
                },
          )
        }
        defaultHidden={["sandbox", "labels", "created"]}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <SearchInput
              value={searchText}
              onChange={setSearchText}
              placeholder={t("machines:searchTargetsPlaceholder")}
            />
            <OptionSelect
              label={t("machines:fields.type")}
              value={typeFilter}
              className="w-36"
              options={[
                { value: "all", label: t("machines:allTypes") },
                ...(["docker", "kubernetes", "ssh", "sandbox"] as const).map((kind) => ({
                  value: kind,
                  label: t(`machines:types.${kind}`),
                })),
              ]}
              onChange={(nextType) => {
                updateFilters({
                  type: nextType,
                  driver: nextType !== "sandbox" && nextType !== "all" ? "all" : driverFilter,
                });
              }}
            />
            {availableDriverKeys.length > 0 &&
            (typeFilter === "all" || typeFilter === "sandbox") ? (
              <OptionSelect
                label={t("machines:sandbox.driver")}
                value={driverFilter}
                className="w-44"
                options={[
                  { value: "all", label: t("machines:allDrivers") },
                  ...availableDriverKeys.map((driver) => ({
                    value: driver,
                    label: driverLabel(driver),
                  })),
                ]}
                onChange={setDriverFilter}
              />
            ) : null}
          </div>
        }
        empty={
          hasFilters
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => {
                      updateFilters({ q: "", type: "all", driver: "all" });
                    }}
                  >
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: ServerIcon,
                title: t("machines:empty.title"),
                description: t("machines:empty.description"),
                action: <Button onClick={() => setWizard(true)}>{t("machines:connect")}</Button>,
              }
        }
      />
      {wizard ? (
        <LazyDialogBoundary
          load={loadConnectTargetWizard}
          onClose={() => setWizard(false)}
          componentProps={{ tenant, open: wizard, onOpenChange: setWizard }}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => {
          if (!open) setDeleting(null);
        }}
        title={t("machines:delete.confirmTitle")}
        description={t("machines:delete.confirmDescription", { name: deleting?.name ?? "" })}
        confirmLabel={t("machines:delete.action")}
        destructive
        typeToConfirm={deleting?.name}
        onConfirm={() => (deleting ? remove.mutateAsync(deleting) : Promise.resolve())}
      />
    </div>
  );
}

export function useTargetColumns(
  tenant: string,
  options?: {
    linkToDetail?: boolean;
    sandboxDrivers?: readonly components["schemas"]["SandboxDriver"][];
    needsProjectNames?: boolean;
  },
): ColumnDef<Target>[] {
  const linkToDetail = options?.linkToDetail ?? true;
  const sandboxDrivers = options?.sandboxDrivers;
  const needsProjectNames = options?.needsProjectNames ?? true;
  const { formatDate } = useTimeZoneFormats();
  const { t, i18n } = useTranslation("machines");
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: needsProjectNames,
  });
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id: string) => projectNameById.get(id) ?? id;
  const driverNameByKey = buildDriverNameMap(sandboxDrivers);
  const driverName = (driver: string) => {
    const mapped = driverNameByKey.get(driver);
    if (mapped) return mapped;
    return i18n.exists(`machines:sandbox.drivers.${driver}`)
      ? t(`sandbox.drivers.${driver}` as never)
      : driver;
  };
  return [
    {
      id: "name",
      header: t("fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-2">
          {linkToDetail ? (
            <Link
              to="/t/$tenantSlug/targets/$targetId"
              params={{ tenantSlug: tenant, targetId: row.original.id }}
              className="font-medium hover:underline"
            >
              {row.original.name}
            </Link>
          ) : (
            <span className="font-medium">{row.original.name}</span>
          )}
          {isReadOnlyPool(row.original, tenant) ? <PoolBadge /> : null}
        </div>
      ),
    },
    {
      id: "type",
      header: t("fields.type"),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-2">
          <span>{t(`types.${row.original.type}`)}</span>
          {row.original.type === "sandbox" && row.original.sandbox ? (
            <Badge variant="secondary">{driverName(row.original.sandbox.driver)}</Badge>
          ) : null}
          {row.original.type === "ssh" ? <TrustedHostBadge /> : null}
        </div>
      ),
    },
    {
      id: "status",
      header: t("fields.status"),
      cell: ({ row }) => <StatusBadge kind="target" status={row.original.status} />,
    },
    {
      id: "nodes",
      header: t("fields.nodes"),
      meta: { label: t("fields.nodes") },
      cell: ({ row }) =>
        row.original.type === "sandbox" ? (
          <span className="text-muted-foreground">{t("managedNoNodes")}</span>
        ) : (
          <span className="tabular-nums">
            {t("nodesReady", { ready: row.original.nodes_ready, total: row.original.nodes_total })}
          </span>
        ),
    },
    {
      id: "visibility",
      header: t("fields.visibility"),
      meta: { label: t("fields.visibility") },
      cell: ({ row }) => {
        if (isReadOnlyPool(row.original, tenant)) {
          return <span className="text-muted-foreground">{t("pool.visibility")}</span>;
        }
        if (row.original.visibility === "tenant") {
          return <span className="text-muted-foreground">{t("visibility.tenant")}</span>;
        }
        const ids = row.original.project_ids;
        if (ids.length === 0) {
          return <span className="text-muted-foreground">—</span>;
        }
        const visible = ids.slice(0, MAX_VISIBLE_PROJECT_BADGES);
        const overflowCount = ids.length - visible.length;
        return (
          <div className="flex flex-wrap gap-1">
            {visible.map((id) => (
              <Badge key={id} variant="outline">
                {projectName(id)}
              </Badge>
            ))}
            {overflowCount > 0 ? (
              <Badge
                variant="outline"
                className="tabular-nums"
                title={formatOverflowTitle(ids, MAX_VISIBLE_PROJECT_BADGES, projectName)}
              >
                +{overflowCount}
              </Badge>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "sandbox",
      header: t("fields.minSandbox"),
      meta: { label: t("fields.minSandbox") },
      cell: ({ row }) => (
        <span>
          {t(`sandboxLevels.${row.original.min_sandbox_level}`, {
            defaultValue: row.original.min_sandbox_level,
          })}
        </span>
      ),
    },
    {
      id: "labels",
      header: t("fields.labels"),
      meta: { label: t("fields.labels") },
      cell: ({ row }) => {
        const entries = Object.entries(row.original.labels);
        if (entries.length === 0) {
          return <span className="text-muted-foreground">—</span>;
        }
        const visible = entries.slice(0, MAX_VISIBLE_LABEL_BADGES);
        const overflowCount = entries.length - visible.length;
        return (
          <div className="flex flex-wrap gap-1">
            {visible.map(([k, v]) => (
              <Badge key={k} variant="secondary" className="font-mono">
                {k}={String(v)}
              </Badge>
            ))}
            {overflowCount > 0 ? (
              <Badge
                variant="secondary"
                className="font-mono tabular-nums"
                title={formatOverflowTitle(
                  entries,
                  MAX_VISIBLE_LABEL_BADGES,
                  ([k, v]) => `${k}=${String(v)}`,
                )}
              >
                +{overflowCount}
              </Badge>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "created",
      header: t("fields.created"),
      meta: { label: t("fields.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.created_at)}
        </span>
      ),
    },
  ];
}
