import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  Building2Icon,
  MoreHorizontalIcon,
  PlusIcon,
  RotateCcwIcon,
  SearchIcon,
  XIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { FilterSelect } from "~/components/FilterSelect";
import { PageHeader } from "~/components/PageHeader";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { meKeys } from "~/features/auth/api";
import {
  platformKeys,
  plansQuery,
  tenantPageQuery,
  useRestoreTenant,
} from "~/features/platform/api";
import { CreateTenantDialog } from "~/features/platform/components/CreateTenantDialog";
import { TenantPlanDialog } from "~/features/platform/components/TenantPlanDialog";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Tenant = components["schemas"]["Tenant"];
type TenantStatusFilter = "active" | "suspended" | "deleting";
export type TenantsSearch = {
  q?: string;
  status?: TenantStatusFilter;
  plan?: string;
  cursor?: string;
};
type TenantsPageProps = { search: TenantsSearch };
const TENANT_STATUSES: readonly TenantStatusFilter[] = ["active", "suspended", "deleting"];

export function TenantsPage({ search }: TenantsPageProps) {
  const { formatDate, formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["platform", "nav", "common", "status"]);
  const navigate = useNavigate({ from: "/platform/tenants" });
  const setSearch = (patch: Partial<TenantsSearch>) =>
    void navigate({ search: { ...search, cursor: undefined, ...patch }, replace: true });
  const qFilter = useSyncedDebouncedFilter(search.q, (q) => setSearch({ q }));
  const query = useQuery(tenantPageQuery(search.cursor, search.q, search.status, search.plan));
  const plans = useQuery(plansQuery());
  const pagination = useCursorPage(
    search.cursor,
    (c) => void navigate({ search: { ...search, cursor: c }, replace: true }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    {
      list: "platform_tenants",
      q: search.q ?? "",
      status: search.status ?? "",
      plan: search.plan ?? "",
    },
  );
  const restore = useRestoreTenant();
  const [restoring, setRestoring] = useState<Tenant | null>(null);
  const [creating, setCreating] = useState(false);
  const [planOf, setPlanOf] = useState<Tenant | null>(null);
  const [suspending, setSuspending] = useState<Tenant | null>(null);
  const [suspendReason, setSuspendReason] = useState("");
  const queryClient = useQueryClient();
  const invalidate = [platformKeys.tenants(), platformKeys.overviewAll(), meKeys.me()];
  const suspend = useApiMutation({
    mutationFn: ({ tenant: x, reason }: { tenant: Tenant; reason?: string }) =>
      api.tenants.suspend({ path: { tenant: x.id }, body: reason ? { reason } : {} }),
    invalidate,
    onSuccess: (_, { tenant: x }) =>
      queryClient.invalidateQueries({ queryKey: tenantKeys.detail(x.slug) }),
    success: (_, { tenant: x }) => t("platform:tenants.suspended", { name: x.name }),
  });
  const resume = useApiMutation({
    mutationFn: (x: Tenant) => api.tenants.resume({ path: { tenant: x.id }, body: {} }),
    invalidate,
    onSuccess: (_, x) => queryClient.invalidateQueries({ queryKey: tenantKeys.detail(x.slug) }),
    success: (_, x) => t("platform:tenants.resumed", { name: x.name }),
  });
  const planNameById = new Map((plans.data?.items ?? []).map((p) => [p.id, p.name]));
  const planName = (id: string) => planNameById.get(id) ?? id;
  const columns: ColumnDef<Tenant>[] = [
    {
      id: "name",
      header: t("platform:tenants.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          {row.original.status === "deleting" ? (
            <span className="font-medium text-muted-foreground">{row.original.name}</span>
          ) : (
            <Link
              to="/t/$tenantSlug"
              params={{ tenantSlug: row.original.slug }}
              className="font-medium hover:underline"
            >
              {row.original.name}
            </Link>
          )}
          <span className="font-mono text-muted-foreground">{row.original.slug}</span>
        </div>
      ),
    },
    {
      id: "status",
      header: t("platform:tenants.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-1">
          <StatusBadge kind="tenant" status={row.original.status} />
          {row.original.status === "deleting" && row.original.delete_after ? (
            <span className="text-muted-foreground">
              {t("platform:tenants.deleteAfter", {
                when: formatDateTime(row.original.delete_after),
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "plan",
      header: t("platform:tenants.plan"),
      cell: ({ row }) => planName(row.original.plan_id),
    },
    {
      id: "overrides",
      header: t("platform:tenants.overrides"),
      meta: { label: t("platform:tenants.overrides") },
      cell: ({ row }) => {
        const n = Object.keys(row.original.quota_overrides).length;
        return (
          <span className="text-muted-foreground">
            {n ? t("platform:tenants.overrideCount", { count: n }) : "—"}
          </span>
        );
      },
    },
    {
      id: "created",
      header: t("platform:tenants.created_at"),
      meta: { label: t("platform:tenants.created_at") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDate(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const x = row.original;
        return (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("platform:actionsFor", { name: x.name })}
                />
              }
            >
              <MoreHorizontalIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-48">
              <DropdownMenuGroup>
                <DropdownMenuItem
                  disabled={x.status === "deleting"}
                  render={<Link to="/t/$tenantSlug" params={{ tenantSlug: x.slug }} />}
                >
                  {t("platform:tenants.enterView")}
                </DropdownMenuItem>
                <DropdownMenuItem disabled={x.status === "deleting"} onClick={() => setPlanOf(x)}>
                  {t("platform:tenants.changePlan")}
                </DropdownMenuItem>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                {x.status === "active" ? (
                  <DropdownMenuItem variant="destructive" onClick={() => setSuspending(x)}>
                    {t("platform:tenants.suspend")}
                  </DropdownMenuItem>
                ) : x.status === "suspended" ? (
                  <DropdownMenuItem onClick={() => resume.mutate(x)}>
                    {t("platform:tenants.resume")}
                  </DropdownMenuItem>
                ) : x.status === "deleting" ? (
                  <DropdownMenuItem onClick={() => setRestoring(x)}>
                    {t("platform:tenants.restore")}
                  </DropdownMenuItem>
                ) : null}
              </DropdownMenuGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];
  const filtered = Boolean(qFilter.text.trim() || search.q || search.status || search.plan);
  const resetFilters = () => {
    qFilter.clear();
    setSearch({ q: undefined, status: undefined, plan: undefined });
  };
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.tenants")}
        actions={
          <Button onClick={() => setCreating(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:tenants.create")}
          </Button>
        }
      />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(x) => x.id}
        isRowClickable={(row) => row.status !== "deleting"}
        onRowClick={(row) => {
          if (row.status === "deleting") return;
          void navigate({ to: "/t/$tenantSlug", params: { tenantSlug: row.slug } });
        }}
        pagination={pagination}
        toolbar={
          <>
            <InputGroup className="w-64">
              <InputGroupInput
                placeholder={t("platform:tenants.search")}
                aria-label={t("platform:tenants.search")}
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
              label={t("platform:tenants.status")}
              allLabel={t("platform:tenants.allStatuses")}
              value={search.status}
              options={TENANT_STATUSES.map((s) => ({
                value: s,
                label: t(`status:tenant.${s}`),
              }))}
              onChange={(s) => setSearch({ status: s as TenantStatusFilter | undefined })}
            />
            {(plans.data?.items.length ?? 0) > 0 ? (
              <FilterSelect
                label={t("platform:tenants.plan")}
                allLabel={t("platform:tenants.allPlans")}
                value={search.plan}
                options={(plans.data?.items ?? []).map((p) => ({
                  value: p.id,
                  label: p.name,
                }))}
                onChange={(plan) => setSearch({ plan })}
              />
            ) : null}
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
                title: t("common:table.noMatch"),
                action: (
                  <Button variant="outline" size="sm" onClick={resetFilters}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: Building2Icon,
                title: t("platform:tenants.empty"),
                action: (
                  <Button onClick={() => setCreating(true)}>
                    <PlusIcon data-icon="inline-start" />
                    {t("platform:tenants.emptyAction")}
                  </Button>
                ),
              }
        }
      />
      {creating ? <CreateTenantDialog onClose={() => setCreating(false)} /> : null}
      {planOf ? <TenantPlanDialog tenant={planOf} onClose={() => setPlanOf(null)} /> : null}
      {restoring ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setRestoring(null)}
          title={t("platform:tenants.restore")}
          description={t("platform:tenants.restoreHelp", { name: restoring.name })}
          confirmLabel={t("platform:tenants.restore")}
          onConfirm={() => restore.mutateAsync(restoring)}
        />
      ) : null}
      <ConfirmDialog
        open={suspending !== null}
        onOpenChange={(o) => {
          if (!o) {
            setSuspending(null);
            setSuspendReason("");
          }
        }}
        title={t("platform:tenants.suspendTitle")}
        description={t("platform:tenants.suspendDescription", { name: suspending?.name ?? "" })}
        confirmLabel={t("platform:tenants.suspend")}
        destructive
        typeToConfirm={suspending?.slug}
        onConfirm={async () => {
          if (suspending) {
            await suspend.mutateAsync({
              tenant: suspending,
              reason: suspendReason.trim() || undefined,
            });
            setSuspendReason("");
          }
        }}
      >
        <Field>
          <FieldLabel htmlFor="suspend-tenant-reason">
            {t("platform:tenants.suspendReason")}
          </FieldLabel>
          <Input
            id="suspend-tenant-reason"
            maxLength={500}
            placeholder={t("platform:tenants.suspendReasonPlaceholder")}
            value={suspendReason}
            onChange={(e) => setSuspendReason(e.target.value)}
          />
        </Field>
      </ConfirmDialog>
    </div>
  );
}
