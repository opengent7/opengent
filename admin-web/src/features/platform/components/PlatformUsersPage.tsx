import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { SearchIcon, UsersIcon, XIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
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
export type PlatformUsersSearch = { q?: string; cursor?: string };
type PlatformUsersPageProps = { search: PlatformUsersSearch };

export function PlatformUsersPage({ search }: PlatformUsersPageProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "nav", "users", "common"]);
  const navigate = useNavigate({ from: "/platform/users" });
  const qFilter = useSyncedDebouncedFilter(
    search.q,
    (q) => void navigate({ search: { q, cursor: undefined }, replace: true }),
  );
  const query = useQuery({
    queryKey: platformKeys.users(search),
    queryFn: () =>
      api.platform.listUsers({ query: { q: search.q, page_size: 50, page_token: search.cursor } }),
    placeholderData: keepPreviousData,
  });
  const pagination = useCursorPage(
    search.cursor,
    (c) => void navigate({ search: { ...search, cursor: c }, replace: true }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "platform_users", q: search.q },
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
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {row.original.tenants.length === 0 ? (
            <span className="text-muted-foreground">—</span>
          ) : null}
          {row.original.tenants.map((x) => (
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
              {x.slug} · {t(`users:roles.${x.role}`)}
            </Badge>
          ))}
        </div>
      ),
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
  const filtered = Boolean(qFilter.text.trim() || search.q);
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
        }
        empty={
          filtered
            ? {
                icon: SearchIcon,
                title: t("platform:users.empty"),
                action: (
                  <Button variant="outline" size="sm" onClick={qFilter.clear}>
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
