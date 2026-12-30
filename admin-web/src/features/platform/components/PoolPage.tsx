import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  InfoIcon,
  PlusIcon,
  RotateCcwIcon,
  SearchIcon,
  ServerIcon,
  ShareIcon,
  Trash2Icon,
} from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { FilterSelect } from "~/components/FilterSelect";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  nodeMutationFilters,
  POOL_TENANT,
  targetsQuery,
  tenantHeaders,
} from "~/features/machines/api";
import { platformKeys, poolGrantsQuery } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type PoolGrant = components["schemas"]["PoolGrant"];

const TARGET_TYPES: readonly Target["type"][] = ["docker", "kubernetes"];
const TARGET_STATUSES: readonly Target["status"][] = ["ready", "not_ready", "pending"];

const loadConnectTargetWizard = () =>
  import("~/features/machines/components/ConnectTargetWizard").then((m) => ({
    default: m.ConnectTargetWizard,
  }));

const loadPoolGrantDialog = () =>
  import("~/features/platform/components/PoolGrantDialog").then((m) => ({
    default: m.PoolGrantDialog,
  }));

type IndexedMachine = { item: Target; haystack: string };

const machineIndexCache = new WeakMap<readonly Target[], Map<string, IndexedMachine[]>>();

function getIndexedMachines(
  machines: readonly Target[] | undefined,
  language: string,
  translateType: (type: Target["type"]) => string,
  translateStatus: (status: Target["status"]) => string,
  translateRole: (role: "builder" | "instances") => string,
): IndexedMachine[] | undefined {
  if (!machines) return undefined;
  let byLang = machineIndexCache.get(machines);
  if (!byLang) {
    byLang = new Map();
    machineIndexCache.set(machines, byLang);
  }
  let indexed = byLang.get(language);
  if (!indexed) {
    indexed = machines.map((item) => {
      const parts: string[] = [
        item.name,
        item.id,
        item.type,
        translateType(item.type),
        item.status,
        translateStatus(item.status),
        item.role ?? "",
        translateRole(item.role === "builder" ? "builder" : "instances"),
      ];
      for (const [k, v] of Object.entries(item.labels)) {
        parts.push(`${k}=${String(v)}`);
      }
      return { item, haystack: parts.filter(Boolean).join(" ").toLowerCase() };
    });
    byLang.set(language, indexed);
  }
  return indexed;
}

type PoolMachineFilters = {
  q?: string;
  type?: Target["type"];
  status?: Target["status"];
  role?: "builder" | "instances";
};

type PoolSearch = PoolMachineFilters & {
  grantTarget?: string;
};

type PoolPageProps = {
  search?: PoolSearch;
  onSearchChange?: (next: PoolSearch) => void;
};

type PoolMachinesSectionProps = {
  machines: Target[] | undefined;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  grantsLoaded: boolean;
  grantCountByTarget: ReadonlyMap<string, number>;
  controlled: boolean;
  q?: string;
  typeFilter?: Target["type"];
  statusFilter?: Target["status"];
  roleFilter?: "builder" | "instances";
  onMachineFiltersChange: (next: PoolMachineFilters) => void;
  onConnect: () => void;
  onGrant: (targetId: string) => void;
  onDelete: (target: Target) => void;
};

