import type { components } from "@opengent/sdk";
import { queryOptions, useQueries, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { FolderKanbanIcon, RotateCcwIcon, SearchIcon, UsersIcon, XIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { keepPreviousPage, LIST_QUERY_GC_TIME_MS } from "~/api/queryClient";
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
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  configKeys,
  memberQuotaQuery,
  projectQuotaQuery,
  tenantQuotaQuery,
} from "~/features/config/api";
import { LimitsDialog } from "~/features/config/components/LimitsDialog";
import { QuotaLimitsForm, quotaValid } from "~/features/config/components/QuotaLimitsForm";
import { QuotaUsageCell } from "~/features/config/components/QuotaUsageCell";
import {
  PROJECT_QUOTA_KEYS,
  QUOTA_KEYS,
  type QuotaKey,
  type QuotaLimits,
  usageOf,
} from "~/features/config/quota";
import { ImageQuotaSection } from "~/features/custom-images/components/ImageQuotaCard";
import { availablePlansQuery } from "~/features/settings/api";
import { SelfServicePlansCard } from "~/features/settings/components/SelfServicePlansCard";
import { tenantKeys, tenantProjectsQuery, tenantQuery } from "~/features/tenants/api";
import { membersPageQuery } from "~/features/users/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

const QUOTA_PAGE_SIZE = 10;

function projectsPageQuery(tenant: string, cursor?: string, pageSize = QUOTA_PAGE_SIZE) {
  return queryOptions({
    queryKey: [...tenantKeys.projects(tenant), "page", pageSize, cursor ?? ""] as const,
    placeholderData: keepPreviousPage(tenantKeys.projects(tenant)),
    gcTime: LIST_QUERY_GC_TIME_MS,
    queryFn: ({ signal }) =>
      api.projects.list({
        headers: { "X-OpenGent-Tenant": tenant },
        query: {
          page_size: pageSize,
          ...(cursor ? { page_token: cursor } : {}),
        },
        signal,
      }),
  });
}

type Usage = components["schemas"]["QuotaUsage"];
type TenantScopedProps = { tenant: string };

export function QuotasPage({ tenant }: TenantScopedProps) {
  const { t } = useTranslation(["config", "nav"]);
  const tenantDetail = useQuery(tenantQuery(tenant));
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("nav:items.quotas")} />
      <TenantCard tenant={tenant} tenantData={tenantDetail.data} />
      {tenantDetail.data ? <SelfServicePlansCard tenant={tenantDetail.data} /> : null}
      <ProjectQuotas tenant={tenant} />
      <MemberQuotas tenant={tenant} />
    </div>
  );
}

