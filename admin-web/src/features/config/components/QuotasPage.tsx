import type { components } from "@opengent/sdk";
import { useQueries, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { FolderKanbanIcon, UsersIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { PageHeader } from "~/components/PageHeader";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  configKeys,
  memberQuotaQuery,
  projectQuotaQuery,
  tenantQuotaQuery,
} from "~/features/config/api";
import { QuotaLimitsForm, quotaValid } from "~/features/config/components/QuotaLimitsForm";
import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import { QUOTA_KEYS, type QuotaLimits, usageOf } from "~/features/config/quota";
import { allTenantMembersQuery } from "~/features/projects/api";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Usage = components["schemas"]["QuotaUsage"];

/** 配额（需求文档 §10.2.8、§6.6）：租户上限与用量、成员默认配额、项目配额、成员单独配额。 */
export function QuotasPage({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["config", "nav"]);
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.quotas")} description={t("nav:descriptions.quotas")} />
      <TenantCard tenant={tenant} />
      <ProjectQuotas tenant={tenant} />
      <MemberQuotas tenant={tenant} />
    </div>
  );
}

function TenantCard({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["config", "common"]);
  const query = useQuery(tenantQuotaQuery(tenant));
  const [draft, setDraft] = useState<QuotaLimits | null>(null);
  const save = useApiMutation({
    mutationFn: (v: QuotaLimits) => api.quotas.setMemberDefaults({ body: v }),
    invalidate: [configKeys.quotas(tenant)],
    success: t("config:quotas.saved"),
    onSuccess: () => setDraft(null),
  });
  if (query.isPending) return <Skeleton className="h-48" />;
  if (query.isError) return <ErrorAlert error={query.error} />;
  const q = query.data;
  const value = draft ?? q.admin_member_defaults;
  return (
    <div className="grid gap-4 lg:grid-cols-2">
      <Card>
        <CardHeader>
          <CardTitle>{t("config:quotas.tenantTitle")}</CardTitle>
          <CardDescription>{t("config:quotas.tenantDescription")}</CardDescription>
        </CardHeader>
        <CardContent>
          <dl className="grid grid-cols-[8rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
            {QUOTA_KEYS.map((k) => (
              <div key={k} className="contents">
                <dt className="text-muted-foreground">{t(`config:quotas.keys.${k}`)}</dt>
                <dd>
                  <QuotaUsageCell usage={usageOf(q.tenant.usage, k)} limit={q.tenant.limits[k]} />
                </dd>
              </div>
            ))}
          </dl>
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("config:quotas.defaultsTitle")}</CardTitle>
          <CardDescription>{t("config:quotas.defaultsDescription")}</CardDescription>
        </CardHeader>
        <CardContent>
          <QuotaLimitsForm
            idPrefix="member-defaults"
            value={value}
            onChange={setDraft}
            placeholders={q.member_defaults}
          />
        </CardContent>
        <CardFooter className="justify-end pt-4">
          <Button
            disabled={!draft || !quotaValid(draft) || save.isPending}
            onClick={() => draft && save.mutate(draft)}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </CardFooter>
      </Card>
    </div>
  );
}

type Row = {
  id: string;
  name: string;
  email?: string;
  limits?: QuotaLimits;
  usage?: Usage;
  error?: unknown;
};

function usageColumns(labels: Record<string, string>): ColumnDef<Row>[] {
  return QUOTA_KEYS.map((k) => ({
    id: k,
    header: labels[k],
    cell: ({ row }) =>
      row.original.usage ? (
        <QuotaUsageCell usage={usageOf(row.original.usage, k)} limit={row.original.limits?.[k]} />
      ) : (
        <Skeleton className="h-4 w-16" />
      ),
  }));
}

