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
  XIcon,
} from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { machineKeys, POOL_TENANT, targetsQuery, tenantHeaders } from "~/features/machines/api";
import { ConnectTargetWizard } from "~/features/machines/components/ConnectTargetWizard";
import { platformKeys, poolGrantsQuery } from "~/features/platform/api";
import { PoolGrantDialog } from "~/features/platform/components/PoolGrantDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Target = components["schemas"]["Target"];
type PoolGrant = components["schemas"]["PoolGrant"];

const TARGET_TYPES: readonly Target["type"][] = ["docker", "kubernetes"];
const TARGET_STATUSES: readonly Target["status"][] = ["ready", "not_ready", "pending"];

type PoolSearch = {
  q?: string;
  type?: Target["type"];
  status?: Target["status"];
  role?: "builder" | "instances";
  grantTarget?: string;
};

type PoolPageProps = {
  search?: PoolSearch;
  onSearchChange?: (next: PoolSearch) => void;
};

export function PoolPage({ search, onSearchChange }: PoolPageProps = {}) {
  const { t } = useTranslation(["platform", "machines", "nav", "status", "common"]);
  const navigate = useNavigate();
  const { formatDate } = useTimeZoneFormats();
  const targets = useQuery(targetsQuery(POOL_TENANT));
  const grants = useQuery(poolGrantsQuery());
  const [wizard, setWizard] = useState(false);
  const [granting, setGranting] = useState<{ targetId?: string } | null>(null);
  const [revoking, setRevoking] = useState<PoolGrant | null>(null);
  const [deleting, setDeleting] = useState<Target | null>(null);
  const [localSearchText, setLocalSearchText] = useState("");
  const [localTypeFilter, setLocalTypeFilter] = useState<Target["type"] | undefined>();
  const [localStatusFilter, setLocalStatusFilter] = useState<Target["status"] | undefined>();
  const [localRoleFilter, setLocalRoleFilter] = useState<"builder" | "instances" | undefined>();
  const [localGrantTargetFilter, setLocalGrantTargetFilter] = useState<string | undefined>();
  const searchText = search ? (search.q ?? "") : localSearchText;
  const deferredSearch = useDeferredValue(searchText);
  const typeFilter = search ? search.type : localTypeFilter;
  const statusFilter = search ? search.status : localStatusFilter;
  const roleFilter = search ? search.role : localRoleFilter;
  const grantTargetFilter = search ? search.grantTarget : localGrantTargetFilter;
  const updateFilters = (patch: Partial<PoolSearch>) => {
    const next: PoolSearch = {
      q: "q" in patch ? patch.q || undefined : searchText || undefined,
      type: "type" in patch ? patch.type : typeFilter,
      status: "status" in patch ? patch.status : statusFilter,
      role: "role" in patch ? patch.role : roleFilter,
      grantTarget: "grantTarget" in patch ? patch.grantTarget : grantTargetFilter,
    };
    if ("q" in patch) setLocalSearchText(patch.q ?? "");
    if ("type" in patch) setLocalTypeFilter(patch.type);
    if ("status" in patch) setLocalStatusFilter(patch.status);
    if ("role" in patch) setLocalRoleFilter(patch.role);
    if ("grantTarget" in patch) setLocalGrantTargetFilter(patch.grantTarget);
    onSearchChange?.(next);
  };
  const setSearchText = (next: string) => updateFilters({ q: next });
  const setTypeFilter = (next: Target["type"] | undefined) => updateFilters({ type: next });
  const setStatusFilter = (next: Target["status"] | undefined) => updateFilters({ status: next });
  const setRoleFilter = (next: "builder" | "instances" | undefined) =>
    updateFilters({ role: next });
  const setGrantTargetFilter = (
    next: string | undefined | ((prev: string | undefined) => string | undefined),
  ) => {
    const resolved = typeof next === "function" ? next(grantTargetFilter) : next;
    updateFilters({ grantTarget: resolved });
  };
  const revoke = useApiMutation({
    mutationFn: (id: string) => api.poolGrants.delete({ path: { pool_grant: id } }),
    invalidate: [platformKeys.poolGrants()],
    success: t("platform:pool.grants.revoked"),
  });
  const removeTarget = useApiMutation({
    mutationFn: (target: Target) =>
      api.targets.delete({ path: { target: target.id }, headers: tenantHeaders(POOL_TENANT) }),
    invalidate: [machineKeys.targets(POOL_TENANT), platformKeys.poolGrants()],
    success: t("machines:deleted"),
    onSuccess: (_data, target) => {
      setDeleting(null);
      setGrantTargetFilter((prev) => (prev === target.id ? undefined : prev));
    },
  });
  const machines = targets.data?.items;
  const canGrant = (machines?.length ?? 0) > 0;
  const needle = deferredSearch.trim().toLowerCase();
  const hasMachineFilters = Boolean(needle || typeFilter || statusFilter || roleFilter);
  const filteredMachines = machines?.filter((item) => {
    if (typeFilter && item.type !== typeFilter) return false;
    if (statusFilter && item.status !== statusFilter) return false;
    if (roleFilter === "builder" && item.role !== "builder") return false;
    if (roleFilter === "instances" && item.role === "builder") return false;
    if (!needle) return true;
    const labelStr = Object.entries(item.labels)
      .map(([k, v]) => `${k}=${String(v)}`)
      .join(" ");
    const hay = [
      item.name,
      item.id,
      item.type,
      t(`machines:types.${item.type}`),
      item.status,
      t(`status:target.${item.status}`),
      item.role,
      t(`machines:roles.${item.role === "builder" ? "builder" : "instances"}`),
      labelStr,
    ]
      .filter(Boolean)
      .join(" ")
      .toLowerCase();
    return hay.includes(needle);
  });
  const resetMachineFilters = () => {
    updateFilters({ q: undefined, type: undefined, status: undefined, role: undefined });
  };
  const allGrants = grants.data?.items;
  const grantCountByTarget = new Map<string, number>();
  for (const g of allGrants ?? []) {
    grantCountByTarget.set(g.target_id, (grantCountByTarget.get(g.target_id) ?? 0) + 1);
  }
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
          {grants.data ? (grantCountByTarget.get(row.original.id) ?? 0) : "—"}
        </span>
      ),
    },
    {
      id: "actions",
      header: t("common:table.actions"),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-1">
          <Button
            size="sm"
            variant="outline"
            onClick={() => setGranting({ targetId: row.original.id })}
          >
            {t("platform:pool.grants.add")}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={row.original.nodes_total > 0}
            title={row.original.nodes_total > 0 ? t("machines:delete.hasNodes") : undefined}
            onClick={() => setDeleting(row.original)}
          >
            <Trash2Icon data-icon="inline-start" />
            {t("common:actions.delete")}
          </Button>
        </div>
      ),
    },
  ];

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
        <Button size="sm" variant="destructive-outline" onClick={() => setRevoking(row.original)}>
          {t("platform:pool.grants.revoke")}
        </Button>
      ),
    },
  ];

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
          isPending={targets.isPending}
          error={targets.error}
          onRetry={() => void targets.refetch()}
          getRowId={(x) => x.id}
          onRowClick={(row) =>
            void navigate({ to: "/platform/pool/$targetId", params: { targetId: row.id } })
          }
          toolbar={
            <div className="flex flex-wrap items-center gap-2">
              <InputGroup className="w-60">
                <InputGroupInput
                  aria-label={t("machines:searchTargetsPlaceholder")}
                  placeholder={t("machines:searchTargetsPlaceholder")}
                  value={searchText}
                  onChange={(e) => setSearchText(e.target.value)}
                />
                <InputGroupAddon>
                  <SearchIcon />
                </InputGroupAddon>
                {searchText ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      aria-label={t("common:actions.clear")}
                      onClick={() => setSearchText("")}
                    >
                      <XIcon />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
              <FilterSelect
                label={t("machines:fields.type")}
                allLabel={t("machines:allTypes")}
                value={typeFilter}
                options={TARGET_TYPES.map((type) => ({
                  value: type,
                  label: t(`machines:types.${type}`),
                }))}
                onChange={(v) => setTypeFilter(v as Target["type"] | undefined)}
              />
              <FilterSelect
                label={t("machines:fields.status")}
                allLabel={t("machines:allStatuses")}
                value={statusFilter}
                options={TARGET_STATUSES.map((s) => ({
                  value: s,
                  label: t(`status:target.${s}`),
                }))}
                onChange={(v) => setStatusFilter(v as Target["status"] | undefined)}
              />
              <FilterSelect
                label={t("machines:fields.role")}
                allLabel={t("machines:allRoles")}
                value={roleFilter}
                options={[
                  { value: "instances", label: t("machines:roles.instances") },
                  { value: "builder", label: t("machines:roles.builder") },
                ]}
                onChange={(v) => setRoleFilter(v as "builder" | "instances" | undefined)}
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
                    <Button onClick={() => setWizard(true)}>
                      {t("platform:pool.machines.emptyAction")}
                    </Button>
                  ),
                }
          }
        />
      </section>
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
              onClick={() => setGranting({})}
            >
              <PlusIcon data-icon="inline-start" />
              {t("platform:pool.grants.add")}
            </Button>
            {!canGrant && !targets.isPending && !targets.isError ? (
              <span className="text-xs text-muted-foreground">
                {t("platform:pool.grants.disabledNoMachines")}
              </span>
            ) : null}
          </div>
        </div>
        <DataTable
          columns={grantColumns}
          data={filteredGrants}
          isPending={grants.isPending}
          error={grants.error}
          onRetry={() => void grants.refetch()}
          getRowId={(x) => x.id}
          toolbar={
            grantTargetOptions.length > 0 ? (
              <div className="flex flex-wrap items-center gap-2">
                <FilterSelect
                  label={t("platform:pool.grants.target")}
                  allLabel={t("platform:pool.grants.allTargets")}
                  value={activeGrantTargetFilter}
                  options={grantTargetOptions}
                  onChange={setGrantTargetFilter}
                />
                {activeGrantTargetFilter ? (
                  <Button variant="ghost" size="sm" onClick={() => setGrantTargetFilter(undefined)}>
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
                      onClick={() => setGrantTargetFilter(undefined)}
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
                    <Button variant="outline" onClick={() => setGranting({})}>
                      <PlusIcon data-icon="inline-start" />
                      {t("platform:pool.grants.emptyAction")}
                    </Button>
                  ) : undefined,
                }
          }
        />
      </section>
      <ConnectTargetWizard tenant={POOL_TENANT} pool open={wizard} onOpenChange={setWizard} />
      {granting && machines ? (
        <PoolGrantDialog
          targets={machines}
          defaultTargetId={granting.targetId}
          onClose={() => setGranting(null)}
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