function PoolMachinesSection({
  machines,
  isPending,
  error,
  onRetry,
  grantsLoaded,
  grantCountByTarget,
  controlled,
  q,
  typeFilter: controlledType,
  statusFilter: controlledStatus,
  roleFilter: controlledRole,
  onMachineFiltersChange,
  onConnect,
  onGrant,
  onDelete,
}: PoolMachinesSectionProps) {
  const { t, i18n } = useTranslation(["platform", "machines", "status", "common"]);
  const navigate = useNavigate();
  const searchInput = useRef<SearchInputHandle>(null);
  const [hasSearchText, setHasSearchText] = useState(false);
  const [localSearchText, setLocalSearchText] = useState<string | undefined>();
  const [localTypeFilter, setLocalTypeFilter] = useState<Target["type"] | undefined>();
  const [localStatusFilter, setLocalStatusFilter] = useState<Target["status"] | undefined>();
  const [localRoleFilter, setLocalRoleFilter] = useState<"builder" | "instances" | undefined>();

  const searchText = controlled ? q : localSearchText;
  const typeFilter = controlled ? controlledType : localTypeFilter;
  const statusFilter = controlled ? controlledStatus : localStatusFilter;
  const roleFilter = controlled ? controlledRole : localRoleFilter;

  const updateMachineFilters = (patch: Partial<PoolMachineFilters>) => {
    const next: PoolMachineFilters = {
      q: "q" in patch ? patch.q || undefined : searchText || undefined,
      type: "type" in patch ? patch.type : typeFilter,
      status: "status" in patch ? patch.status : statusFilter,
      role: "role" in patch ? patch.role : roleFilter,
    };
    if ("q" in patch) setLocalSearchText(patch.q || undefined);
    if ("type" in patch) setLocalTypeFilter(patch.type);
    if ("status" in patch) setLocalStatusFilter(patch.status);
    if ("role" in patch) setLocalRoleFilter(patch.role);
    onMachineFiltersChange(next);
  };

  const indexedMachines = getIndexedMachines(
    machines,
    i18n.language,
    (type) => t(`machines:types.${type}`),
    (status) => t(`status:target.${status}`),
    (role) => t(`machines:roles.${role}`),
  );
  const needle = (searchText ?? "").trim().toLowerCase();
  const hasMachineFilters = Boolean(
    hasSearchText || needle || typeFilter || statusFilter || roleFilter,
  );
  const filteredMachines = indexedMachines
    ? hasMachineFilters || needle
      ? indexedMachines
          .filter(({ item, haystack }) => {
            if (typeFilter && item.type !== typeFilter) return false;
            if (statusFilter && item.status !== statusFilter) return false;
            if (roleFilter === "builder" && item.role !== "builder") return false;
            if (roleFilter === "instances" && item.role === "builder") return false;
            if (!needle) return true;
            return haystack.includes(needle);
          })
          .map((entry) => entry.item)
      : machines
    : undefined;

  const resetMachineFilters = () => {
    searchInput.current?.resetDraft();
    updateMachineFilters({ q: undefined, type: undefined, status: undefined, role: undefined });
  };

  const targetColumns: ColumnDef<Target>[] = [
    {
      id: "name",
      header: t("machines:fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-2">
          <Link
            to="/platform/pool/$targetId"
            params={{ targetId: row.original.id }}
            className="font-medium hover:underline"
          >
            {row.original.name}
          </Link>
          {row.original.role === "builder" ? (
            <Badge variant="outline">{t("machines:builder.roles.builder")}</Badge>
          ) : null}
        </div>
      ),
    },
    {
      id: "type",
      header: t("machines:fields.type"),
      cell: ({ row }) => t(`machines:types.${row.original.type}`),
    },
    {
      id: "status",
      header: t("machines:fields.status"),
      cell: ({ row }) => <StatusBadge kind="target" status={row.original.status} />,
    },
    {
      id: "nodes",
      header: t("machines:fields.nodes"),
      meta: { label: t("machines:fields.nodes") },
      cell: ({ row }) => (
        <span className="tabular-nums">
          {t("machines:nodesReady", {
            ready: row.original.nodes_ready,
            total: row.original.nodes_total,
          })}
        </span>
      ),
    },
    {
      id: "sandbox",
      header: t("machines:fields.minSandbox"),
      meta: { label: t("machines:fields.minSandbox") },
      cell: ({ row }) => (
        <span>
          {t(`machines:sandboxLevels.${row.original.min_sandbox_level}`, {
            defaultValue: row.original.min_sandbox_level,
          })}
        </span>
      ),
    },
    {
      id: "grants",
      header: t("platform:pool.grants.count"),
      meta: { label: t("platform:pool.grants.count") },
      cell: ({ row }) => (
        <span className="tabular-nums">
          {grantsLoaded ? (grantCountByTarget.get(row.original.id) ?? 0) : "—"}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-1">
          <Button size="sm" variant="outline" onClick={() => onGrant(row.original.id)}>
            {t("platform:pool.grants.add")}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={row.original.nodes_total > 0}
            title={row.original.nodes_total > 0 ? t("machines:delete.hasNodes") : undefined}
            onClick={() => onDelete(row.original)}
          >
            <Trash2Icon data-icon="inline-start" />
            {t("common:actions.delete")}
          </Button>
        </div>
      ),
    },
  ];

  return (
    <section className="flex flex-col gap-3" aria-labelledby="pool-machines">
      <div className="flex flex-col gap-0.5">
        <h2 id="pool-machines" className="text-sm font-medium">
          {t("platform:pool.machines.title")}
        </h2>
        <p className="text-xs text-muted-foreground">{t("platform:pool.machines.description")}</p>
      </div>
      <DataTable
        columns={targetColumns}
        data={filteredMachines}
        isPending={isPending}
        error={error}
        onRetry={onRetry}
        getRowId={(x) => x.id}
        onRowClick={(row) =>
          void navigate({ to: "/platform/pool/$targetId", params: { targetId: row.id } })
        }
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <DebouncedSearchInput
              ref={searchInput}
              className="w-60"
              value={searchText}
              onCommit={(next) => updateMachineFilters({ q: next })}
              onHasTextChange={setHasSearchText}
              clearSize="icon-xs"
              placeholder={t("machines:searchTargetsPlaceholder")}
              aria-label={t("machines:searchTargetsPlaceholder")}
            />
            <FilterSelect
              label={t("machines:fields.type")}
              allLabel={t("machines:allTypes")}
              value={typeFilter}
              options={TARGET_TYPES.map((type) => ({
                value: type,
                label: t(`machines:types.${type}`),
              }))}
              onChange={(v) => updateMachineFilters({ type: v as Target["type"] | undefined })}
            />
            <FilterSelect
              label={t("machines:fields.status")}
              allLabel={t("machines:allStatuses")}
              value={statusFilter}
              options={TARGET_STATUSES.map((s) => ({
                value: s,
                label: t(`status:target.${s}`),
              }))}
              onChange={(v) => updateMachineFilters({ status: v as Target["status"] | undefined })}
            />
            <FilterSelect
              label={t("machines:fields.role")}
              allLabel={t("machines:allRoles")}
              value={roleFilter}
              options={[
                { value: "instances", label: t("machines:roles.instances") },
                { value: "builder", label: t("machines:roles.builder") },
              ]}
              onChange={(v) =>
                updateMachineFilters({ role: v as "builder" | "instances" | undefined })
              }
            />
            {hasMachineFilters ? (
              <Button variant="ghost" size="sm" onClick={resetMachineFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        }
        empty={
          hasMachineFilters
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={resetMachineFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: ServerIcon,
                title: t("platform:pool.machines.empty"),
                description: t("platform:pool.machines.emptyDescription"),
                action: (
                  <Button onClick={onConnect}>{t("platform:pool.machines.emptyAction")}</Button>
                ),
              }
        }
      />
    </section>
  );
}

type PoolGrantsSectionProps = {
  machines: Target[] | undefined;
  targetsPending: boolean;
  targetsError: boolean;
  allGrants: PoolGrant[] | undefined;
  grantsPending: boolean;
  grantsError: unknown;
  onRetryGrants: () => void;
  grantTargetFilter: string | undefined;
  onGrantTargetFilterChange: (next: string | undefined) => void;
  onGrant: () => void;
  onRevoke: (grant: PoolGrant) => void;
};

function PoolGrantsSection({
  machines,
  targetsPending,
  targetsError,
  allGrants,
  grantsPending,
  grantsError,
  onRetryGrants,
  grantTargetFilter,
  onGrantTargetFilterChange,
  onGrant,
  onRevoke,
}: PoolGrantsSectionProps) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const canGrant = (machines?.length ?? 0) > 0;
  const grantTargetOptions = Array.from(
    new Map([
      ...(machines ?? []).map((m) => [m.id, m.name] as const),
      ...(allGrants ?? []).map((g) => [g.target_id, g.target_name || g.target_id] as const),
    ]).entries(),
  ).map(([value, label]) => ({ value, label }));
  const activeGrantTargetFilter =
    grantTargetFilter && grantTargetOptions.some((o) => o.value === grantTargetFilter)
      ? grantTargetFilter
      : undefined;
  const filteredGrants =
    allGrants && activeGrantTargetFilter
      ? allGrants.filter((g) => g.target_id === activeGrantTargetFilter)
      : allGrants;

  const grantColumns: ColumnDef<PoolGrant>[] = [
    {
      id: "target",
      header: t("platform:pool.grants.target"),
      cell: ({ row }) => (
        <Link
          to="/platform/pool/$targetId"
          params={{ targetId: row.original.target_id }}
          className="font-medium hover:underline"
        >
          {row.original.target_name}
        </Link>
      ),
    },
    {
      id: "assignee",
      header: t("platform:pool.grants.assignee"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          <Badge variant="outline">
            {t(
              row.original.plan_id
                ? "platform:pool.grants.kinds.plan"
                : "platform:pool.grants.kinds.tenant",
            )}
          </Badge>
          <span>{grantAssignee(row.original)}</span>
        </div>
      ),
    },
    {
      id: "created",
      header: t("platform:pool.grants.created"),
      meta: { label: t("platform:pool.grants.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => (
        <Button size="sm" variant="destructive-outline" onClick={() => onRevoke(row.original)}>
          {t("platform:pool.grants.revoke")}
        </Button>
      ),
    },
  ];

  return (
    <section className="flex flex-col gap-3" aria-labelledby="pool-grants">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-0.5">
          <h2 id="pool-grants" className="text-sm font-medium">
            {t("platform:pool.grants.title")}
          </h2>
          <p className="text-xs text-muted-foreground">{t("platform:pool.grants.description")}</p>
        </div>
        <div className="flex flex-col items-end gap-1">
          <Button
            variant="outline"
            disabled={!canGrant}
            title={!canGrant ? t("platform:pool.grants.disabledNoMachines") : undefined}
            onClick={onGrant}
          >
            <PlusIcon data-icon="inline-start" />
            {t("platform:pool.grants.add")}
          </Button>
          {!canGrant && !targetsPending && !targetsError ? (
            <span className="text-xs text-muted-foreground">
              {t("platform:pool.grants.disabledNoMachines")}
            </span>
          ) : null}
        </div>
      </div>
      <DataTable
        columns={grantColumns}
        data={filteredGrants}
        isPending={grantsPending}
        error={grantsError}
        onRetry={onRetryGrants}
        getRowId={(x) => x.id}
        toolbar={
          grantTargetOptions.length > 0 ? (
            <div className="flex flex-wrap items-center gap-2">
              <FilterSelect
                label={t("platform:pool.grants.target")}
                allLabel={t("platform:pool.grants.allTargets")}
                value={activeGrantTargetFilter}
                options={grantTargetOptions}
                onChange={onGrantTargetFilterChange}
              />
              {activeGrantTargetFilter ? (
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => onGrantTargetFilterChange(undefined)}
                >
                  <RotateCcwIcon data-icon="inline-start" />
                  {t("common:actions.resetFilters")}
                </Button>
              ) : null}
            </div>
          ) : undefined
        }
        empty={
          activeGrantTargetFilter
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button
                    variant="outline"
                    size="sm"
                    onClick={() => onGrantTargetFilterChange(undefined)}
                  >
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: ShareIcon,
                title: t("platform:pool.grants.empty"),
                description: t("platform:pool.grants.emptyDescription"),
                action: canGrant ? (
                  <Button variant="outline" onClick={onGrant}>
                    <PlusIcon data-icon="inline-start" />
                    {t("platform:pool.grants.emptyAction")}
                  </Button>
                ) : undefined,
              }
        }
      />
    </section>
  );
}