function ProjectQuotas({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["config", "common"]);
  const projects = useQuery(tenantProjectsQuery(tenant));
  const active = (projects.data ?? []).filter((p) => p.status === "active");
  const quotas = useQueries({ queries: active.map((p) => projectQuotaQuery(tenant, p.id)) });
  const [editing, setEditing] = useState<Row | null>(null);
  const rows: Row[] = active.map((p, i) => ({
    id: p.id,
    name: p.name,
    limits: quotas[i]?.data?.limits,
    usage: quotas[i]?.data?.usage,
  }));
  const columns: ColumnDef<Row>[] = [
    {
      id: "name",
      header: t("config:quotas.project"),
      cell: ({ row }) => <span className="font-medium">{row.original.name}</span>,
    },
    ...usageColumns(Object.fromEntries(QUOTA_KEYS.map((k) => [k, t(`config:quotas.keys.${k}`)]))),
    editColumn({ actions: t("common:table.actions"), edit: t("common:actions.edit") }, setEditing),
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:quotas.projectsTitle")}</CardTitle>
        <CardDescription>{t("config:quotas.projectsDescription")}</CardDescription>
      </CardHeader>
      <CardContent>
        <DataTable
          columns={columns}
          data={projects.data ? rows : undefined}
          isPending={projects.isPending}
          error={projects.error ?? quotas.find((q) => q.error)?.error}
          getRowId={(r) => r.id}
          empty={{ icon: FolderKanbanIcon, title: t("config:quotas.noProjects") }}
        />
      </CardContent>
      {editing ? (
        <LimitsDialog
          title={t("config:quotas.editProject", { name: editing.name })}
          description={t("config:quotas.editProjectHelp")}
          initial={editing.limits ?? {}}
          save={(v) => api.quotas.setProject({ path: { project: editing.id }, body: v })}
          invalidate={configKeys.quotas(tenant)}
          onClose={() => setEditing(null)}
        />
      ) : null}
    </Card>
  );
}

function MemberQuotas({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["config", "common"]);
  const members = useQuery(allTenantMembersQuery(tenant));
  const active = (members.data ?? []).filter((m) => m.status === "active");
  const quotas = useQueries({ queries: active.map((m) => memberQuotaQuery(tenant, m.user_id)) });
  const [editing, setEditing] = useState<(Row & { override?: QuotaLimits }) | null>(null);
  const rows = active.map((m, i) => ({
    id: m.user_id,
    name: m.name || m.email,
    email: m.email,
    limits: quotas[i]?.data?.effective,
    usage: quotas[i]?.data?.usage,
    override: quotas[i]?.data?.override,
  }));
  const columns: ColumnDef<Row>[] = [
    {
      id: "name",
      header: t("config:quotas.member"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.name}</span>
          <span className="text-muted-foreground">{row.original.email}</span>
        </div>
      ),
    },
    ...usageColumns(Object.fromEntries(QUOTA_KEYS.map((k) => [k, t(`config:quotas.keys.${k}`)]))),
    editColumn({ actions: t("common:table.actions"), edit: t("common:actions.edit") }, (r) =>
      setEditing(rows.find((x) => x.id === r.id) ?? null),
    ),
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:quotas.membersTitle")}</CardTitle>
        <CardDescription>{t("config:quotas.membersDescription")}</CardDescription>
      </CardHeader>
      <CardContent>
        <DataTable
          columns={columns}
          data={members.data ? rows : undefined}
          isPending={members.isPending}
          error={members.error ?? quotas.find((q) => q.error)?.error}
          getRowId={(r) => r.id}
          empty={{ icon: UsersIcon, title: t("config:quotas.noMembers") }}
        />
      </CardContent>
      {editing ? (
        <LimitsDialog
          title={t("config:quotas.editMember", { name: editing.name })}
          description={t("config:quotas.editMemberHelp")}
          initial={editing.override ?? {}}
          save={(v) => api.quotas.setMember({ path: { tenant, user: editing.id }, body: v })}
          invalidate={configKeys.quotas(tenant)}
          onClose={() => setEditing(null)}
        />
      ) : null}
    </Card>
  );
}

function editColumn(
  label: { actions: string; edit: string },
  onEdit: (r: Row) => void,
): ColumnDef<Row> {
  return {
    id: "actions",
    header: () => <span className="sr-only">{label.actions}</span>,
    meta: { className: "w-20 text-right" },
    cell: ({ row }) => (
      <Button
        variant="ghost"
        size="sm"
        aria-label={`${label.edit} ${row.original.name}`}
        onClick={() => onEdit(row.original)}
      >
        {label.edit}
      </Button>
    ),
  };
}

function LimitsDialog({
  title,
  description,
  initial,
  save,
  invalidate,
  onClose,
}: {
  title: string;
  description: string;
  initial: QuotaLimits;
  save: (v: QuotaLimits) => Promise<unknown>;
  invalidate: readonly unknown[];
  onClose: () => void;
}) {
  const { t } = useTranslation(["config", "common"]);
  const [value, setValue] = useState<QuotaLimits>(initial);
  const m = useApiMutation({
    mutationFn: save,
    invalidate: [invalidate],
    success: t("config:quotas.saved"),
    onSuccess: onClose,
  });
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <QuotaLimitsForm idPrefix="quota-edit" value={value} onChange={setValue} />
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={!quotaValid(value) || m.isPending} onClick={() => m.mutate(value)}>
            {m.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
