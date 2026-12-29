import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { RotateCcwIcon, SearchIcon, UsersIcon, XIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { platformKeys } from "~/features/platform/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatRelative } from "~/lib/format";

type User = components["schemas"]["PlatformUser"];
type PlatformUserStatusFilter = "active" | "disabled";
type PlatformUserRoleFilter = "super_admin" | "user";
export type PlatformUsersSearch = {
  q?: string;
  status?: PlatformUserStatusFilter;
  role?: PlatformUserRoleFilter;
  cursor?: string;
};
type PlatformUsersPageProps = { search: PlatformUsersSearch };
const USER_STATUSES: readonly PlatformUserStatusFilter[] = ["active", "disabled"];
const MAX_INLINE_TENANT_BADGES = 3;
const MAX_OVERFLOW_TOOLTIP_ITEMS = 20;

export function PlatformUsersPage({ search }: PlatformUsersPageProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "nav", "users", "status", "common"]);
  const navigate = useNavigate({ from: "/platform/users" });
  const setSearch = (patch: Partial<PlatformUsersSearch>) =>
    void navigate({ search: { ...search, cursor: undefined, ...patch }, replace: true });
  const qFilter = useSyncedDebouncedFilter(search.q, (q) => setSearch({ q }));
  const isSuperAdmin =
    search.role === "super_admin" ? true : search.role === "user" ? false : undefined;
  const query = useQuery({
    queryKey: platformKeys.users(search),
    queryFn: ({ signal }) =>
      api.platform.listUsers({
        query: {
          q: search.q,
          status: search.status,
          is_super_admin: isSuperAdmin,
          page_size: 50,
          page_token: search.cursor,
        },
        signal,
      }),
    gcTime: LIST_QUERY_GC_TIME_MS,
    placeholderData: keepPreviousData,
  });
  const pagination = useCursorPage(
    search.cursor,
    (c) => void navigate({ search: { ...search, cursor: c }, replace: true }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    {
      list: "platform_users",
      q: search.q ?? "",
      status: search.status ?? "",
      role: search.role ?? "",
    },
  );
  const columns: ColumnDef<User>[] = [
    {
      id: "user",
      header: t("platform:users.user"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="flex items-center gap-1.5 font-medium">
            {row.original.name || row.original.email}
            {row.original.is_super_admin ? <Badge>{t("platform:users.superAdmin")}</Badge> : null}
          </span>
          {row.original.name ? (
            <span className="text-muted-foreground">{row.original.email}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "status",
      header: t("platform:users.status"),
      cell: ({ row }) => <StatusBadge kind="member" status={row.original.status} />,
    },
    {
      id: "tenants",
      header: t("platform:users.tenants"),
      cell: ({ row }) => {
        const tenants = row.original.tenants;
        if (tenants.length === 0) {
          return <span className="text-muted-foreground">—</span>;
        }
        const visibleTenants = tenants.slice(0, MAX_INLINE_TENANT_BADGES);
        const hiddenCount = tenants.length - visibleTenants.length;
        let overflowTitle: string | undefined;
        if (hiddenCount > 0) {
          const hiddenLabels = tenants
            .slice(MAX_INLINE_TENANT_BADGES, MAX_INLINE_TENANT_BADGES + MAX_OVERFLOW_TOOLTIP_ITEMS)
            .map((x) => `${x.slug} / ${t(`users:roles.${x.role}`)}`);
          overflowTitle =
            hiddenCount > MAX_OVERFLOW_TOOLTIP_ITEMS
              ? `${hiddenLabels.join(", ")} (+${hiddenCount - MAX_OVERFLOW_TOOLTIP_ITEMS})`
              : hiddenLabels.join(", ");
        }
        return (
          <div className="flex flex-wrap gap-1">
            {visibleTenants.map((x) => (
              <Badge
                key={x.id}
                variant="outline"
                render={
                  <Link
                    to="/t/$tenantSlug/users"
                    params={{ tenantSlug: x.slug }}
                    search={{ q: row.original.email }}
                  />
                }
              >
                {x.slug} / {t(`users:roles.${x.role}`)}
              </Badge>
            ))}
            {hiddenCount > 0 ? (
              <Badge variant="secondary" className="tabular-nums" title={overflowTitle}>
                +{hiddenCount}
              </Badge>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "lastLogin",
      header: t("platform:users.lastLogin"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.last_login_at
            ? formatRelative(row.original.last_login_at)
            : t("platform:users.never")}
        </span>
      ),
    },
    {
      id: "created",
      header: t("platform:users.created"),
      meta: { label: t("platform:users.created") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatDate(row.original.created_at)}</span>
      ),
    },
  ];
  const filtered = Boolean(qFilter.text.trim() || search.q || search.status || search.role);
  const resetFilters = () => {
    qFilter.clear();
    setSearch({ q: undefined, status: undefined, role: undefined });
  };
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.allUsers")} />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(u) => u.id}
        pagination={pagination}
        toolbar={
          <>
            <InputGroup className="w-64">
              <InputGroupInput
                placeholder={t("platform:users.search")}
                aria-label={t("platform:users.search")}
                value={qFilter.text}
                onChange={(e) => qFilter.onChange(e.target.value)}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {qFilter.text ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    size="icon-xs"
                    aria-label={t("common:actions.clear")}
                    onClick={qFilter.clear}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
            <FilterSelect
              label={t("platform:users.status")}
              allLabel={t("platform:users.allStatuses")}
              value={search.status}
              options={USER_STATUSES.map((s) => ({
                value: s,
                label: t(`status:member.${s}`),
              }))}
              onChange={(s) => setSearch({ status: s as PlatformUserStatusFilter | undefined })}
            />
            <FilterSelect
              label={t("platform:users.role")}
              allLabel={t("platform:users.allRoles")}
              value={search.role}
              options={[
                { value: "super_admin", label: t("platform:users.superAdmin") },
                { value: "user", label: t("platform:users.regularUser") },
              ]}
              onChange={(r) => setSearch({ role: r as PlatformUserRoleFilter | undefined })}
            />
            {filtered ? (
              <Button variant="ghost" size="sm" onClick={resetFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </>
        }
        empty={
          filtered
            ? {
                icon: SearchIcon,
                title: t("platform:users.empty"),
                action: (
                  <Button variant="outline" size="sm" onClick={resetFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : { icon: UsersIcon, title: t("platform:users.empty") }
        }
      />
    </div>
  );
}
