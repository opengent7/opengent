import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate, useRouter } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  MailIcon,
  MoreHorizontalIcon,
  RotateCcwIcon,
  SearchIcon,
  UserPlusIcon,
  UsersIcon,
} from "~/components/icons";
import { useDeferredValue, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { meKeys } from "~/features/auth/api";
import { useMe } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { invitationsQuery, membersPageQuery, userKeys } from "~/features/users/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatRelative } from "~/lib/format";

const loadInviteMemberDialog = () =>
  import("~/features/users/components/InviteMemberDialog").then((m) => ({
    default: m.InviteMemberDialog,
  }));

type Member = components["schemas"]["TenantMember"];
type Invitation = components["schemas"]["Invitation"];
type Role = Member["role"];
const ROLES: Role[] = ["tenant_admin", "member", "auditor"];
const MAX_VISIBLE_PROJECT_BADGES = 3;
const MAX_OVERFLOW_TITLE_ITEMS = 20;

const invitationLowerEmailsCache = new WeakMap<readonly Invitation[], readonly string[]>();

function getLowerInvitationEmails(items: readonly Invitation[]): readonly string[] {
  const cached = invitationLowerEmailsCache.get(items);
  if (cached) return cached;
  const lowered = items.map((inv) => inv.email.toLowerCase());
  invitationLowerEmailsCache.set(items, lowered);
  return lowered;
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

type UsersPageProps = {
  tenant: string;
  tab: "members" | "invitations";
  q?: string;
  cursor?: string;
};
type MembersTableProps = {
  tenant: string;
  q?: string;
  cursor?: string;
  onSearchChange: (patch: { q?: string; cursor?: string }) => void;
  onInvite: () => void;
};
type InvitationsTableProps = { tenant: string; onInvite: () => void };

export function UsersPage({ tenant, tab, q, cursor }: UsersPageProps) {
  const { t } = useTranslation(["users", "nav", "common"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/users" });
  const [inviteOpen, setInviteOpen] = useState(false);
  const setSearch = (s: { tab?: UsersPageProps["tab"]; q?: string; cursor?: string }) =>
    void navigate({ search: (prev) => ({ ...prev, ...s }), replace: true });

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.users")}
        actions={
          <Button onClick={() => setInviteOpen(true)}>
            <UserPlusIcon data-icon="inline-start" />
            {t("users:invite.open")}
          </Button>
        }
      />
      <Tabs
        value={tab}
        onValueChange={(v) => setSearch({ tab: v as UsersPageProps["tab"], cursor: undefined })}
      >
        <TabsList variant="line">
          <TabsTrigger value="members">{t("users:tabs.members")}</TabsTrigger>
          <TabsTrigger value="invitations">{t("users:tabs.invitations")}</TabsTrigger>
        </TabsList>
        <TabsContent value="members" className="pt-4">
          {tab === "members" ? (
            <MembersTable
              tenant={tenant}
              q={q}
              cursor={cursor}
              onSearchChange={setSearch}
              onInvite={() => setInviteOpen(true)}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="invitations" className="pt-4">
          {tab === "invitations" ? (
            <InvitationsTable tenant={tenant} onInvite={() => setInviteOpen(true)} />
          ) : null}
        </TabsContent>
      </Tabs>
      {inviteOpen ? (
        <LazyDialogBoundary
          load={loadInviteMemberDialog}
          onClose={() => setInviteOpen(false)}
          componentProps={{ tenant, open: inviteOpen, onOpenChange: setInviteOpen }}
        />
      ) : null}
    </div>
  );
}

function MembersTable({ tenant, q, cursor, onSearchChange, onInvite }: MembersTableProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["users", "common"]);
  const queryClient = useQueryClient();
  const router = useRouter({ warn: false });
  const me = useMe();
  const searchInput = useRef<SearchInputHandle>(null);
  const [hasSearchText, setHasSearchText] = useState(false);
  const query = useQuery(membersPageQuery(tenant, cursor, q));
  const pagination = useCursorPage(
    cursor,
    (c) => onSearchChange({ cursor: c }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "tenant_members", tenant, q: q ?? "" },
  );
  const [disabling, setDisabling] = useState<Member | null>(null);
  const update = useApiMutation({
    mutationFn: (v: { user: string; role?: Role; status?: Member["status"] }) =>
      api.members.updateTenant({
        path: { tenant, user: v.user },
        body: { role: v.role, status: v.status },
      }),
    invalidate: [userKeys.members(tenant)],
    success: t("users:updated"),
    onSuccess: async (_, v) => {
      if (v.user === me.user.id) {
        await queryClient.invalidateQueries({ queryKey: meKeys.me() });
        await router?.invalidate();
      }
    },
  });

  const columns: ColumnDef<Member>[] = [
    {
      id: "name",
      header: t("users:fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">
            {row.original.name || row.original.email}
            {row.original.user_id === me.user.id ? (
              <span className="ml-1.5 text-muted-foreground">{t("users:you")}</span>
            ) : null}
          </span>
          {row.original.name ? (
            <span className="text-muted-foreground">{row.original.email}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "role",
      header: t("users:fields.role"),
      meta: { label: t("users:fields.role") },
      cell: ({ row }) => <Badge variant="secondary">{t(`users:roles.${row.original.role}`)}</Badge>,
    },
    {
      id: "status",
      header: t("users:fields.status"),
      meta: { label: t("users:fields.status") },
      cell: ({ row }) => <StatusBadge kind="member" status={row.original.status} />,
    },
    {
      id: "joined",
      header: t("users:fields.joined"),
      meta: { label: t("users:fields.joined") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.joined_at)}
        </span>
      ),
    },
    {
      id: "lastLogin",
      header: t("users:fields.lastLogin"),
      meta: { label: t("users:fields.lastLogin") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.last_login_at
            ? formatRelative(row.original.last_login_at)
            : t("users:neverLoggedIn")}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const m = row.original;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  disabled={update.isPending}
                  aria-label={t("users:actionsFor", { name: m.email })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-48">
              <DropdownMenuGroup>
                <DropdownMenuLabel>{t("users:fields.role")}</DropdownMenuLabel>
                <DropdownMenuRadioGroup
                  value={m.role}
                  onValueChange={(v: Role) => {
                    if (v !== m.role) update.mutate({ user: m.user_id, role: v });
                  }}
                >
                  {ROLES.map((r) => (
                    <DropdownMenuRadioItem key={r} value={r} closeOnClick>
                      {t(`users:roles.${r}`)}
                    </DropdownMenuRadioItem>
                  ))}
                </DropdownMenuRadioGroup>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                {m.status === "active" ? (
                  <DropdownMenuItem variant="destructive" onClick={() => setDisabling(m)}>
                    {t("users:disable.action")}
                  </DropdownMenuItem>
                ) : (
                  <DropdownMenuItem
                    onClick={() => update.mutate({ user: m.user_id, status: "active" })}
                  >
                    {t("users:enable")}
                  </DropdownMenuItem>
                )}
              </DropdownMenuGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];

  const filtered = Boolean(hasSearchText || q);
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(m) => m.user_id}
        pagination={pagination}
        toolbar={
          <DebouncedSearchInput
            className="w-64"
            ref={searchInput}
            value={q}
            onCommit={(next) => onSearchChange({ q: next, cursor: undefined })}
            clearSize="icon-xs"
            onHasTextChange={setHasSearchText}
            placeholder={t("users:search")}
            aria-label={t("users:search")}
          />
        }
        empty={
          filtered
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => searchInput.current?.clear()}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: UsersIcon,
                title: t("users:empty.members"),
                action: <Button onClick={onInvite}>{t("users:invite.open")}</Button>,
              }
        }
      />
      <ConfirmDialog
        open={disabling !== null}
        onOpenChange={(o) => !o && setDisabling(null)}
        title={t("users:disable.title")}
        description={t("users:disable.description", { name: disabling?.email ?? "" })}
        confirmLabel={t("users:disable.action")}
        destructive
        onConfirm={async () => {
          if (disabling) await update.mutateAsync({ user: disabling.user_id, status: "disabled" });
        }}
      />
    </>
  );
}

function InvitationsTable({ tenant, onInvite }: InvitationsTableProps) {
  const { t } = useTranslation(["users", "status", "common"]);
  const query = useQuery(invitationsQuery(tenant));
  const invitationItems = query.data?.items;
  const needsProjects = Boolean(invitationItems?.some((inv) => inv.project_ids.length > 0));
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: needsProjects,
  });
  const [revoking, setRevoking] = useState<Invitation | null>(null);
  const [searchText, setSearchText] = useState<string | undefined>();
  const [hasSearchText, setHasSearchText] = useState(false);
  const searchInput = useRef<SearchInputHandle>(null);
  const revoke = useApiMutation({
    mutationFn: (id: string) => api.members.revokeInvitation({ path: { tenant, invitation: id } }),
    invalidate: [userKeys.invitations(tenant)],
    success: t("users:revoke.done"),
  });
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id: string) => projectNameById.get(id) ?? id;
  const deferredSearch = useDeferredValue(searchText ?? "");
  const needle = deferredSearch.trim().toLowerCase();
  const hasFilters = Boolean(hasSearchText || searchText?.trim());
  let filteredInvitations: Invitation[] | undefined;
  if (invitationItems) {
    if (!needle) {
      filteredInvitations = invitationItems;
    } else {
      const loweredEmails = getLowerInvitationEmails(invitationItems);
      const matched: Invitation[] = [];
      for (let i = 0; i < invitationItems.length; i++) {
        if (loweredEmails[i]!.includes(needle)) matched.push(invitationItems[i]!);
      }
      filteredInvitations = matched;
    }
  }
  const resetFilters = () => {
    searchInput.current?.resetDraft();
    setSearchText(undefined);
  };

  const columns: ColumnDef<Invitation>[] = [
    {
      id: "email",
      header: t("users:fields.email"),
      cell: ({ row }) => <span className="font-medium">{row.original.email}</span>,
    },
    {
      id: "role",
      header: t("users:fields.role"),
      cell: ({ row }) => <Badge variant="secondary">{t(`users:roles.${row.original.role}`)}</Badge>,
    },
    {
      id: "projects",
      header: t("users:fields.projects"),
      cell: ({ row }) => {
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
      id: "expires",
      header: t("users:fields.expires"),
      cell: ({ row }) => {
        const expired = new Date(row.original.expires_at) < new Date();
        return expired ? (
          <StatusBadge kind="invitation" status="expired" />
        ) : (
          <span className="text-muted-foreground">{formatRelative(row.original.expires_at)}</span>
        );
      },
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-24 text-right" },
      cell: ({ row }) => (
        <Button variant="ghost" size="sm" onClick={() => setRevoking(row.original)}>
          {t("users:revoke.action")}
        </Button>
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={filteredInvitations}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(i) => i.id}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <DebouncedSearchInput
              className="w-60"
              ref={searchInput}
              value={searchText}
              onCommit={setSearchText}
              clearSize="icon-xs"
              onHasTextChange={setHasSearchText}
              placeholder={t("users:searchInvitations")}
              aria-label={t("users:searchInvitations")}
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
                icon: MailIcon,
                title: t("users:empty.invitations"),
                action: <Button onClick={onInvite}>{t("users:invite.open")}</Button>,
              }
        }
      />
      <ConfirmDialog
        open={revoking !== null}
        onOpenChange={(o) => !o && setRevoking(null)}
        title={t("users:revoke.title")}
        description={t("users:revoke.description", { email: revoking?.email ?? "" })}
        confirmLabel={t("users:revoke.action")}
        destructive
        onConfirm={async () => {
          if (revoking) await revoke.mutateAsync(revoking.id);
        }}
      />
    </>
  );
}
