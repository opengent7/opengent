import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ScrollTextIcon, SearchIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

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
import { useAuditActionLabel } from "~/features/audit/actionLabels";
import { type AuditSearch, auditQuery } from "~/features/audit/api";
import { RANGES, type AuditRange } from "~/features/audit/range";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useTenantNames } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import { useMemberNames } from "~/features/projects/api";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Entry = components["schemas"]["AuditLog"];
export type { AuditSearch } from "~/features/audit/api";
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
  const { formatDateTime } = useTimeZoneFormats();
  const { t } = useTranslation(["audit", "nav", "common", "platform"]);
  const actionLabel = useAuditActionLabel();
  const platform = tenant === undefined;
  const set = (patch: Partial<AuditSearch>) => onSearch({ ...search, cursor: undefined, ...patch });
  const query = useQuery(auditQuery(tenant, search));
  const tenants = useTenantNames(
    (query.data?.items ?? []).map((e) => e.tenant_id),
    platform,
  );
  const members = useMemberNames(
    tenant ?? "",
    (query.data?.items ?? []).filter((e) => e.actor_type !== "system").map((e) => e.actor_id),
  );
  const pagination = useCursorPage(
    search.cursor,
    (cursor) => set({ cursor }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    {
      list: "audit",
      scopeTenant: tenant ?? null,
      filterTenant: tenant ? undefined : search.tenant,
      range: search.range,
      actor: search.actor,
      action: search.action || undefined,
      resource_type: search.resource_type || undefined,
      result: search.result,
    },
  );
  const [open, setOpen] = useState<Entry | null>(null);
  const actorName = (e: Entry) => {
    if (e.actor_type === "system") return t("audit:system");
    return members.name(e.actor_id);
  };
  const tenantName = (id?: string) => (id ? tenants.name(id) : t("platform:audit.noTenant"));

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
      cell: ({ row }) => {
        const label = actionLabel(row.original.action);
        return (
          <button
            type="button"
            className="flex flex-col items-start text-left hover:underline"
            onClick={() => setOpen(row.original)}
          >
            <span>{label}</span>
            {label !== row.original.action ? (
              <span className="font-mono text-muted-foreground">{row.original.action}</span>
            ) : null}
          </button>
        );
      },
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
                <div className="w-44">
                  <TenantPicker
                    label={t("platform:audit.tenant")}
                    placeholder={t("platform:allTenants")}
                    allLabel={t("platform:allTenants")}
                    value={search.tenant}
                    onChange={(id) => set({ tenant: id })}
                  />
                </div>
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
              <MemberFilterPicker
                tenant={tenant ?? ""}
                label={t("audit:fields.actor")}
                allLabel={t("audit:allActors")}
                value={search.actor}
                extraOptions={[{ value: "system", label: t("audit:system") }]}
                onChange={(actor) => set({ actor })}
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
                <SheetTitle>{actionLabel(open.action)}</SheetTitle>
                <SheetDescription>
                  <span className="font-mono">{open.action}</span> ·{" "}
                  {formatDateTime(open.created_at)}
                </SheetDescription>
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
