import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon, PlusIcon, SearchIcon, XIcon } from "lucide-react";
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
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useMemberNames } from "~/features/projects/api";
import { serviceAccountKeys, serviceAccountsQuery } from "~/features/service-accounts/api";
import { ServiceAccountDialog } from "~/features/service-accounts/components/ServiceAccountDialog";
import { ServiceAccountDetail } from "~/features/service-accounts/components/ServiceAccountDetail";
import { SDKExamples } from "~/features/service-accounts/components/SDKExamples";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatNumber } from "~/lib/format";

type Account = components["schemas"]["ServiceAccount"];
type ServiceAccountsPageProps = {
  tenant: string;
  selectedId?: string;
  onSelectedIdChange?: (id: string | undefined) => void;
};

export function ServiceAccountsPage({
  tenant,
  selectedId,
  onSelectedIdChange,
}: ServiceAccountsPageProps) {
  const { t } = useTranslation(["serviceAccounts", "common"]);
  const { formatDate } = useTimeZoneFormats();
  const accounts = useQuery(serviceAccountsQuery(tenant));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const projectsById = new Map(projects.data?.map((project) => [project.id, project]));
  const creatorUserIds = (accounts.data?.items ?? [])
    .map((a) => a.created_by)
    .filter((id): id is string => Boolean(id?.startsWith("usr_")));
  const members = useMemberNames(tenant, creatorUserIds);
  const [editing, setEditing] = useState<Account | "new" | null>(null);
  const [localSelected, setLocalSelected] = useState<string | null>(null);
  const selected = onSelectedIdChange ? (selectedId ?? null) : localSelected;
  const setSelected = (next: string | null) => {
    if (onSelectedIdChange) onSelectedIdChange(next ?? undefined);
    else setLocalSelected(next);
  };
  const [disabling, setDisabling] = useState<Account | null>(null);
  const [searchText, setSearchText] = useState("");
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const needle = searchText.trim().toLowerCase();
  const hasFilters = Boolean(needle) || statusFilter !== "all";
  const filteredAccounts = accounts.data?.items.filter((a) => {
    if (statusFilter !== "all" && a.status !== statusFilter) return false;
    if (!needle) return true;
    const hay = [a.name, a.id, a.description, a.role, t(`serviceAccounts:roles.${a.role}`)]
      .filter(Boolean)
      .join(" ")
      .toLowerCase();
    return hay.includes(needle);
  });
  const update = useApiMutation({
    mutationFn: ({ id, status }: { id: string; status: Account["status"] }) =>
      api.serviceAccounts.update({
        path: { service_account: id },
        body: { status },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidate: [serviceAccountKeys.all(tenant)],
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
      cell: ({ row }) =>
        row.original.role === "tenant_admin" ? (
          t("serviceAccounts:allProjects")
        ) : (
          <div className="flex flex-wrap gap-1">
            {row.original.project_ids.map((id) => (
              <Badge key={id} variant="outline">
                {projectsById.get(id)?.name ?? id}
              </Badge>
            ))}
          </div>
        ),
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
        isPending={accounts.isPending || projects.isPending}
        error={accounts.error ?? projects.error}
        onRetry={() => {
          void accounts.refetch();
          void projects.refetch();
        }}
        getRowId={(account) => account.id}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <InputGroup className="w-60">
              <InputGroupInput
                aria-label={t("serviceAccounts:searchPlaceholder")}
                placeholder={t("serviceAccounts:searchPlaceholder")}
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
            <OptionSelect
              label={t("serviceAccounts:fields.status")}
              value={statusFilter}
              className="w-32"
              options={[
                { value: "all", label: t("serviceAccounts:allStatuses") },
                { value: "active", label: t("serviceAccounts:statuses.active") },
                { value: "disabled", label: t("serviceAccounts:statuses.disabled") },
              ]}
              onChange={setStatusFilter}
            />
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
                      setSearchText("");
                      setStatusFilter("all");
                    }}
                  >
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
        <ServiceAccountDialog
          tenant={tenant}
          account={editing === "new" ? undefined : editing}
          onClose={() => setEditing(null)}
          onSaved={(account) => {
            if (editing === "new") setSelected(account.id);
          }}
        />
      ) : null}
      {selected ? (
        <ServiceAccountDetail
          key={`${tenant}:${selected}`}
          tenant={tenant}
          id={selected}
          onClose={() => setSelected(null)}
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