function TenantCard({
  tenant,
  tenantData,
}: TenantScopedProps & { tenantData?: components["schemas"]["Tenant"] }) {
  const { t } = useTranslation(["config", "common", "settings"]);
  const query = useQuery(tenantQuotaQuery(tenant));
  const plans = useQuery({
    ...availablePlansQuery(tenantData?.id ?? ""),
    enabled: Boolean(tenantData?.id),
  });
  const planName = tenantData
    ? (plans.data?.items.find((p) => p.id === tenantData.plan_id)?.name ??
      (tenantData.plan_id === "pln_default" ? t("settings:plan.defaultName") : tenantData.plan_id))
    : undefined;
  const [draft, setDraft] = useState<QuotaLimits | null>(null);
  const save = useApiMutation({
    mutationFn: (v: QuotaLimits) =>
      api.quotas.setMemberDefaults({ body: v, headers: { "X-OpenGent-Tenant": tenant } }),
    invalidate: [configKeys.tenantQuota(tenant), configKeys.memberQuotas(tenant)],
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
          {planName ? (
            <CardDescription>{t("settings:plan.description", { plan: planName })}</CardDescription>
          ) : null}
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <dl className="grid grid-cols-[10rem_1fr] items-center gap-x-4 gap-y-3 text-xs">
            {QUOTA_KEYS.map((k) => (
              <div key={k} className="contents">
                <dt className="text-muted-foreground">{t(`config:quotas.keys.${k}`)}</dt>
                <dd>
                  <QuotaUsageCell usage={usageOf(q.tenant.usage, k)} limit={q.tenant.limits[k]} />
                </dd>
              </div>
            ))}
          </dl>
          {q.images ? <ImageQuotaSection images={q.images} /> : null}
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("config:quotas.defaultsTitle")}</CardTitle>
        </CardHeader>
        <CardContent>
          <QuotaLimitsForm
            idPrefix="member-defaults"
            value={value}
            onChange={setDraft}
            placeholders={q.member_defaults}
          />
        </CardContent>
        <CardFooter className="justify-end">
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
  override?: QuotaLimits;
};

function usageColumns(
  labels: Record<string, string>,
  keys: QuotaKey[] = QUOTA_KEYS,
): ColumnDef<Row>[] {
  return keys.map((k) => ({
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

function ProjectQuotas({ tenant }: TenantScopedProps) {
  const { t } = useTranslation(["config", "common"]);
  const [cursor, setCursor] = useState<string | undefined>();
  const [subPage, setSubPage] = useState(0);
  const [qText, setQText] = useState("");
  const debouncedQ = useDebouncedValue(qText.trim(), 250);
  const needle = debouncedQ.toLowerCase();
  const filtered = Boolean(qText.trim() || debouncedQ);

  const projectsPage = useQuery(projectsPageQuery(tenant, cursor, QUOTA_PAGE_SIZE));
  const serverPagination = useCursorPage(
    cursor,
    (next) => {
      setCursor(next);
      setSubPage(0);
    },
    projectsPage.data?.next_page_token,
    projectsPage.isPlaceholderData,
    { list: "project_quotas", tenant },
  );
  const hasServerMore = Boolean(projectsPage.data?.next_page_token) || Boolean(cursor);
  const needsFullSearch = Boolean(needle) && hasServerMore;
  const allProjects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: needsFullSearch,
  });

  const sourceItems = needsFullSearch
    ? (allProjects.data ?? projectsPage.data?.items ?? [])
    : (projectsPage.data?.items ?? []);
  const active = sourceItems.filter((p) => p.status === "active");
  const visible = needle
    ? active.filter(
        (p) => p.name.toLowerCase().includes(needle) || p.slug.toLowerCase().includes(needle),
      )
    : active;
  const maxSubPage = Math.max(0, Math.ceil(visible.length / QUOTA_PAGE_SIZE) - 1);
  const safeSubPage = Math.min(subPage, maxSubPage);
  const pageItems = visible.slice(
    safeSubPage * QUOTA_PAGE_SIZE,
    (safeSubPage + 1) * QUOTA_PAGE_SIZE,
  );
  const quotas = useQueries({ queries: pageItems.map((p) => projectQuotaQuery(tenant, p.id)) });
  const [editing, setEditing] = useState<Row | null>(null);
  const rows: Row[] = pageItems.map((p, i) => ({
    id: p.id,
    name: p.name,
    limits: quotas[i]?.data?.limits,
    usage: quotas[i]?.data?.usage,
  }));
  const hasLocalPrev = safeSubPage > 0;
  const hasLocalNext = (safeSubPage + 1) * QUOTA_PAGE_SIZE < visible.length;
  const pagination = needsFullSearch
    ? visible.length > QUOTA_PAGE_SIZE
      ? {
          hasPrev: hasLocalPrev,
          hasNext: hasLocalNext,
          onPrev: () => setSubPage(Math.max(0, safeSubPage - 1)),
          onNext: () => setSubPage(Math.min(maxSubPage, safeSubPage + 1)),
        }
      : undefined
    : hasLocalPrev || hasLocalNext || serverPagination.hasPrev || serverPagination.hasNext
      ? {
          hasPrev: hasLocalPrev || serverPagination.hasPrev,
          hasNext: hasLocalNext || serverPagination.hasNext,
          onPrev: () => {
            if (hasLocalPrev) setSubPage(safeSubPage - 1);
            else serverPagination.onPrev();
          },
          onNext: () => {
            if (hasLocalNext) setSubPage(safeSubPage + 1);
            else serverPagination.onNext();
          },
        }
      : undefined;
  const reset = () => {
    setQText("");
    setCursor(undefined);
    setSubPage(0);
  };
  const columns: ColumnDef<Row>[] = [
    {
      id: "name",
      header: t("config:quotas.project"),
      cell: ({ row }) => <span className="font-medium">{row.original.name}</span>,
    },
    ...usageColumns(
      Object.fromEntries(PROJECT_QUOTA_KEYS.map((k) => [k, t(`config:quotas.keys.${k}`)])),
      PROJECT_QUOTA_KEYS,
    ),
    editColumn({ actions: t("common:table.actions"), edit: t("common:actions.edit") }, setEditing),
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:quotas.projectsTitle")}</CardTitle>
      </CardHeader>
      <CardContent>
        <DataTable
          columns={columns}
          data={projectsPage.data ? rows : undefined}
          isPending={projectsPage.isPending}
          isRefreshing={
            (projectsPage.isFetching && !projectsPage.isPending) ||
            (needsFullSearch && allProjects.isFetching)
          }
          error={
            projectsPage.error ??
            (needsFullSearch ? allProjects.error : null) ??
            quotas.find((q) => q.error)?.error
          }
          getRowId={(r) => r.id}
          pagination={pagination}
          toolbar={
            <>
              <InputGroup className="w-64">
                <InputGroupInput
                  placeholder={t("config:quotas.searchProjects")}
                  aria-label={t("config:quotas.searchProjects")}
                  value={qText}
                  onChange={(e) => {
                    setQText(e.target.value);
                    setSubPage(0);
                  }}
                />
                <InputGroupAddon>
                  <SearchIcon />
                </InputGroupAddon>
                {qText ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      aria-label={t("common:actions.clear")}
                      onClick={reset}
                    >
                      <XIcon />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
              {filtered ? (
                <Button variant="ghost" size="sm" onClick={reset}>
                  <RotateCcwIcon data-icon="inline-start" />
                  {t("common:actions.resetFilters")}
                </Button>
              ) : null}
            </>
          }
          empty={
            needle
              ? {
                  icon: SearchIcon,
                  title: t("common:table.noMatch"),
                  action: (
                    <Button variant="outline" size="sm" onClick={reset}>
                      {t("common:actions.resetFilters")}
                    </Button>
                  ),
                }
              : { icon: FolderKanbanIcon, title: t("config:quotas.noProjects") }
          }
        />
      </CardContent>
      {editing ? (
        <LimitsDialog
          title={t("config:quotas.editProject", { name: editing.name })}
          description={t("config:quotas.editProjectHelp")}
          initial={editing.limits ?? {}}
          save={(v) =>
            api.quotas.setProject({
              path: { project: editing.id },
              body: v,
              headers: { "X-OpenGent-Tenant": tenant },
            })
          }
          invalidate={configKeys.projectQuota(tenant, editing.id)}
          onClose={() => setEditing(null)}
          keys={PROJECT_QUOTA_KEYS}
        />
      ) : null}
    </Card>
  );
}

function MemberQuotas({ tenant }: TenantScopedProps) {
  const { t } = useTranslation(["config", "common"]);
  const [cursor, setCursor] = useState<string | undefined>();
  const [subPage, setSubPage] = useState(0);
  const [qText, setQText] = useState("");
  const q = useDebouncedValue(qText.trim(), 250) || undefined;
  const tenantQuota = useQuery(tenantQuotaQuery(tenant));
  const members = useQuery(membersPageQuery(tenant, cursor, q, QUOTA_PAGE_SIZE));
  const serverPagination = useCursorPage(
    cursor,
    (next) => {
      setCursor(next);
      setSubPage(0);
    },
    members.data?.next_page_token,
    members.isPlaceholderData,
    { list: "member_quotas", tenant, q: q ?? "" },
  );
  const active = (members.data?.items ?? []).filter((m) => m.status === "active");
  const maxSubPage = Math.max(0, Math.ceil(active.length / QUOTA_PAGE_SIZE) - 1);
  const safeSubPage = Math.min(subPage, maxSubPage);
  const pageItems = active.slice(
    safeSubPage * QUOTA_PAGE_SIZE,
    (safeSubPage + 1) * QUOTA_PAGE_SIZE,
  );
  const quotas = useQueries({ queries: pageItems.map((m) => memberQuotaQuery(tenant, m.user_id)) });
  const [editing, setEditing] = useState<Row | null>(null);
  const rows: Row[] = pageItems.map((m, i) => ({
    id: m.user_id,
    name: m.name || m.email,
    email: m.email,
    limits: quotas[i]?.data?.effective,
    usage: quotas[i]?.data?.usage,
    override: quotas[i]?.data?.override,
  }));
  const hasLocalPrev = safeSubPage > 0;
  const hasLocalNext = (safeSubPage + 1) * QUOTA_PAGE_SIZE < active.length;
  const pagination = {
    hasPrev: hasLocalPrev || serverPagination.hasPrev,
    hasNext: hasLocalNext || serverPagination.hasNext,
    onPrev: () => {
      if (hasLocalPrev) setSubPage(safeSubPage - 1);
      else serverPagination.onPrev();
    },
    onNext: () => {
      if (hasLocalNext) setSubPage(safeSubPage + 1);
      else serverPagination.onNext();
    },
  };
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
    editColumn({ actions: t("common:table.actions"), edit: t("common:actions.edit") }, setEditing),
  ];
  const filtered = Boolean(qText.trim() || q);
  const reset = () => {
    setQText("");
    setCursor(undefined);
    setSubPage(0);
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("config:quotas.membersTitle")}</CardTitle>
      </CardHeader>
      <CardContent>
        <DataTable
          columns={columns}
          data={members.data ? rows : undefined}
          isPending={members.isPending}
          isRefreshing={members.isFetching && !members.isPending}
          error={members.error ?? quotas.find((item) => item.error)?.error}
          getRowId={(r) => r.id}
          pagination={pagination}
          toolbar={
            <>
              <InputGroup className="w-64">
                <InputGroupInput
                  placeholder={t("config:quotas.searchMembers")}
                  aria-label={t("config:quotas.searchMembers")}
                  value={qText}
                  onChange={(e) => {
                    setQText(e.target.value);
                    setCursor(undefined);
                    setSubPage(0);
                  }}
                />
                <InputGroupAddon>
                  <SearchIcon />
                </InputGroupAddon>
                {qText ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      aria-label={t("common:actions.clear")}
                      onClick={reset}
                    >
                      <XIcon />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
              </InputGroup>
              {filtered ? (
                <Button variant="ghost" size="sm" onClick={reset}>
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
                  title: t("common:table.noMatch"),
                  action: (
                    <Button variant="outline" size="sm" onClick={reset}>
                      {t("common:actions.resetFilters")}
                    </Button>
                  ),
                }
              : { icon: UsersIcon, title: t("config:quotas.noMembers") }
          }
        />
      </CardContent>
      {editing ? (
        <LimitsDialog
          title={t("config:quotas.editMember", { name: editing.name })}
          description={t("config:quotas.editMemberHelp")}
          initial={editing.override ?? {}}
          placeholders={tenantQuota.data?.member_defaults}
          save={(v) =>
            api.quotas.setMember({
              path: { tenant, user: editing.id },
              body: v,
              headers: { "X-OpenGent-Tenant": tenant },
            })
          }
          invalidate={configKeys.memberQuota(tenant, editing.id)}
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
