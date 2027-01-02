import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { CheckIcon, CopyIcon, DownloadIcon, ScrollTextIcon, XIcon } from "~/components/icons";
import { memo, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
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
import { toast } from "~/components/ui/toast";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { useAuditActionLabel, useAuditResourceTypeLabel } from "~/features/audit/actionLabels";
import {
  type AuditSearch,
  type AuditTab,
  auditQuery,
  getAuditPageSince,
} from "~/features/audit/api";
import {
  auditResourceLink,
  PLATFORM_POOL_TENANT_ID,
  platformAuditResourceLink,
} from "~/features/audit/auditResourceLink";
import {
  auditExportFilename,
  collectAuditLogsForExport,
  formatAuditCsvPartsAsync,
  formatAuditJsonPartsAsync,
  type ReusableAuditPage,
} from "~/features/audit/exportAudit";
import { ALL_FILTER_VALUE, buildFilterOptions } from "~/features/audit/filterOptions";
import { RANGES, type AuditRange } from "~/features/audit/range";
import { getSessionEpoch, isSigningOut } from "~/features/auth/session";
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
import type { Namespace } from "~/i18n";
import { formatNumber } from "~/lib/format";

const MCP_PROXY_TAB_NAMESPACES: readonly Namespace[] = ["capabilities"];
const loadMcpProxyAuditPanel = () =>
  import("~/features/audit/components/McpProxyAuditPanel").then((m) => ({
    default: m.McpProxyAuditPanel,
  }));

type Entry = components["schemas"]["AuditLog"];
export type { AuditSearch } from "~/features/audit/api";
const ALL = ALL_FILTER_VALUE;
const PARAMS_PREVIEW_CHAR_LIMIT = 32_768;

type AuditResourceBundle = {
  actions?: Record<string, string>;
  resourceTypes?: Record<string, string>;
};

type CachedAuditBundleOptions = {
  lang: string;
  actionOptions: readonly SearchPickerOption[];
  resourceTypeOptions: readonly SearchPickerOption[];
};

const EMPTY_PICKER_OPTIONS: readonly SearchPickerOption[] = [];
const auditBundleOptionsCache = new WeakMap<AuditResourceBundle, CachedAuditBundleOptions>();

function getAuditBundleOptions(
  bundle: AuditResourceBundle | undefined,
  lang: string,
): {
  actionOptions: readonly SearchPickerOption[];
  resourceTypeOptions: readonly SearchPickerOption[];
} {
  if (!bundle) {
    return { actionOptions: EMPTY_PICKER_OPTIONS, resourceTypeOptions: EMPTY_PICKER_OPTIONS };
  }
  const cached = auditBundleOptionsCache.get(bundle);
  if (cached && cached.lang === lang) return cached;
  const actionOptions: SearchPickerOption[] = Object.entries(bundle.actions ?? {}).map(
    ([value, label]) => ({
      value,
      label: label || value,
    }),
  );
  const resourceTypeOptions: SearchPickerOption[] = Object.entries(bundle.resourceTypes ?? {}).map(
    ([value, label]) => ({
      value,
      label: label || value,
    }),
  );
  const next: CachedAuditBundleOptions = { lang, actionOptions, resourceTypeOptions };
  auditBundleOptionsCache.set(bundle, next);
  return next;
}

const AuditFilterSearchPicker = memo(function AuditFilterSearchPicker({
  className,
  label,
  placeholder,
  searchPlaceholder,
  allLabel,
  emptyText,
  value,
  baseOptions,
  onSelect,
}: {
  className: string;
  label: string;
  placeholder: string;
  searchPlaceholder: string;
  allLabel: string;
  emptyText: string;
  value: SearchPickerOption | null;
  baseOptions: readonly SearchPickerOption[];
  onSelect: (value: string | undefined) => void;
}) {
  const [searchText, setSearchText] = useState("");
  const options = buildFilterOptions(baseOptions, searchText, allLabel);
  return (
    <div className={className}>
      <SearchPicker
        label={label}
        placeholder={placeholder}
        searchPlaceholder={searchPlaceholder}
        value={value}
        options={options}
        search={searchText}
        onSearchChange={setSearchText}
        onChange={(o) => {
          setSearchText("");
          onSelect(o.value === ALL ? undefined : o.value);
        }}
        emptyText={emptyText}
      />
    </div>
  );
});

function unwrapJsonValue(raw: unknown, key: string): unknown {
  if (raw && typeof raw === "object" && "toJSON" in raw && typeof raw.toJSON === "function") {
    return (raw as { toJSON: (k: string) => unknown }).toJSON(key);
  }
  return raw;
}

export function formatJsonPreview(
  value: unknown,
  maxChars = PARAMS_PREVIEW_CHAR_LIMIT,
): { text: string; truncated: boolean } {
  const parts: string[] = [];
  let length = 0;
  let truncated = false;

  const push = (chunk: string) => {
    if (truncated || chunk.length === 0) return;
    const remaining = maxChars - length;
    if (chunk.length <= remaining) {
      parts.push(chunk);
      length += chunk.length;
      return;
    }
    parts.push(chunk.slice(0, remaining));
    length = maxChars;
    truncated = true;
  };

  const pushString = (str: string) => {
    const remaining = maxChars - length;
    if (str.length + 2 <= remaining) {
      push(JSON.stringify(str));
      return;
    }
    push(JSON.stringify(str.slice(0, remaining + 16)));
    truncated = true;
  };

  const writeResolved = (v: unknown, depth: number, inArray: boolean) => {
    if (truncated) return;
    if (v === null) {
      push("null");
      return;
    }
    const kind = typeof v;
    if (kind === "string") {
      pushString(v as string);
      return;
    }
    if (kind === "number") {
      push(Number.isFinite(v as number) ? String(v) : "null");
      return;
    }
    if (kind === "boolean") {
      push(v ? "true" : "false");
      return;
    }
    if (kind === "undefined" || kind === "function" || kind === "symbol") {
      if (inArray) push("null");
      return;
    }
    if (Array.isArray(v)) {
      if (v.length === 0) {
        push("[]");
        return;
      }
      const nextIndent = "  ".repeat(depth + 1);
      const closeIndent = "  ".repeat(depth);
      push("[\n");
      for (let i = 0; i < v.length; i++) {
        if (truncated) return;
        if (i > 0) push(",\n");
        push(nextIndent);
        writeResolved(unwrapJsonValue(v[i], String(i)), depth + 1, true);
      }
      if (!truncated) {
        push(`\n${closeIndent}]`);
      }
      return;
    }
    const obj = v as Record<string, unknown>;
    const keys = Object.keys(obj);
    const nextIndent = "  ".repeat(depth + 1);
    const closeIndent = "  ".repeat(depth);
    let wroteAny = false;
    for (let i = 0; i < keys.length; i++) {
      if (truncated) return;
      const k = keys[i]!;
      const propVal = unwrapJsonValue(obj[k], k);
      const propKind = typeof propVal;
      if (propKind === "undefined" || propKind === "function" || propKind === "symbol") {
        continue;
      }
      if (!wroteAny) {
        push("{\n");
        wroteAny = true;
      } else {
        push(",\n");
      }
      push(nextIndent);
      pushString(k);
      push(": ");
      writeResolved(propVal, depth + 1, false);
    }
    if (!wroteAny) {
      push("{}");
    } else if (!truncated) {
      push(`\n${closeIndent}}`);
    }
  };

  writeResolved(unwrapJsonValue(value, ""), 0, false);
  return { text: parts.join(""), truncated };
}

function LazyCopyButton({ getValue, label }: { getValue: () => string; label: string }) {
  const { t } = useTranslation("common");
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current) clearTimeout(timerRef.current);
    };
  }, []);

  const onCopy = async () => {
    try {
      await navigator.clipboard.writeText(getValue());
      setCopied(true);
      if (timerRef.current) clearTimeout(timerRef.current);
      timerRef.current = setTimeout(() => setCopied(false), 1500);
    } catch {
      toast.add({ type: "error", title: t("actions.copyFailed") });
    }
  };

  const baseLabel = copied ? t("actions.copied") : t("actions.copy");
  const ariaLabel = `${baseLabel} ${label}`;

  return (
    <Button
      type="button"
      variant="ghost"
      size="icon-xs"
      aria-label={ariaLabel}
      title={ariaLabel}
      className="shrink-0 text-muted-foreground hover:text-foreground"
      onClick={() => void onCopy()}
    >
      {copied ? (
        <CheckIcon className="size-3.5 text-success-foreground" />
      ) : (
        <CopyIcon className="size-3.5" />
      )}
    </Button>
  );
}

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

