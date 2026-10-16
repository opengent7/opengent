import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { NetworkIcon, PlusIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { configKeys, egressRulesQuery } from "~/features/config/api";
import { EgressRuleDialog } from "~/features/config/components/EgressRuleDialog";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Rule = components["schemas"]["EgressRule"];
type EgressRulesTableProps = { tenant: string; projectId?: string };

/** 出站规则：不指定项目时为租户级与全部项目级规则；指定项目时为该项目适用的规则。 */
export function EgressRulesTable({ tenant, projectId }: EgressRulesTableProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["config", "common"]);
  const query = useQuery(egressRulesQuery(tenant, projectId));
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState<Rule | null>(null);
  const remove = useApiMutation({
    mutationFn: (r: Rule) => api.egress.deleteRule({ path: { rule: r.id } }),
    invalidate: [configKeys.egress(tenant)],
    success: t("config:egress.ruleDeleted"),
  });
  const projectName = (id?: string) =>
    id ? (projects.data?.find((p) => p.id === id)?.name ?? id) : t("config:egress.tenantScope");
  const columns: ColumnDef<Rule>[] = [
    {
      id: "target",
      header: t("config:egress.fields.target"),
      cell: ({ row }) => (
        <span className="flex items-center gap-1.5 font-mono">
          {row.original.domain || row.original.cidr}
          {row.original.private ? (
            <TriangleAlertIcon
              className="size-3.5 text-warning-foreground"
              aria-label={t("config:egress.private")}
            />
          ) : null}
        </span>
      ),
    },
    {
      id: "ports",
      header: t("config:egress.fields.ports"),
      cell: ({ row }) => <span className="tabular-nums">{row.original.ports.join(", ")}</span>,
    },
    {
      id: "action",
      header: t("config:egress.fields.action"),
      cell: ({ row }) => (
        <Badge variant={row.original.action === "deny" ? "destructive" : "secondary"}>
          {t(`config:egress.actions.${row.original.action}`)}
        </Badge>
      ),
    },
    {
      id: "scope",
      header: t("config:egress.fields.scope"),
      cell: ({ row }) => projectName(row.original.project_id),
    },
    {
      id: "source",
      header: t("config:egress.fields.source"),
      meta: { label: t("config:egress.fields.source") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {t(`config:egress.sources.${row.original.source}`)}
        </span>
      ),
    },
    {
      id: "expires",
      header: t("config:egress.fields.expires"),
      meta: { label: t("config:egress.fields.expires") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.expires_at
            ? formatDateTime(row.original.expires_at)
            : t("config:egress.permanent")}
        </span>
      ),
    },
    {
      id: "description",
      header: t("config:egress.fields.description"),
      meta: { label: t("config:egress.fields.description") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">{row.original.description || "—"}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-20 text-right" },
      cell: ({ row }) =>
        projectId && !row.original.project_id ? null : (
          <Button
            variant="ghost"
            size="sm"
            aria-label={t("config:egress.deleteLabel", {
              target: row.original.domain || row.original.cidr,
            })}
            onClick={() => setDeleting(row.original)}
          >
            {t("common:actions.delete")}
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
        getRowId={(r) => r.id}
        toolbar={
          <Button size="sm" onClick={() => setAdding(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("config:egress.addRule")}
          </Button>
        }
        empty={{
          icon: NetworkIcon,
          title: t("config:egress.noRules"),
          description: t("config:egress.noRulesDescription"),
        }}
      />
      {adding ? (
        <EgressRuleDialog tenant={tenant} projectId={projectId} onClose={() => setAdding(false)} />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => !o && setDeleting(null)}
        title={t("config:egress.deleteTitle")}
        description={t("config:egress.deleteDescription", {
          target: deleting?.domain || deleting?.cidr || "",
        })}
        confirmLabel={t("common:actions.delete")}
        destructive
        onConfirm={async () => {
          if (deleting) await remove.mutateAsync(deleting);
        }}
      />
    </>
  );
}
