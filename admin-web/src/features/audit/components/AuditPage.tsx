import type { components } from "@opengent/sdk";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ScrollTextIcon, SearchIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { InputGroup, InputGroupAddon, InputGroupInput } from "~/components/ui/input-group";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { RANGES, type AuditRange, sinceOf } from "~/features/audit/range";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allTenantsQuery, platformKeys } from "~/features/platform/api";
import { allTenantMembersQuery } from "~/features/projects/api";
import { tenantKeys } from "~/features/tenants/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { formatDateTime } from "~/lib/format";

type Entry = components["schemas"]["AuditLog"];
export type AuditSearch = {
  range: AuditRange;
  /** 平台审计：按租户筛选。 */
  tenant?: string;
  actor?: string;
  action?: string;
  resource_type?: string;
  result?: "success" | "failure";
  cursor?: string;
};
const ALL = "__all__";

type AuditPageProps = {
  /** 租户 slug；不传时是超级管理员的跨租户审计。 */
  tenant?: string;
  search: AuditSearch;
  onSearch: (search: AuditSearch) => void;
};

/**
 * 审计日志（需求文档 §10.2.11、§10.2.14）：时间范围、操作者、动作、资源类型、结果筛选（同步到 URL），详情抽屉。
 * 跨租户审计可以按租户筛选，操作者按 ID 输入（每次查询本身也写审计，不为了显示名称去拉全部用户）。
 */
