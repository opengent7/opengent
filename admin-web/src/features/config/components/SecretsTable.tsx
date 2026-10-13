import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { KeyRoundIcon, PlusIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { configKeys, secretsQuery } from "~/features/config/api";
import { SecretDialog } from "~/features/config/components/SecretDialog";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatRelative } from "~/lib/format";

type Secret = components["schemas"]["Secret"];

type SecretsTableProps = { tenant: string; scope: "tenant" | "project"; projectId?: string };

/** 租户级或项目级密钥（只写不读，只显示末 4 位）。 */
export function SecretsTable({ tenant, scope, projectId }: SecretsTableProps) {
  const { t } = useTranslation(["config", "common"]);
  const query = useQuery(secretsQuery(tenant, { scope, project_id: projectId }));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [editing, setEditing] = useState<Secret | "new" | null>(null);
  const [deleting, setDeleting] = useState<Secret | null>(null);
  const remove = useApiMutation({
    mutationFn: (s: Secret) => api.secrets.delete({ path: { secret: s.id } }),
    invalidate: [configKeys.secrets(tenant)],
    success: t("config:secrets.deleted"),
  });
  // 指定 project_id 时接口返回该项目可用的全部密钥（含租户级），这里只列本作用域的。
  const rows = query.data?.items.filter(
    (s) => s.scope === scope && (scope === "tenant" || s.project_id === projectId),
  );
  const projectName = (id: string) => projects.data?.find((p) => p.id === id)?.name ?? id;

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
          {row.original.type === "env" ? (
            <span className="font-mono">{row.original.env_name}</span>
          ) : null}
          {row.original.type === "file" ? (
            <span className="font-mono text-muted-foreground">
              /run/opengent/secrets/{row.original.file_name}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "value",
      header: t("config:secrets.fields.value"),
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">••••{row.original.last4}</span>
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
          <Button size="sm" onClick={() => setEditing("new")}>
            <PlusIcon data-icon="inline-start" />
            {t("config:secrets.create")}
          </Button>
        }
        empty={{
          icon: KeyRoundIcon,
          title: t("config:secrets.empty"),
          description: t("config:secrets.emptyDescription"),
        }}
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
