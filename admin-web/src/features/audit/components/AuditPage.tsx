import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { DownloadIcon, ScrollTextIcon, XIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { PageHeader } from "~/components/PageHeader";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useAuditActionLabel, useAuditResourceTypeLabel } from "~/features/audit/actionLabels";
import { type AuditSearch, type AuditTab, auditQuery } from "~/features/audit/api";
import { auditResourceLink } from "~/features/audit/auditResourceLink";
import { McpProxyAuditPanel } from "~/features/audit/components/McpProxyAuditPanel";
import {
  auditExportFilename,
  collectAuditLogsForExport,
  formatAuditCsv,
  formatAuditJson,
} from "~/features/audit/exportAudit";
import { RANGES, type AuditRange } from "~/features/audit/range";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useTenantNames } from "~/features/platform/api";
import { TenantPicker } from "~/features/platform/components/TenantPicker";
import { useMemberNames } from "~/features/projects/api";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { useCurrentAccess } from "~/features/shell/context";
import { saveDownload } from "~/features/usage/download";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Entry = components["schemas"]["AuditLog"];
export type { AuditSearch } from "~/features/audit/api";
const ALL = "__all__";

type AuditPageProps = {
  tenant?: string;
  search: AuditSearch;
  onSearch: (search: AuditSearch) => void;
};

/** 操作者按 ID 输入：每次查询本身也写审计，不为了显示名称去拉全部用户。 */
const PLATFORM_POOL_TENANT_ID = "tnt_0000000000000000000000000p";