export function PoolPage({ search, onSearchChange }: PoolPageProps = {}) {
  const { t } = useTranslation(["platform", "machines", "nav", "common"]);
  const targets = useQuery(targetsQuery(POOL_TENANT));
  const grants = useQuery(poolGrantsQuery());
  const [wizard, setWizard] = useState(false);
  const [granting, setGranting] = useState<{ targetId?: string } | null>(null);
  const [revoking, setRevoking] = useState<PoolGrant | null>(null);
  const [deleting, setDeleting] = useState<Target | null>(null);
  const [localGrantTargetFilter, setLocalGrantTargetFilter] = useState<string | undefined>();

  const controlled = search !== undefined;
  const grantTargetFilter = controlled ? search.grantTarget : localGrantTargetFilter;
  const latestSearchRef = useRef<PoolSearch>(search ?? {});
  useEffect(() => {
    if (search) {
      latestSearchRef.current = search;
    }
  }, [search]);

  const handleMachineFiltersChange = (nextMachine: PoolMachineFilters) => {
    const next: PoolSearch = {
      ...nextMachine,
      grantTarget: controlled ? latestSearchRef.current.grantTarget : localGrantTargetFilter,
    };
    latestSearchRef.current = next;
    onSearchChange?.(next);
  };

  const handleGrantTargetFilterChange = (nextTarget: string | undefined) => {
    setLocalGrantTargetFilter(nextTarget);
    const next: PoolSearch = {
      q: latestSearchRef.current.q || undefined,
      type: latestSearchRef.current.type,
      status: latestSearchRef.current.status,
      role: latestSearchRef.current.role,
      grantTarget: nextTarget,
    };
    latestSearchRef.current = next;
    onSearchChange?.(next);
  };

  const revoke = useApiMutation({
    mutationFn: (id: string) => api.poolGrants.delete({ path: { pool_grant: id } }),
    invalidate: [platformKeys.poolGrants()],
    success: t("platform:pool.grants.revoked"),
  });
  const removeTarget = useApiMutation({
    mutationFn: (target: Target) =>
      api.targets.delete({ path: { target: target.id }, headers: tenantHeaders(POOL_TENANT) }),
    invalidate: [platformKeys.poolGrants()],
    invalidateFilters: (target) => nodeMutationFilters(POOL_TENANT, target.id),
    success: t("machines:deleted"),
    onSuccess: (_data, target) => {
      setDeleting(null);
      if (grantTargetFilter === target.id) {
        handleGrantTargetFilterChange(undefined);
      }
    },
  });

  const machines = targets.data?.items;
  const allGrants = grants.data?.items;
  const grantCountByTarget = new Map<string, number>();
  for (const g of allGrants ?? []) {
    grantCountByTarget.set(g.target_id, (grantCountByTarget.get(g.target_id) ?? 0) + 1);
  }

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.pool")}
        actions={
          <Button onClick={() => setWizard(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:pool.connect")}
          </Button>
        }
      />
      <Alert>
        <InfoIcon />
        <AlertTitle>{t("platform:pool.gvisorCompatTitle")}</AlertTitle>
        <AlertDescription>{t("platform:pool.gvisorCompatDescription")}</AlertDescription>
      </Alert>
      <PoolMachinesSection
        machines={machines}
        isPending={targets.isPending}
        error={targets.error}
        onRetry={() => void targets.refetch()}
        grantsLoaded={Boolean(grants.data)}
        grantCountByTarget={grantCountByTarget}
        controlled={controlled}
        q={search?.q}
        typeFilter={search?.type}
        statusFilter={search?.status}
        roleFilter={search?.role}
        onMachineFiltersChange={handleMachineFiltersChange}
        onConnect={() => setWizard(true)}
        onGrant={(targetId) => setGranting({ targetId })}
        onDelete={setDeleting}
      />
      <PoolGrantsSection
        machines={machines}
        targetsPending={targets.isPending}
        targetsError={targets.isError}
        allGrants={allGrants}
        grantsPending={grants.isPending}
        grantsError={grants.error}
        onRetryGrants={() => void grants.refetch()}
        grantTargetFilter={grantTargetFilter}
        onGrantTargetFilterChange={handleGrantTargetFilterChange}
        onGrant={() => setGranting({})}
        onRevoke={setRevoking}
      />
      {wizard ? (
        <LazyDialogBoundary
          load={loadConnectTargetWizard}
          onClose={() => setWizard(false)}
          componentProps={{
            tenant: POOL_TENANT,
            pool: true,
            open: true,
            onOpenChange: setWizard,
          }}
        />
      ) : null}
      {granting && machines ? (
        <LazyDialogBoundary
          load={loadPoolGrantDialog}
          onClose={() => setGranting(null)}
          componentProps={{
            targets: machines,
            defaultTargetId: granting.targetId,
            onClose: () => setGranting(null),
          }}
        />
      ) : null}
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setDeleting(null)}
          title={t("machines:delete.confirmTitle")}
          description={t("platform:pool.machines.deleteDescription", { name: deleting.name })}
          confirmLabel={t("common:actions.delete")}
          typeToConfirm={deleting.name}
          destructive
          onConfirm={() => removeTarget.mutateAsync(deleting)}
        />
      ) : null}
      {revoking ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setRevoking(null)}
          title={t("platform:pool.grants.revokeTitle")}
          description={t("platform:pool.grants.revokeDescription", {
            target: revoking.target_name,
            assignee: grantAssignee(revoking),
          })}
          confirmLabel={t("platform:pool.grants.revoke")}
          destructive
          onConfirm={() => revoke.mutateAsync(revoking.id)}
        />
      ) : null}
    </div>
  );
}

export function grantAssignee(g: PoolGrant): string {
  return g.plan_id ? (g.plan_name ?? g.plan_id) : (g.tenant_name ?? g.tenant_id ?? "");
}
