import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon, PlusIcon, RotateCcwIcon, SearchIcon } from "~/components/icons";
import { useDeferredValue, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { FilterSelect } from "~/components/FilterSelect";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { useMemberNames } from "~/features/projects/api";
import { serviceAccountKeys, serviceAccountsQuery } from "~/features/service-accounts/api";
import { SDKExamples } from "~/features/service-accounts/components/SDKExamples";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

const loadServiceAccountDialog = () =>
  import("~/features/service-accounts/components/ServiceAccountDialog").then((m) => ({
    default: m.ServiceAccountDialog,
  }));

const loadServiceAccountDetail = () =>
  import("~/features/service-accounts/components/ServiceAccountDetail").then((m) => ({
    default: m.ServiceAccountDetail,
  }));

type Account = components["schemas"]["ServiceAccount"];
type ServiceAccountStatusFilter = "active" | "disabled";
export type ServiceAccountsSearch = {
  account?: string;
  q?: string;
  status?: ServiceAccountStatusFilter;
};
type ServiceAccountsPageProps = {
  tenant: string;
  search?: ServiceAccountsSearch;
  onSearchChange?: (patch: Partial<ServiceAccountsSearch>) => void;
  selectedId?: string;
  onSelectedIdChange?: (id: string | undefined) => void;
};

const SA_STATUSES: readonly ServiceAccountStatusFilter[] = ["active", "disabled"];
const MAX_VISIBLE_PROJECT_BADGES = 3;
const MAX_OVERFLOW_TITLE_ITEMS = 20;

const accountHaystackCache = new WeakMap<
  readonly Account[],
  { lang: string; haystacks: readonly string[] }
>();

function getAccountHaystacks(
  items: readonly Account[],
  lang: string,
  roleLabel: (role: Account["role"]) => string,
): readonly string[] {
  const cached = accountHaystackCache.get(items);
  if (cached && cached.lang === lang) return cached.haystacks;
  const roleLabels = new Map<Account["role"], string>();
  const haystacks = new Array<string>(items.length);
  for (let i = 0; i < items.length; i++) {
    const a = items[i]!;
    let label = roleLabels.get(a.role);
    if (label === undefined) {
      label = roleLabel(a.role);
      roleLabels.set(a.role, label);
    }
    const base = a.description
      ? `${a.name} ${a.id} ${a.description} ${a.role} ${label}`
      : `${a.name} ${a.id} ${a.role} ${label}`;
    haystacks[i] = base.toLowerCase();
  }
  accountHaystackCache.set(items, { lang, haystacks });
  return haystacks;
}

function formatOverflowProjectTitle(
  ids: readonly string[],
  start: number,
  projectName: (id: string) => string,
): string {
  const overflowCount = ids.length - start;
  const preview = ids
    .slice(start, start + MAX_OVERFLOW_TITLE_ITEMS)
    .map(projectName)
    .join(", ");
  const remaining = overflowCount - MAX_OVERFLOW_TITLE_ITEMS;
  return remaining > 0 ? `${preview}, +${remaining}` : preview;
}

export function ServiceAccountsPage({
  tenant,
  search,
  onSearchChange,
  selectedId,
  onSelectedIdChange,
}: ServiceAccountsPageProps) {
  const { t, i18n } = useTranslation(["serviceAccounts", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const accounts = useQuery(serviceAccountsQuery(tenant));
  let needsProjects = false;
  for (const a of accounts.data?.items ?? []) {
    if (a.role !== "tenant_admin" && a.project_ids.length > 0) {
      needsProjects = true;
      break;
    }
  }
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: needsProjects,
  });
  const projectsById = new Map(projects.data?.map((project) => [project.id, project]));
  const projectName = (id: string) => projectsById.get(id)?.name ?? id;
  const creatorUserIds = (accounts.data?.items ?? [])
    .map((a) => a.created_by)
    .filter((id): id is string => Boolean(id?.startsWith("usr_")));
  const members = useMemberNames(tenant, creatorUserIds);
  const [editing, setEditing] = useState<Account | "new" | null>(null);
  const [localSelected, setLocalSelected] = useState<string | null>(null);
  const [localQ, setLocalQ] = useState("");
  const [localStatus, setLocalStatus] = useState<ServiceAccountStatusFilter | undefined>();
  const searchInput = useRef<SearchInputHandle>(null);
  const [hasSearchText, setHasSearchText] = useState(false);
  const urlControlled = Boolean(onSearchChange);
  const selected = onSearchChange
    ? (search?.account ?? null)
    : onSelectedIdChange
      ? (selectedId ?? null)
      : localSelected;
  const setSelected = (next: string | null) => {
    if (onSearchChange) onSearchChange({ account: next ?? undefined });
    else if (onSelectedIdChange) onSelectedIdChange(next ?? undefined);
    else setLocalSelected(next);
  };
  const qValue = urlControlled ? search?.q : localQ || undefined;
  const setQValue = (q: string | undefined) => {
    if (onSearchChange) onSearchChange({ q });
    else setLocalQ(q ?? "");
  };
  const statusFilter = urlControlled ? search?.status : localStatus;
  const setStatusFilter = (next: ServiceAccountStatusFilter | undefined) => {
    if (onSearchChange) onSearchChange({ status: next });
    else setLocalStatus(next);
  };
  const [disabling, setDisabling] = useState<Account | null>(null);
  const deferredQ = useDeferredValue(qValue ?? "");
  const needle = deferredQ.trim().toLowerCase();
  const hasFilters = Boolean(hasSearchText || qValue || statusFilter);
  const resetFilters = () => {
    searchInput.current?.resetDraft();
    if (onSearchChange) {
      const patch: Partial<ServiceAccountsSearch> = {};
      if (qValue !== undefined) patch.q = undefined;
      if (statusFilter !== undefined || Object.keys(patch).length === 0) {
        patch.status = undefined;
      }
      onSearchChange(patch);
    } else {
      setLocalQ("");
      setLocalStatus(undefined);
    }
  };
  const items = accounts.data?.items;
  let filteredAccounts: Account[] | undefined;
  if (items) {
    if (!statusFilter && !needle) {
      filteredAccounts = items;
    } else if (!needle) {
      filteredAccounts = items.filter((a) => a.status === statusFilter);
    } else {
      const haystacks = getAccountHaystacks(items, i18n.language, (role) =>
        t(`serviceAccounts:roles.${role}`),
      );
      const matched: Account[] = [];
      for (let i = 0; i < items.length; i++) {
        const a = items[i]!;
        if (statusFilter && a.status !== statusFilter) continue;
        if (haystacks[i]!.includes(needle)) matched.push(a);
      }
      filteredAccounts = matched;
    }
  }
  const update = useApiMutation({
    mutationFn: ({ id, status }: { id: string; status: Account["status"] }) =>
      api.serviceAccounts.update({
        path: { service_account: id },
        body: { status },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidateFilters: ({ id }) => [
      { queryKey: serviceAccountKeys.list(tenant), exact: true },
      { queryKey: serviceAccountKeys.detail(tenant, id), exact: true },
    ],
    success: t("serviceAccounts:saved"),
  });
  const columns: ColumnDef<Account>[] = [
    {
      id: "name",
      header: t("serviceAccounts:fields.name"),
      cell: ({ row }) => (
        <Button variant="link" className="h-auto p-0" onClick={() => setSelected(row.original.id)}>
          {row.original.name}
        </Button>
      ),
    },
    {
      id: "role",
      header: t("serviceAccounts:fields.role"),
      cell: ({ row }) => (
        <Badge variant="secondary">{t(`serviceAccounts:roles.${row.original.role}`)}</Badge>
      ),
    },
    {
      id: "projects",
      header: t("serviceAccounts:fields.projects"),
      meta: { label: t("serviceAccounts:fields.projects") },
      cell: ({ row }) => {
        if (row.original.role === "tenant_admin") {
          return t("serviceAccounts:allProjects");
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
                title={formatOverflowProjectTitle(ids, MAX_VISIBLE_PROJECT_BADGES, projectName)}
              >
                +{overflowCount}
              </Badge>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "scopes",
      header: t("serviceAccounts:fields.scopes"),
      meta: { label: t("serviceAccounts:fields.scopes") },
      cell: ({ row }) =>
        row.original.scopes
          .map((scope) => t(`serviceAccounts:scopes.${scope}`))
          .join(t("serviceAccounts:separator")),
    },
    {
      id: "keyCount",
      header: t("serviceAccounts:fields.keyCount"),
      meta: { label: t("serviceAccounts:fields.keyCount") },
      cell: ({ row }) => (
        <span className="tabular-nums">{formatNumber(row.original.key_count)}</span>
      ),
    },
    {
      id: "lastUsed",
      header: t("serviceAccounts:fields.lastUsed"),
      meta: { label: t("serviceAccounts:fields.lastUsed") },
      cell: ({ row }) =>
        row.original.last_used_at
          ? formatDate(row.original.last_used_at)
          : t("serviceAccounts:neverUsed"),
    },
    {
      id: "status",
      header: t("serviceAccounts:fields.status"),
      cell: ({ row }) => <StatusBadge kind="member" status={row.original.status} />,
    },
    {
      id: "createdBy",
      header: t("serviceAccounts:fields.createdBy"),
      meta: { label: t("serviceAccounts:fields.createdBy") },
      cell: ({ row }) => {
        const id = row.original.created_by;
        if (!id) return t("serviceAccounts:unknown");
        if (id.startsWith("usr_") && !members.member(id) && members.query.isPending) {
          return <Skeleton className="h-4 w-24" />;
        }
        return members.name(id);
      },
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      cell: ({ row }) => (
        <div className="flex gap-1">
          <Button variant="ghost" size="sm" onClick={() => setEditing(row.original)}>
            {t("serviceAccounts:edit")}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            disabled={update.isPending}
            onClick={() =>
              row.original.status === "active"
                ? setDisabling(row.original)
                : update.mutate({ id: row.original.id, status: "active" })
            }
          >
            {t(
              row.original.status === "active"
                ? "serviceAccounts:disable.action"
                : "serviceAccounts:enable",
            )}
          </Button>
        </div>
      ),
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("serviceAccounts:title")}
        actions={
          <Button onClick={() => setEditing("new")}>
            <PlusIcon data-icon="inline-start" />
            {t("serviceAccounts:create")}
          </Button>
        }
      />
      <DataTable
        columns={columns}
        data={filteredAccounts}
        isPending={accounts.isPending}
        error={accounts.error}
        onRetry={() => {
          void accounts.refetch();
          if (needsProjects) void projects.refetch();
        }}
        getRowId={(account) => account.id}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <DebouncedSearchInput
              className="w-60"
              ref={searchInput}
              value={qValue}
              onCommit={setQValue}
              clearSize="icon-xs"
              onHasTextChange={setHasSearchText}
              aria-label={t("serviceAccounts:searchPlaceholder")}
              placeholder={t("serviceAccounts:searchPlaceholder")}
            />
            <FilterSelect
              label={t("serviceAccounts:fields.status")}
              allLabel={t("serviceAccounts:allStatuses")}
              value={statusFilter}
              options={SA_STATUSES.map((s) => ({
                value: s,
                label: t(`serviceAccounts:statuses.${s}`),
              }))}
              onChange={(v) => setStatusFilter(v as ServiceAccountStatusFilter | undefined)}
            />
            {hasFilters ? (
              <Button variant="ghost" size="sm" onClick={resetFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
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
                  <Button variant="outline" size="sm" onClick={resetFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: KeyRoundIcon,
                title: t("serviceAccounts:empty"),
                action: (
                  <Button onClick={() => setEditing("new")}>{t("serviceAccounts:create")}</Button>
                ),
              }
        }
      />
      <SDKExamples />
      {editing ? (
        <LazyDialogBoundary
          load={loadServiceAccountDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            account: editing === "new" ? undefined : editing,
            onClose: () => setEditing(null),
            onSaved: (account) => {
              if (editing === "new") setSelected(account.id);
            },
          }}
        />
      ) : null}
      {selected ? (
        <LazyDeferredDialog
          key={`${tenant}:${selected}`}
          load={loadServiceAccountDetail}
          onClose={() => setSelected(null)}
          componentProps={{
            tenant,
            id: selected,
            onClose: () => setSelected(null),
          }}
        />
      ) : null}
      <ConfirmDialog
        open={disabling !== null}
        onOpenChange={(open) => !open && setDisabling(null)}
        title={t("serviceAccounts:disable.title")}
        description={t("serviceAccounts:disable.description", { name: disabling?.name ?? "" })}
        confirmLabel={t("serviceAccounts:disable.action")}
        destructive
        onConfirm={async () => {
          if (disabling) await update.mutateAsync({ id: disabling.id, status: "disabled" });
        }}
      />
    </div>
  );
}