export function AuditPage({ tenant, search, onSearch }: AuditPageProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t, i18n } = useTranslation(["audit", "nav", "common", "platform", "shell"]);
  const access = useCurrentAccess();
  const actionLabel = useAuditActionLabel();
  const resourceTypeLabel = useAuditResourceTypeLabel();
  const roleLabel = (role?: string) => {
    if (!role) return "";
    const key = `shell:roles.${role}`;
    return i18n.exists(key) ? t(key as never) : role;
  };
  const platform = tenant === undefined;
  const activeTab: AuditTab = !platform && search.tab === "mcp_proxy" ? "mcp_proxy" : "logs";
  const set = (patch: Partial<AuditSearch>) => onSearch({ ...search, cursor: undefined, ...patch });
  const actorFilter = useSyncedDebouncedFilter(search.actor, (actor) => {
    if (platform) set({ actor });
  });
  const [actionSearch, setActionSearch] = useState("");
  const query = useQuery({
    ...auditQuery(tenant, search),
    enabled: activeTab === "logs",
  });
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
  const exportAbortRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);
  // 纳入平台租户筛选与查询条件，切换租户或筛选项时立即中止在途/离线排队导出，防止旧条件/跨租户结果落盘。
  const exportScopeKey = JSON.stringify([
    platform,
    tenant ?? "",
    search.tenant ?? "",
    search.range ?? "",
    search.actor ?? "",
    search.action ?? "",
    search.resource_type ?? "",
    search.result ?? "",
  ]);
  const activeScopeRef = useRef(exportScopeKey);
  useEffect(() => {
    mountedRef.current = true;
    activeScopeRef.current = exportScopeKey;
    return () => {
      mountedRef.current = false;
      exportAbortRef.current?.abort();
      exportAbortRef.current = null;
    };
  }, [exportScopeKey]);
  type ExportRequest = {
    format: "csv" | "json";
    scopeKey: string;
    tenant: string | undefined;
    platform: boolean;
    search: AuditSearch;
    controller: AbortController;
    reusablePage: { items: Entry[]; next_page_token?: string } | undefined;
  };
  const exportAudit = useApiMutation({
    mutationFn: async (req: ExportRequest) => {
      const isCancelled = () =>
        req.controller.signal.aborted ||
        !mountedRef.current ||
        activeScopeRef.current !== req.scopeKey;
      if (isCancelled()) {
        return { count: 0, truncated: false, aborted: true };
      }
      try {
        const { items, truncated } = await collectAuditLogsForExport(
          req.tenant,
          req.search,
          req.reusablePage,
          req.controller.signal,
        );
        if (isCancelled()) {
          return { count: 0, truncated: false, aborted: true };
        }
        const content =
          req.format === "csv"
            ? formatAuditCsv(items, { includeTenant: req.platform })
            : formatAuditJson(items);
        const mime =
          req.format === "csv" ? "text/csv;charset=utf-8" : "application/json;charset=utf-8";
        saveDownload(
          new Blob([content], { type: mime }),
          auditExportFilename(req.tenant, req.format),
        );
        return { count: items.length, truncated, aborted: false };
      } catch (err) {
        if (isCancelled()) {
          return { count: 0, truncated: false, aborted: true };
        }
        throw err;
      } finally {
        if (exportAbortRef.current === req.controller) {
          exportAbortRef.current = null;
        }
      }
    },
    success: ({ count, truncated, aborted }) =>
      aborted
        ? undefined
        : t(truncated ? "audit:export.truncated" : "audit:export.done", { count }),
  });
  const startExport = (format: "csv" | "json") => {
    if (
      exportAudit.isPending ||
      query.isPending ||
      query.isPlaceholderData ||
      (query.data?.items.length ?? 0) === 0
    ) {
      return;
    }
    exportAbortRef.current?.abort();
    const controller = new AbortController();
    exportAbortRef.current = controller;
    // 占位数据或仍在拉取当前筛选页时绝不复用旧 query.data，点击时固定作用域与 AbortController，防止离线暂停后卸载又恢复执行。
    const reusablePage = !query.isPlaceholderData && !query.isFetching ? query.data : undefined;
    exportAudit.mutate({
      format,
      scopeKey: exportScopeKey,
      tenant,
      platform,
      search,
      controller,
      reusablePage,
    });
  };
  const actorName = (e: Entry) => {
    if (e.actor_type === "system") return t("audit:system");
    return members.name(e.actor_id);
  };
  const tenantName = (id?: string) => {
    if (!id) return t("platform:audit.noTenant");
    if (id === PLATFORM_POOL_TENANT_ID) return t("platform:audit.platformPool");
    return tenants.name(id);
  };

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
      cell: ({ row }) => {
        const e = row.original;
        const pendingName =
          Boolean(tenant) &&
          e.actor_type !== "system" &&
          !members.member(e.actor_id) &&
          members.query.isPending;
        const displayActor = actorName(e);
        return (
          <div className="flex flex-col">
            {pendingName ? (
              <Skeleton className="h-4 w-24" />
            ) : (
              <span className="max-w-40 truncate" title={displayActor}>
                {displayActor}
              </span>
            )}
            {e.actor_role ? (
              <span className="text-muted-foreground">{roleLabel(e.actor_role)}</span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "action",
      header: t("audit:fields.action"),
      cell: ({ row }) => {
        const label = actionLabel(row.original.action);
        return (
          <button
            type="button"
            className="text-left hover:underline"
            title={row.original.action}
            onClick={() => setOpen(row.original)}
          >
            {label}
          </button>
        );
      },
    },
    {
      id: "resource",
      header: t("audit:fields.resource"),
      cell: ({ row }) => {
        const target = auditResourceLink(
          row.original.resource_type,
          row.original.resource_id,
          tenant,
          access,
        );
        return (
          <div className="flex flex-col">
            <span>{resourceTypeLabel(row.original.resource_type)}</span>
            {target ? (
              <Link
                to={target.to as never}
                params={target.params as never}
                className="max-w-40 truncate font-mono text-primary underline-offset-4 hover:underline"
                title={row.original.resource_id}
              >
                {row.original.resource_id}
              </Link>
            ) : (
              <span
                className="max-w-40 truncate font-mono text-muted-foreground"
                title={row.original.resource_id}
              >
                {row.original.resource_id}
              </span>
            )}
          </div>
        );
      },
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

  const bundle = i18n.getResourceBundle(i18n.language, "audit") as
    | { actions?: Record<string, string>; resourceTypes?: Record<string, string> }
    | undefined;
  const knownActions = Object.keys(bundle?.actions ?? {});
  const actionQuery = actionSearch.trim().toLowerCase();
  const filteredActionOptions: SearchPickerOption[] = [
    ...(!actionQuery ? [{ value: ALL, label: t("audit:allActions") }] : []),
    ...knownActions
      .map((key) => ({ value: key, label: actionLabel(key) }))
      .filter(
        (o) =>
          !actionQuery ||
          o.label.toLowerCase().includes(actionQuery) ||
          o.value.toLowerCase().includes(actionQuery),
      ),
  ];
  if (actionQuery && !filteredActionOptions.some((o) => o.value.toLowerCase() === actionQuery)) {
    filteredActionOptions.push({ value: actionSearch.trim(), label: actionSearch.trim() });
  }
  const selectedActionOption: SearchPickerOption | null = search.action
    ? { value: search.action, label: actionLabel(search.action) }
    : null;
  const knownResourceTypes = Object.keys(bundle?.resourceTypes ?? {});
  const resourceTypeOptions = [
    { value: ALL, label: t("audit:allResourceTypes") },
    ...(search.resource_type && !knownResourceTypes.includes(search.resource_type)
      ? [{ value: search.resource_type, label: resourceTypeLabel(search.resource_type) }]
      : []),
    ...knownResourceTypes.map((key) => ({ value: key, label: resourceTypeLabel(key) })),
  ];
  const filtered = Boolean(
    (platform && actorFilter.text.trim()) ||
    search.actor ||
    search.action ||
    search.resource_type ||
    search.result ||
    search.tenant,
  );
  const auditLogsTable = (
    <DataTable
      columns={columns}
      data={query.data?.items}
      isPending={query.isPending}
      isRefreshing={query.isFetching && !query.isPending}
      error={query.error}
      onRetry={() => void query.refetch()}
      getRowId={(e) => e.id}
      defaultHidden={["ip"]}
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
                  value={actorFilter.text}
                  onChange={(e) => actorFilter.onChange(e.target.value)}
                />
                {actorFilter.text ? (
                  <InputGroupAddon align="inline-end">
                    <InputGroupButton
                      size="icon-xs"
                      aria-label={t("common:actions.clear")}
                      onClick={actorFilter.clear}
                    >
                      <XIcon />
                    </InputGroupButton>
                  </InputGroupAddon>
                ) : null}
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
          <div className="w-52">
            <SearchPicker
              label={t("audit:fields.action")}
              placeholder={t("audit:actionPlaceholder")}
              value={selectedActionOption}
              options={filteredActionOptions}
              search={actionSearch}
              onSearchChange={setActionSearch}
              onChange={(o) => {
                setActionSearch("");
                set({ action: o.value === ALL ? undefined : o.value });
              }}
              emptyText={t("audit:actionEmpty")}
            />
          </div>
          <OptionSelect
            className="w-40"
            label={t("audit:fields.resourceType")}
            value={search.resource_type ?? ALL}
            options={resourceTypeOptions}
            onChange={(v) => set({ resource_type: v === ALL ? undefined : v })}
          />
          <OptionSelect
            className="w-28"
            label={t("audit:fields.result")}
            value={search.result ?? ALL}
            options={[
              { value: ALL, label: t("audit:allResults") },
              { value: "success", label: t("audit:results.success") },
              { value: "failure", label: t("audit:results.failure") },
            ]}
            onChange={(v) => set({ result: v === ALL ? undefined : (v as "success" | "failure") })}
          />
          {filtered ? (
            <Button
              variant="ghost"
              size="sm"
              onClick={() => {
                actorFilter.clear();
                setActionSearch("");
                set({
                  actor: undefined,
                  action: undefined,
                  resource_type: undefined,
                  result: undefined,
                  tenant: undefined,
                });
              }}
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
  );
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={platform ? t("platform:audit.title") : t("nav:items.audit")}
        actions={
          activeTab === "logs" ? (
            <DropdownMenu>
              <DropdownMenuTrigger
                render={
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={
                      exportAudit.isPending ||
                      query.isPending ||
                      query.isPlaceholderData ||
                      (query.data?.items.length ?? 0) === 0
                    }
                  />
                }
              >
                {exportAudit.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <DownloadIcon data-icon="inline-start" />
                )}
                {t("audit:export.button")}
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-36">
                <DropdownMenuGroup>
                  <DropdownMenuItem onClick={() => startExport("csv")}>
                    {t("audit:export.csv")}
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => startExport("json")}>
                    {t("audit:export.json")}
                  </DropdownMenuItem>
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          ) : null
        }
      />
      {platform ? (
        auditLogsTable
      ) : (
        <Tabs
          value={activeTab}
          onValueChange={(v) =>
            set({ tab: v === "mcp_proxy" ? "mcp_proxy" : undefined, cursor: undefined })
          }
        >
          <TabsList variant="line">
            <TabsTrigger value="logs">{t("audit:tabs.logs")}</TabsTrigger>
            <TabsTrigger value="mcp_proxy">{t("audit:tabs.mcpProxy")}</TabsTrigger>
          </TabsList>
          <TabsContent value="logs" className="pt-4">
            {auditLogsTable}
          </TabsContent>
          <TabsContent value="mcp_proxy" className="pt-4">
            {activeTab === "mcp_proxy" ? (
              <McpProxyAuditPanel tenant={tenant} search={search} onSearch={onSearch} />
            ) : null}
          </TabsContent>
        </Tabs>
      )}
      <Sheet open={open !== null} onOpenChange={(o) => !o && setOpen(null)}>
        <SheetContent className="overflow-y-auto sm:max-w-lg">
          {open ? (
            <>
              <SheetHeader>
                <SheetTitle>{actionLabel(open.action)}</SheetTitle>
                <SheetDescription>
                  <span className="font-mono">{open.action}</span> ·{" "}
                  {formatDateTime(open.created_at)}
                </SheetDescription>
              </SheetHeader>
              <dl className="grid grid-cols-[7rem_1fr] gap-x-4 gap-y-2 px-4 pb-6 text-xs">
                {platform ? (
                  <>
                    <dt className="text-muted-foreground">{t("platform:audit.tenant")}</dt>
                    <dd>{tenantName(open.tenant_id)}</dd>
                  </>
                ) : null}
                <dt className="text-muted-foreground">{t("audit:fields.actor")}</dt>
                <dd className="flex flex-wrap items-center gap-1">
                  <span>{actorName(open)}</span>
                  {actorName(open) !== open.actor_id ? (
                    <span className="font-mono text-muted-foreground">{open.actor_id}</span>
                  ) : null}
                  {open.actor_id ? (
                    <CopyButton value={open.actor_id} label={t("audit:fields.actor")} />
                  ) : null}
                </dd>
                <dt className="text-muted-foreground">{t("audit:fields.role")}</dt>
                <dd>{open.actor_role ? roleLabel(open.actor_role) : "—"}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.resource")}</dt>
                <dd className="flex flex-wrap items-center gap-1">
                  <span>{resourceTypeLabel(open.resource_type)}</span>
                  {open.resource_id
                    ? (() => {
                        const target = auditResourceLink(
                          open.resource_type,
                          open.resource_id,
                          tenant,
                          access,
                        );
                        return (
                          <>
                            {target ? (
                              <Link
                                to={target.to as never}
                                params={target.params as never}
                                onClick={() => setOpen(null)}
                                className="font-mono text-primary underline-offset-4 hover:underline"
                              >
                                {open.resource_id}
                              </Link>
                            ) : (
                              <span className="font-mono text-muted-foreground">
                                {open.resource_id}
                              </span>
                            )}
                            <CopyButton
                              value={open.resource_id}
                              label={t("audit:fields.resource")}
                            />
                          </>
                        );
                      })()
                    : null}
                </dd>
                <dt className="text-muted-foreground">{t("audit:fields.result")}</dt>
                <dd>{t(`audit:results.${open.result}`)}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.ip")}</dt>
                <dd className="font-mono">{open.ip || "—"}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.userAgent")}</dt>
                <dd className="break-all">{open.user_agent || "—"}</dd>
                <dt className="text-muted-foreground">{t("audit:fields.params")}</dt>
                <dd className="relative">
                  <div className="absolute top-1.5 right-1.5">
                    <CopyButton
                      value={JSON.stringify(open.params, null, 2)}
                      label={t("audit:fields.params")}
                    />
                  </div>
                  <pre className="max-h-80 overflow-auto rounded-md bg-muted p-2 pr-9 font-mono text-[0.6875rem] whitespace-pre-wrap">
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