export function AuditPage({ tenant, search, onSearch }: AuditPageProps) {
  const { t } = useTranslation(["audit", "nav", "common", "platform"]);
  const platform = tenant === undefined;
  const set = (patch: Partial<AuditSearch>) => onSearch({ ...search, cursor: undefined, ...patch });
  const members = useQuery({ ...allTenantMembersQuery(tenant ?? ""), enabled: !platform });
  const tenants = useQuery({ ...allTenantsQuery(), enabled: platform });
  // since 按分钟取整放进 query key，避免每次渲染都产生新的 key。
  const sinceKey = sinceOf(search.range)?.slice(0, 16);
  const query = useQuery({
    queryKey: [
      ...(platform ? platformKeys.all : tenantKeys.all(tenant)),
      "audit",
      { ...search, since: sinceKey },
    ],
    queryFn: () => {
      const filter = {
        page_size: 50,
        page_token: search.cursor,
        since: sinceOf(search.range),
        actor_id: search.actor,
        action: search.action || undefined,
        resource_type: search.resource_type || undefined,
        result: search.result,
      };
      return platform
        ? api.auditLogs.listPlatform({ query: { ...filter, tenant_id: search.tenant } })
        : api.auditLogs.list({ query: filter });
    },
    placeholderData: keepPreviousData,
  });
  const pagination = useCursorPage(
    search.cursor,
    (cursor) => set({ cursor }),
    query.data?.next_page_token,
  );
  const [open, setOpen] = useState<Entry | null>(null);
  const actorName = (e: Entry) => {
    if (e.actor_type === "system") return t("audit:system");
    const m = members.data?.find((x) => x.user_id === e.actor_id);
    return m ? m.name || m.email : e.actor_id;
  };
  const tenantName = (id?: string) =>
    id ? (tenants.data?.find((x) => x.id === id)?.name ?? id) : t("platform:audit.noTenant");

  const tenantColumn: ColumnDef<Entry> = {
    id: "tenant",
    header: t("platform:audit.tenant"),
    cell: ({ row }) => <span>{tenantName(row.original.tenant_id)}</span>,
  };
  const columns: ColumnDef<Entry>[] = [
    ...(platform ? [tenantColumn] : []),
    {
      id: "time",
      header: t("audit:fields.time"),
      cell: ({ row }) => (
        <span className="whitespace-nowrap tabular-nums">
          {formatDateTime(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "actor",
      header: t("audit:fields.actor"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>{actorName(row.original)}</span>
          {row.original.actor_role ? (
            <span className="text-muted-foreground">{row.original.actor_role}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "action",
      header: t("audit:fields.action"),
      cell: ({ row }) => (
        <button
          type="button"
          className="font-mono hover:underline"
          onClick={() => setOpen(row.original)}
        >
          {row.original.action}
        </button>
      ),
    },
    {
      id: "resource",
      header: t("audit:fields.resource"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>{row.original.resource_type}</span>
          <span className="font-mono text-muted-foreground">{row.original.resource_id}</span>
        </div>
      ),
    },
    {
      id: "result",
      header: t("audit:fields.result"),
      cell: ({ row }) => (
        <Badge variant={row.original.result === "success" ? "secondary" : "destructive"}>
          {t(`audit:results.${row.original.result}`)}
        </Badge>
      ),
    },
    {
      id: "ip",
      header: t("audit:fields.ip"),
      meta: { label: t("audit:fields.ip") },
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground">{row.original.ip || "—"}</span>
      ),
    },
  ];

  const filtered = Boolean(
    search.actor || search.action || search.resource_type || search.result || search.tenant,
  );
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={platform ? t("platform:audit.title") : t("nav:items.audit")}
        description={platform ? t("platform:audit.description") : t("nav:descriptions.audit")}
      />
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(e) => e.id}
        pagination={pagination}
        toolbar={
          <>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("audit:range")}
              value={[search.range]}
              onValueChange={(v) => v[0] && set({ range: v[0] as AuditRange })}
            >
              {RANGES.map((r) => (
                <ToggleGroupItem key={r} value={r}>
                  {t(`audit:ranges.${r}`)}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            {platform ? (
              <>
                <OptionSelect
                  className="w-44"
                  label={t("platform:audit.tenant")}
                  value={search.tenant ?? ALL}
                  options={[
                    { value: ALL, label: t("platform:allTenants") },
                    ...(tenants.data ?? []).map((x) => ({ value: x.id, label: x.name })),
                  ]}
                  onChange={(v) => set({ tenant: v === ALL ? undefined : v })}
                />
                <InputGroup className="w-48">
                  <InputGroupInput
                    placeholder={t("platform:audit.actorPlaceholder")}
                    aria-label={t("audit:fields.actor")}
                    value={search.actor ?? ""}
                    onChange={(e) => set({ actor: e.target.value.trim() || undefined })}
                  />
                </InputGroup>
              </>
            ) : (
              <OptionSelect
                className="w-40"
                label={t("audit:fields.actor")}
                value={search.actor ?? ALL}
                options={[
                  { value: ALL, label: t("audit:allActors") },
                  { value: "system", label: t("audit:system") },
                  ...(members.data ?? []).map((m) => ({
                    value: m.user_id,
                    label: m.name || m.email,
                  })),
                ]}
                onChange={(v) => set({ actor: v === ALL ? undefined : v })}
              />
            )}
            <InputGroup className="w-48">
              <InputGroupInput
                placeholder={t("audit:actionPlaceholder")}
                aria-label={t("audit:fields.action")}
                value={search.action ?? ""}
                onChange={(e) => set({ action: e.target.value.trim() || undefined })}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
            </InputGroup>
            <InputGroup className="w-40">
              <InputGroupInput
                placeholder={t("audit:resourcePlaceholder")}
                aria-label={t("audit:fields.resourceType")}
                value={search.resource_type ?? ""}
                onChange={(e) => set({ resource_type: e.target.value.trim() || undefined })}
              />
            </InputGroup>
            <OptionSelect
              className="w-28"
              label={t("audit:fields.result")}
              value={search.result ?? ALL}
              options={[
                { value: ALL, label: t("audit:allResults") },
                { value: "success", label: t("audit:results.success") },
                { value: "failure", label: t("audit:results.failure") },
              ]}
              onChange={(v) =>
                set({ result: v === ALL ? undefined : (v as "success" | "failure") })
              }
            />
            {filtered ? (
              <Button
                variant="ghost"
                size="sm"
                onClick={() =>
                  set({
                    actor: undefined,
                    action: undefined,
                    resource_type: undefined,
                    result: undefined,
                    tenant: undefined,
                  })
                }
              >
                <XIcon data-icon="inline-start" />
                {t("audit:clear")}
              </Button>
            ) : null}
          </>
        }
        empty={{
          icon: ScrollTextIcon,
          title: filtered ? t("audit:emptyFiltered") : t("audit:empty"),
        }}
      />
      <Sheet open={open !== null} onOpenChange={(o) => !o && setOpen(null)}>
        <SheetContent className="sm:max-w-lg">
          {open ? (
            <>
              <SheetHeader>
                <SheetTitle className="font-mono">{open.action}</SheetTitle>
                <SheetDescription>{formatDateTime(open.created_at)}</SheetDescription>
              </SheetHeader>
              <dl className="grid grid-cols-[7rem_1fr] gap-x-4 gap-y-2 px-4 text-xs">
                <dt className="text-muted-foreground">{t("audit:fields.actor")}</dt>
                <dd>
                  {actorName(open)}{" "}
                  <span className="font-mono text-muted-foreground">{open.actor_id}</span>
                </dd>
                <dt className="text-muted-foreground">{t("audit:fields.role")}</dt>
                <dd>{open.actor_role || "—"}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.resource")}</dt>
                <dd className="font-mono">
                  {open.resource_type} / {open.resource_id}
                </dd>
                <dt className="text-muted-foreground">{t("audit:fields.result")}</dt>
                <dd>{t(`audit:results.${open.result}`)}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.ip")}</dt>
                <dd className="font-mono">{open.ip || "—"}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.userAgent")}</dt>
                <dd className="break-all">{open.user_agent || "—"}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.params")}</dt>
                <dd>
                  <pre className="max-h-80 overflow-auto rounded-md bg-muted p-2 font-mono text-[0.6875rem] whitespace-pre-wrap">
                    {JSON.stringify(open.params, null, 2)}
                  </pre>
                </dd>
              </dl>
            </>
          ) : null}
        </SheetContent>
      </Sheet>
    </div>
  );
}
