import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { DownloadIcon, ScrollTextIcon, XIcon } from "~/components/icons";
import { memo, useEffect, useRef, useState } from "react";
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
import { useCan } from "~/features/access/useCan";
import { useAuditActionLabel, useAuditResourceTypeLabel } from "~/features/audit/actionLabels";
import { type AuditSearch, type AuditTab, auditQuery } from "~/features/audit/api";
import {
  auditResourceLink,
  PLATFORM_POOL_TENANT_ID,
  platformAuditResourceLink,
} from "~/features/audit/auditResourceLink";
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
import { serviceAccountsQuery } from "~/features/service-accounts/api";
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

type InspectedAuditEntry = {
  entry: Entry;
  actorDisplayName: string;
  tenantDisplayName: string;
  tenantSlug?: string;
  resourceLink: ReturnType<typeof auditResourceLink> | ReturnType<typeof platformAuditResourceLink>;
};

export function AuditPage({ tenant, search, onSearch }: AuditPageProps) {
  const [inspected, setInspected] = useState<InspectedAuditEntry | null>(null);
  const platform = tenant === undefined;

  return (
    <div className="flex flex-col gap-6">
      <AuditPageContent
        tenant={tenant}
        search={search}
        onSearch={onSearch}
        onInspect={setInspected}
      />
      <AuditDetailSheet
        platform={platform}
        inspected={inspected}
        onClose={() => setInspected(null)}
      />
    </div>
  );
}

type AuditPageContentProps = AuditPageProps & {
  onInspect: (item: InspectedAuditEntry) => void;
};