type ExportRequest = {
  format: "csv" | "json";
  scopeKey: string;
  startEpoch: number;
  tenant: string | undefined;
  platform: boolean;
  search: AuditSearch;
  controller: AbortController;
  reusablePage: ReusableAuditPage | undefined;
};

type ExportRefs = {
  mounted: { current: boolean };
  activeScope: { current: string };
  exportAbort: { current: AbortController | null };
};

async function runAuditExport(req: ExportRequest, refs: ExportRefs) {
  const isCancelled = () =>
    req.controller.signal.aborted ||
    !refs.mounted.current ||
    refs.activeScope.current !== req.scopeKey ||
    getSessionEpoch() !== req.startEpoch ||
    isSigningOut();
  if (isCancelled()) {
    return { count: 0, truncated: false, aborted: true };
  }
  try {
    const { items, truncated } = await collectAuditLogsForExport(
      req.tenant,
      req.search,
      req.reusablePage,
      req.controller.signal,
      isCancelled,
    );
    if (isCancelled()) {
      return { count: 0, truncated: false, aborted: true };
    }
    const parts =
      req.format === "csv"
        ? await formatAuditCsvPartsAsync(
            items,
            { includeTenant: req.platform },
            req.controller.signal,
            isCancelled,
          )
        : await formatAuditJsonPartsAsync(items, req.controller.signal, isCancelled);
    if (isCancelled()) {
      return { count: 0, truncated: false, aborted: true };
    }
    const mime = req.format === "csv" ? "text/csv;charset=utf-8" : "application/json;charset=utf-8";
    saveDownload(new Blob(parts, { type: mime }), auditExportFilename(req.tenant, req.format));
    return { count: items.length, truncated, aborted: false };
  } catch (err) {
    if (isCancelled()) {
      return { count: 0, truncated: false, aborted: true };
    }
    throw err;
  } finally {
    if (refs.exportAbort.current === req.controller) {
      refs.exportAbort.current = null;
    }
  }
}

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
  const { t, i18n } = useTranslation(["audit", "nav", "common", "shell"]);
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
  const [actorPickerOpenedFor, setActorPickerOpenedFor] = useState<string | null>(null);
  const actorPickerOpened = Boolean(tenant) && actorPickerOpenedFor === tenant;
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
  const hasServiceAccountActor =
    Boolean(search.actor?.startsWith("sa_")) ||
    (query.data?.items ?? []).some((e) => e.actor_id.startsWith("sa_"));
  const needServiceAccounts =
    Boolean(tenant) &&
    activeTab === "logs" &&
    canViewServiceAccounts &&
    (hasServiceAccountActor || actorPickerOpened);
  const serviceAccounts = useQuery({
    ...serviceAccountsQuery(tenant ?? ""),
    enabled: needServiceAccounts,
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
  const exportAudit = useApiMutation({
    mutationFn: (req: ExportRequest) =>
      runAuditExport(req, {
        mounted: mountedRef,
        activeScope: activeScopeRef,
        exportAbort: exportAbortRef,
      }),
    success: ({ count, truncated, aborted }) =>
      aborted
        ? undefined
        : t(truncated ? "audit:export.truncated" : "audit:export.done", { count }),
  });
  const startExport = (format: "csv" | "json") => {
    if (
      isSigningOut() ||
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
    const reusablePage =
      !query.isPlaceholderData && !query.isFetching && query.data
        ? { ...query.data, since: getAuditPageSince(query.data) }
        : undefined;
    exportAudit.mutate({
      format,
      scopeKey: exportScopeKey,
      startEpoch: getSessionEpoch(),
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
    if (!id) return t("audit:platform.noTenant");
    if (id === PLATFORM_POOL_TENANT_ID) return t("audit:platform.platformPool");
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
    header: t("audit:platform.tenant"),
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

  const bundle = i18n.getResourceBundle(i18n.language, "audit") as AuditResourceBundle | undefined;
  const { actionOptions, resourceTypeOptions } = getAuditBundleOptions(bundle, i18n.language);
  const selectedActionOption: SearchPickerOption | null = search.action
    ? { value: search.action, label: actionLabel(search.action) }
    : null;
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
                  label={t("audit:platform.tenant")}
                  placeholder={t("audit:platform.allTenants")}
                  allLabel={t("audit:platform.allTenants")}
                  value={search.tenant}
                  onChange={(id) => set({ tenant: id })}
                />
              </div>
              <InputGroup className="w-48">
                <InputGroupInput
                  placeholder={t("audit:platform.actorPlaceholder")}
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
              onOpenChange={(open) => {
                if (open && tenant) setActorPickerOpenedFor(tenant);
              }}
              onChange={(actor) => set({ actor })}
            />
          )}
          <AuditFilterSearchPicker
            className="w-52"
            label={t("audit:fields.action")}
            placeholder={t("audit:actionPlaceholder")}
            searchPlaceholder={t("audit:actionPlaceholder")}
            allLabel={t("audit:allActions")}
            emptyText={t("audit:actionEmpty")}
            value={selectedActionOption}
            baseOptions={actionOptions}
            onSelect={(action) => set({ action })}
          />
          <AuditFilterSearchPicker
            className="w-44"
            label={t("audit:fields.resourceType")}
            placeholder={t("audit:allResourceTypes")}
            searchPlaceholder={t("audit:resourceSearchPlaceholder")}
            allLabel={t("audit:allResourceTypes")}
            emptyText={t("audit:resourceEmpty")}
            value={selectedResourceTypeOption}
            baseOptions={resourceTypeOptions}
            onSelect={(resource_type) => set({ resource_type })}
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
        title={platform ? t("audit:platform.title") : t("nav:items.audit")}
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
              <LazyPanelBoundary
                load={loadMcpProxyAuditPanel}
                namespaces={MCP_PROXY_TAB_NAMESPACES}
                componentProps={{ tenant, search, onSearch }}
              />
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
  const { t, i18n } = useTranslation(["audit", "shell", "common"]);
  const actionLabel = useAuditActionLabel();
  const resourceTypeLabel = useAuditResourceTypeLabel();
  const roleLabel = (role?: string) => {
    if (!role) return "";
    const key = `shell:roles.${role}`;
    return i18n.exists(key) ? t(key as never) : role;
  };
  const open = inspected?.entry ?? null;
  const [expandedEntry, setExpandedEntry] = useState<Entry | null>(null);
  const showFullParams = open !== null && expandedEntry === open;
  const paramsPreview = open
    ? showFullParams
      ? { text: JSON.stringify(open.params, null, 2) ?? "", truncated: true }
      : formatJsonPreview(open.params, PARAMS_PREVIEW_CHAR_LIMIT)
    : { text: "", truncated: false };
  const handleClose = () => {
    setExpandedEntry(null);
    onClose();
  };

  return (
    <Sheet open={open !== null} onOpenChange={(o) => !o && handleClose()}>
      <SheetContent className="w-full overflow-y-auto sm:max-w-lg">
        {open && inspected ? (
          <>
            <SheetHeader>
              <SheetTitle>{actionLabel(open.action)}</SheetTitle>
              <SheetDescription>
                <span className="font-mono">{open.action}</span> / {formatDateTime(open.created_at)}
              </SheetDescription>
            </SheetHeader>
            <dl className="grid grid-cols-[7rem_1fr] gap-x-4 gap-y-2 px-6 pb-6 text-xs">
              {platform ? (
                <>
                  <dt className="text-muted-foreground">{t("audit:platform.tenant")}</dt>
                  <dd>
                    {inspected.tenantSlug ? (
                      <Link
                        to="/t/$tenantSlug"
                        params={{ tenantSlug: inspected.tenantSlug }}
                        onClick={handleClose}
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
                        onClick={handleClose}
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
              <dd className="flex flex-col gap-1.5">
                <div className="relative">
                  <div className="absolute top-1.5 right-1.5">
                    {paramsPreview.truncated && !showFullParams ? (
                      <LazyCopyButton
                        getValue={() => JSON.stringify(open.params, null, 2) ?? ""}
                        label={t("audit:fields.params")}
                      />
                    ) : (
                      <CopyButton value={paramsPreview.text} label={t("audit:fields.params")} />
                    )}
                  </div>
                  <pre className="max-h-80 overflow-auto rounded-md bg-muted p-2 pr-9 font-mono text-xs whitespace-pre-wrap">
                    {paramsPreview.text}
                  </pre>
                </div>
                {paramsPreview.truncated ? (
                  <div className="flex items-center justify-end gap-2 text-muted-foreground">
                    {showFullParams ? (
                      <span className="mr-auto tabular-nums">
                        {t("common:table.showingOf", {
                          shown: formatNumber(paramsPreview.text.length),
                          total: formatNumber(paramsPreview.text.length),
                        })}
                      </span>
                    ) : null}
                    <Button
                      type="button"
                      size="xs"
                      variant="ghost"
                      onClick={() => setExpandedEntry(showFullParams ? null : open)}
                    >
                      {showFullParams
                        ? t("audit:paramsPreview.showLess")
                        : t("audit:paramsPreview.showFull")}
                    </Button>
                  </div>
                ) : null}
              </dd>
            </dl>
          </>
        ) : null}
      </SheetContent>
    </Sheet>
  );
}
