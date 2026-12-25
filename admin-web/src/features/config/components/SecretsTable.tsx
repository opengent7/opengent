import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon, PlusIcon, SearchIcon, XIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { configKeys, secretsQuery } from "~/features/config/api";
import { SecretDialog } from "~/features/config/components/SecretDialog";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatRelative, maskSecretLast4 } from "~/lib/format";

type Secret = components["schemas"]["Secret"];

type SecretsTableProps = { tenant: string; scope: "tenant" | "project"; projectId?: string };

export function SecretsTable({ tenant, scope, projectId }: SecretsTableProps) {
  const { t } = useTranslation(["config", "common"]);
  const query = useQuery(secretsQuery(tenant, { scope, project_id: projectId }));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [editing, setEditing] = useState<Secret | "new" | null>(null);
  const [deleting, setDeleting] = useState<Secret | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const needle = deferredSearch.trim().toLowerCase();
  const remove = useApiMutation({
    mutationFn: (s: Secret) =>
      api.secrets.delete({ headers: { "X-OpenGent-Tenant": tenant }, path: { secret: s.id } }),
    invalidate: [configKeys.secrets(tenant), configKeys.providers(tenant)],
    success: t("config:secrets.deleted"),
  });
  const scopedRows = query.data?.items.filter(
    (s) => s.scope === scope && (scope === "tenant" || s.project_id === projectId),
  );
  const rows = scopedRows
    ? needle
      ? scopedRows.filter((s) =>
          [s.name, s.env_name, s.file_name, s.description]
            .filter(Boolean)
            .join(" ")
            .toLowerCase()
            .includes(needle),
        )
      : scopedRows
    : undefined;
  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const projectName = (id: string) => projectNameById.get(id) ?? id;

  const columns: ColumnDef<Secret>[] = [
    {
      id: "name",
      header: t("config:secrets.fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.name}</span>
          {row.original.description ? (
            <span className="text-muted-foreground">{row.original.description}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "type",
      header: t("config:secrets.fields.type"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <Badge variant="secondary">{t(`config:secrets.types.${row.original.type}`)}</Badge>
          {row.original.type === "env" && row.original.env_name ? (
            <div className="flex items-center gap-1">
              <span className="font-mono">{row.original.env_name}</span>
              <CopyButton value={row.original.env_name} label={row.original.env_name} />
            </div>
          ) : null}
          {row.original.type === "file" ? (
            <div className="flex items-center gap-1">
              <span className="font-mono text-muted-foreground">
                /run/opengent/secrets/{row.original.file_name}
              </span>
              <CopyButton
                value={`/run/opengent/secrets/${row.original.file_name}`}
                label={`/run/opengent/secrets/${row.original.file_name}`}
              />
            </div>
          ) : null}
        </div>
      ),
    },
    {
      id: "value",
      header: t("config:secrets.fields.value"),
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">
          {maskSecretLast4(row.original.last4)}
        </span>
      ),
    },
    ...(scope === "tenant"
      ? [
          {
            id: "projects",
            header: t("config:secrets.fields.projects"),
            meta: { label: t("config:secrets.fields.projects") },
            cell: ({ row }) =>
              row.original.allowed_project_ids.length === 0 ? (
                <span className="text-muted-foreground">{t("config:allProjects")}</span>
              ) : (
                <div className="flex flex-wrap gap-1">
                  {row.original.allowed_project_ids.map((id) => (
                    <Badge key={id} variant="outline">
                      {projectName(id)}
                    </Badge>
                  ))}
                </div>
              ),
          } satisfies ColumnDef<Secret>,
        ]
      : []),
    {
      id: "updated",
      header: t("config:secrets.fields.updated"),
      meta: { label: t("config:secrets.fields.updated") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatRelative(row.original.updated_at)}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-32 text-right" },
      cell: ({ row }) => (
        <div className="flex justify-end gap-1">
          <Button
            variant="ghost"
            size="sm"
            aria-label={t("config:secrets.editLabel", { name: row.original.name })}
            onClick={() => setEditing(row.original)}
          >
            {t("common:actions.edit")}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            aria-label={t("config:secrets.deleteLabel", { name: row.original.name })}
            onClick={() => setDeleting(row.original)}
          >
            {t("common:actions.delete")}
          </Button>
        </div>
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(s) => s.id}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <InputGroup className="w-60">
              <InputGroupInput
                aria-label={t("config:secrets.searchPlaceholder")}
                placeholder={t("config:secrets.searchPlaceholder")}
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
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("config:secrets.create")}
            </Button>
          </div>
        }
        empty={
          needle
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => setSearchText("")}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: KeyRoundIcon,
                title: t("config:secrets.empty"),
                description: t("config:secrets.emptyDescription"),
              }
        }
      />
      {editing ? (
        <SecretDialog
          tenant={tenant}
          scope={scope}
          projectId={projectId}
          initial={editing === "new" ? null : editing}
          onClose={() => setEditing(null)}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("config:secrets.deleteTitle")}
        description={t("config:secrets.deleteDescription", { name: deleting?.name ?? "" })}
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (deleting) await remove.mutateAsync(deleting);
        }}
      />
    </>
  );
}