const AuditPageContent = memo(function AuditPageContent({
  tenant,
  search,
  onSearch,
  onInspect,
}: AuditPageContentProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t, i18n } = useTranslation(["audit", "nav", "common", "platform", "shell"]);
  const access = useCurrentAccess();
  const canViewServiceAccounts = useCan("service_accounts.view");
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
  const [resourceSearch, setResourceSearch] = useState("");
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
    (query.data?.items ?? [])
      .filter((e) => e.actor_type !== "system" && !e.actor_id.startsWith("sa_"))
      .map((e) => e.actor_id),
  );
  const serviceAccounts = useQuery({
    ...serviceAccountsQuery(tenant ?? ""),
    enabled: Boolean(tenant) && activeTab === "logs" && canViewServiceAccounts,
  });
  const serviceAccountById = new Map(
    (serviceAccounts.data?.items ?? []).map((sa) => [sa.id, sa.name]),
  );
  const serviceAccountOptions: SearchPickerOption[] = (serviceAccounts.data?.items ?? []).map(
    (sa) => ({ value: sa.id, label: sa.name }),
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
  const exportAbortRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);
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
    if (e.actor_id.startsWith("sa_")) {
      return serviceAccountById.get(e.actor_id) ?? e.actor_id;
    }
    return members.name(e.actor_id);
  };
  const tenantName = (id?: string) => {
    if (!id) return t("platform:audit.noTenant");
    if (id === PLATFORM_POOL_TENANT_ID) return t("platform:audit.platformPool");
    return tenants.name(id);
  };

  const resolveResourceLink = (e: Entry) =>
    platform
      ? platformAuditResourceLink(
          e.resource_type,
          e.resource_id,
          e.tenant_id,
          e.tenant_id && e.tenant_id !== PLATFORM_POOL_TENANT_ID
            ? tenants.tenant(e.tenant_id)?.slug
            : undefined,
        )
      : auditResourceLink(e.resource_type, e.resource_id, tenant, access);

  const tenantColumn: ColumnDef<Entry> = {
    id: "tenant",
    header: t("platform:audit.tenant"),
    cell: ({ row }) => {
      const id = row.original.tenant_id;
      const slug = id && id !== PLATFORM_POOL_TENANT_ID ? tenants.tenant(id)?.slug : undefined;
      return slug ? (
        <Link
          to="/t/$tenantSlug"
          params={{ tenantSlug: slug }}
          className="text-primary underline-offset-4 hover:underline"
        >
          {tenantName(id)}
        </Link>
      ) : (
        <span>{tenantName(id)}</span>
      );
    },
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
          (e.actor_id.startsWith("sa_")
            ? canViewServiceAccounts &&
              !serviceAccountById.has(e.actor_id) &&
              serviceAccounts.isPending
            : !members.member(e.actor_id) && members.query.isPending);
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
        const e = row.original;
        const label = actionLabel(e.action);
        return (
          <button
            type="button"
            className="text-left hover:underline"
            title={e.action}
            onClick={() =>
              onInspect({
                entry: e,
                actorDisplayName: actorName(e),
                tenantDisplayName: tenantName(e.tenant_id),
                tenantSlug:
                  e.tenant_id && e.tenant_id !== PLATFORM_POOL_TENANT_ID
                    ? tenants.tenant(e.tenant_id)?.slug
                    : undefined,
                resourceLink: resolveResourceLink(e),
              })
            }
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
        const target = resolveResourceLink(row.original);
        return (
          <div className="flex flex-col">
            <span>{resourceTypeLabel(row.original.resource_type)}</span>
            {target ? (
              <Link
                to={target.to as never}
                params={("params" in target ? target.params : undefined) as never}
                search={("search" in target ? target.search : undefined) as never}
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
  const resourceQuery = resourceSearch.trim().toLowerCase();
  const filteredResourceTypeOptions: SearchPickerOption[] = [
    ...(!resourceQuery ? [{ value: ALL, label: t("audit:allResourceTypes") }] : []),
    ...knownResourceTypes
      .map((key) => ({ value: key, label: resourceTypeLabel(key) }))
      .filter(
        (o) =>
          !resourceQuery ||
          o.label.toLowerCase().includes(resourceQuery) ||
          o.value.toLowerCase().includes(resourceQuery),
      ),
  ];
  if (
    resourceQuery &&
    !filteredResourceTypeOptions.some((o) => o.value.toLowerCase() === resourceQuery)
  ) {
    filteredResourceTypeOptions.push({
      value: resourceSearch.trim(),
      label: resourceSearch.trim(),
    });
  }
  const selectedResourceTypeOption: SearchPickerOption | null = search.resource_type
    ? { value: search.resource_type, label: resourceTypeLabel(search.resource_type) }
    : null;
  const filtered = Boolean(
    (platform && actorFilter.text.trim()) ||
    search.actor ||
    search.action ||
    search.resource_type ||
    search.result ||
    search.tenant,
  );
  const inspectEntry = (e: Entry) =>
    onInspect({
      entry: e,
      actorDisplayName: actorName(e),
      tenantDisplayName: tenantName(e.tenant_id),
      tenantSlug:
        e.tenant_id && e.tenant_id !== PLATFORM_POOL_TENANT_ID
          ? tenants.tenant(e.tenant_id)?.slug
          : undefined,
      resourceLink: resolveResourceLink(e),
    });
  const auditLogsTable = (
    <DataTable
      columns={columns}
      data={query.data?.items}
      isPending={query.isPending}
      isRefreshing={query.isFetching && !query.isPending}
      error={query.error}
      onRetry={() => void query.refetch()}
      getRowId={(e) => e.id}
      onRowClick={inspectEntry}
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
              extraOptions={[
                { value: "system", label: t("audit:system") },
                ...serviceAccountOptions,
              ]}
              onChange={(actor) => set({ actor })}
            />
          )}
          <div className="w-52">
            <SearchPicker
              label={t("audit:fields.action")}
              placeholder={t("audit:actionPlaceholder")}
              searchPlaceholder={t("audit:actionPlaceholder")}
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
          <div className="w-44">
            <SearchPicker
              label={t("audit:fields.resourceType")}
              placeholder={t("audit:allResourceTypes")}
              searchPlaceholder={t("audit:resourceSearchPlaceholder")}
              value={selectedResourceTypeOption}
              options={filteredResourceTypeOptions}
              search={resourceSearch}
              onSearchChange={setResourceSearch}
              onChange={(o) => {
                setResourceSearch("");
                set({ resource_type: o.value === ALL ? undefined : o.value });
              }}
              emptyText={t("audit:resourceEmpty")}
            />
          </div>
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
                setResourceSearch("");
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
    <>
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
    </>
  );
});

type AuditDetailSheetProps = {
  platform: boolean;
  inspected: InspectedAuditEntry | null;
  onClose: () => void;
};

function AuditDetailSheet({ platform, inspected, onClose }: AuditDetailSheetProps) {
  const { formatDateTime } = useTimeZoneFormats();
  const { t, i18n } = useTranslation(["audit", "platform", "shell"]);
  const actionLabel = useAuditActionLabel();
  const resourceTypeLabel = useAuditResourceTypeLabel();
  const roleLabel = (role?: string) => {
    if (!role) return "";
    const key = `shell:roles.${role}`;
    return i18n.exists(key) ? t(key as never) : role;
  };
  const open = inspected?.entry ?? null;
  const formattedParams = open ? JSON.stringify(open.params, null, 2) : "";

  return (
    <Sheet open={open !== null} onOpenChange={(o) => !o && onClose()}>
      <SheetContent className="overflow-y-auto sm:max-w-lg">
        {open && inspected ? (
          <>
            <SheetHeader>
              <SheetTitle>{actionLabel(open.action)}</SheetTitle>
              <SheetDescription>
                <span className="font-mono">{open.action}</span> / {formatDateTime(open.created_at)}
              </SheetDescription>
            </SheetHeader>
            <dl className="grid grid-cols-[7rem_1fr] gap-x-4 gap-y-2 px-4 pb-6 text-xs">
              {platform ? (
                <>
                  <dt className="text-muted-foreground">{t("platform:audit.tenant")}</dt>
                  <dd>
                    {inspected.tenantSlug ? (
                      <Link
                        to="/t/$tenantSlug"
                        params={{ tenantSlug: inspected.tenantSlug }}
                        onClick={onClose}
                        className="text-primary underline-offset-4 hover:underline"
                      >
                        {inspected.tenantDisplayName}
                      </Link>
                    ) : (
                      inspected.tenantDisplayName
                    )}
                  </dd>
                </>
              ) : null}
              <dt className="text-muted-foreground">{t("audit:fields.actor")}</dt>
              <dd className="flex flex-wrap items-center gap-1">
                <span>{inspected.actorDisplayName}</span>
                {inspected.actorDisplayName !== open.actor_id ? (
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
                {open.resource_id ? (
                  <>
                    {inspected.resourceLink ? (
                      <Link
                        to={inspected.resourceLink.to as never}
                        params={
                          ("params" in inspected.resourceLink
                            ? inspected.resourceLink.params
                            : undefined) as never
                        }
                        search={
                          ("search" in inspected.resourceLink
                            ? inspected.resourceLink.search
                            : undefined) as never
                        }
                        onClick={onClose}
                        className="font-mono text-primary underline-offset-4 hover:underline"
                      >
                        {open.resource_id}
                      </Link>
                    ) : (
                      <span className="font-mono text-muted-foreground">{open.resource_id}</span>
                    )}
                    <CopyButton value={open.resource_id} label={t("audit:fields.resource")} />
                  </>
                ) : null}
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
                  <CopyButton value={formattedParams} label={t("audit:fields.params")} />
                </div>
                <pre className="max-h-80 overflow-auto rounded-md bg-muted p-2 pr-9 font-mono text-xs whitespace-pre-wrap">
                  {formattedParams}
                </pre>
              </dd>
            </dl>
          </>
        ) : null}
      </SheetContent>
    </Sheet>
  );
}
