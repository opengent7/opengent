import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { MailIcon, MoreHorizontalIcon, UserPlusIcon, UsersIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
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
import { useMe } from "~/features/shell/context";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { InviteMemberDialog } from "~/features/users/components/InviteMemberDialog";
import { invitationsQuery, membersPageQuery, userKeys } from "~/features/users/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatRelative } from "~/lib/format";

type Member = components["schemas"]["TenantMember"];
type Invitation = components["schemas"]["Invitation"];
type Role = Member["role"];
const ROLES: Role[] = ["tenant_admin", "member", "auditor"];

type UsersPageProps = {
  tenant: string;
  tab: "members" | "invitations";
  cursor?: string;
};
type MembersTableProps = {
  tenant: string;
  cursor?: string;
  setCursor: (cursor: string | undefined) => void;
  onInvite: () => void;
};
type InvitationsTableProps = { tenant: string };

/** 租户用户（需求文档 §10.2.10）：成员列表、邀请、修改租户角色、停用 / 恢复；待接受的邀请。 */
export function UsersPage({ tenant, tab, cursor }: UsersPageProps) {
  const { t } = useTranslation(["users", "nav", "common"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/users" });
  const [inviteOpen, setInviteOpen] = useState(false);
  const setSearch = (s: { tab?: UsersPageProps["tab"]; cursor?: string }) =>
    void navigate({ search: (prev) => ({ ...prev, ...s }), replace: true });

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.users")}
        description={t("nav:descriptions.users")}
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
          <MembersTable
            tenant={tenant}
            cursor={cursor}
            setCursor={(c) => setSearch({ cursor: c })}
            onInvite={() => setInviteOpen(true)}
          />
        </TabsContent>
        <TabsContent value="invitations" className="pt-4">
          <InvitationsTable tenant={tenant} />
        </TabsContent>
      </Tabs>
      <InviteMemberDialog tenant={tenant} open={inviteOpen} onOpenChange={setInviteOpen} />
    </div>
  );
}

function MembersTable({ tenant, cursor, setCursor, onInvite }: MembersTableProps) {
  const { formatDate } = useTimeZoneFormats();
  const { t } = useTranslation(["users", "common"]);
  const me = useMe();
  const query = useQuery(membersPageQuery(tenant, cursor));
  const pagination = useCursorPage(
    cursor,
    setCursor,
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "tenant_members", tenant },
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
          <span className="text-muted-foreground">{row.original.email}</span>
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

  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(m) => m.user_id}
        pagination={pagination}
        empty={{
          icon: UsersIcon,
          title: t("users:empty.members"),
          action: <Button onClick={onInvite}>{t("users:invite.open")}</Button>,
        }}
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

function InvitationsTable({ tenant }: InvitationsTableProps) {
  const { t } = useTranslation(["users", "common"]);
  const query = useQuery(invitationsQuery(tenant));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [revoking, setRevoking] = useState<Invitation | null>(null);
  const revoke = useApiMutation({
    mutationFn: (id: string) => api.members.revokeInvitation({ path: { tenant, invitation: id } }),
    invalidate: [userKeys.invitations(tenant)],
    success: t("users:revoke.done"),
  });
  const projectName = (id: string) => projects.data?.find((p) => p.id === id)?.name ?? id;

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
      cell: ({ row }) =>
        row.original.project_ids.length === 0 ? (
          <span className="text-muted-foreground">—</span>
        ) : (
          <div className="flex flex-wrap gap-1">
            {row.original.project_ids.map((id) => (
              <Badge key={id} variant="outline">
                {projectName(id)}
              </Badge>
            ))}
          </div>
        ),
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
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(i) => i.id}
        empty={{ icon: MailIcon, title: t("users:empty.invitations") }}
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
