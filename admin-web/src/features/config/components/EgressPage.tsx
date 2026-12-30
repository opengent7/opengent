import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  InboxIcon,
  PlusIcon,
  RotateCcwIcon,
  SearchIcon,
  ShieldCheckIcon,
  XIcon,
} from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { HelpTip } from "~/components/HelpTip";
import { PageHeader } from "~/components/PageHeader";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Alert, AlertAction, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { Label } from "~/components/ui/label";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Switch } from "~/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  configKeys,
  egressBlocksQuery,
  egressPendingCountQuery,
  egressPresetsQuery,
} from "~/features/config/api";
import {
  EgressRequestsTable,
  type RequestStatus,
} from "~/features/config/components/EgressRequestsTable";
import { EgressRuleDialog } from "~/features/config/components/EgressRuleDialog";
import { EgressRulesTable } from "~/features/config/components/EgressRulesTable";
import { classifyTarget } from "~/features/config/egress";
import { instanceQuery, instancesQuery } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatRelative } from "~/lib/format";
import { EGRESS_MAIN_TABS, type EgressMainTab, type EgressTab } from "~/features/config/search";

export type EgressSearch = {
  tab: EgressTab;
  status: RequestStatus;
  instance?: string;
  host?: string;
  since?: string;
  until?: string;
  cursor?: string;
};

type Block = components["schemas"]["EgressBlock"];
type Preset = { key: string; enabled: boolean; domains: string[] };
type EgressPageProps = { tenant: string; search: EgressSearch };
type PresetsProps = { tenant: string };
type BlocksProps = {
  tenant: string;
  search: EgressSearch;
  set: (patch: Partial<EgressSearch>) => void;
};

export function EgressPage({ tenant, search }: EgressPageProps) {
  const { t } = useTranslation(["config", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/config/egress" });
  const set = (patch: Partial<EgressSearch>) =>
    void navigate({ search: { ...search, ...patch }, replace: true });
  const pending = useQuery(egressPendingCountQuery(tenant));
  const pendingCount = pending.data ?? 0;
  const mainTab: EgressMainTab = search.tab === "blocks" ? "blocks" : "rules";
  const requestsOpen = search.tab === "requests";
  const openRequests = () => set({ tab: "requests", status: "pending", cursor: undefined });
  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title={t("nav:items.egress")}
        actions={
          <Button variant="outline" onClick={openRequests}>
            <InboxIcon data-icon="inline-start" />
            {t("config:egress.tabs.requests")}
            {pendingCount > 0 ? <Badge className="ml-1">{pendingCount}</Badge> : null}
          </Button>
        }
      />
      <Tabs value={mainTab} onValueChange={(v) => set({ tab: v as EgressTab, cursor: undefined })}>
        <TabsList variant="line">
          {EGRESS_MAIN_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`config:egress.tabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="rules" className="flex flex-col gap-4 pt-4">
          {pendingCount > 0 ? (
            <Alert data-testid="egress-pending-banner">
              <InboxIcon />
              <AlertTitle>
                {t("config:egress.pendingBanner.title", { count: pendingCount })}
              </AlertTitle>
              <AlertDescription>{t("config:egress.pendingBanner.description")}</AlertDescription>
              <AlertAction>
                <Button size="sm" variant="outline" onClick={openRequests}>
                  {t("config:egress.pendingBanner.review")}
                </Button>
              </AlertAction>
            </Alert>
          ) : null}
          <Presets tenant={tenant} />
          <EgressRulesTable tenant={tenant} />
        </TabsContent>
        <TabsContent value="blocks" className="pt-4">
          <Blocks tenant={tenant} search={search} set={set} />
        </TabsContent>
      </Tabs>
      <Sheet
        open={requestsOpen}
        onOpenChange={(open) => {
          if (!open) set({ tab: "rules", status: "pending", cursor: undefined });
        }}
      >
        <SheetContent className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-5xl">
          <SheetHeader className="border-b px-6 py-4">
            <SheetTitle>{t("config:egress.tabs.requests")}</SheetTitle>
            <SheetDescription>{t("config:egress.requestsSheet.description")}</SheetDescription>
          </SheetHeader>
          <div className="flex-1 overflow-y-auto px-6 py-5">
            {requestsOpen ? (
              <EgressRequestsTable
                tenant={tenant}
                status={search.status}
                onStatusChange={(status) => set({ status })}
                canDecide
              />
            ) : null}
          </div>
        </SheetContent>
      </Sheet>
    </div>
  );
}

function Presets({ tenant }: PresetsProps) {
  const { t } = useTranslation("config");
  const query = useQuery(egressPresetsQuery(tenant));
  const toggle = useApiMutation({
    mutationFn: (v: { key: string; enabled: boolean }) =>
      api.egress.setPreset({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { preset: v.key as never },
        body: { enabled: v.enabled },
      }),
    invalidate: [configKeys.egress(tenant)],
    success: (_, v) => (v.enabled ? t("egress.presetEnabled") : t("egress.presetDisabled")),
  });
  if (query.isPending) return <Skeleton className="h-16" />;
  if (query.isError) return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  return (
    <section
      aria-label={t("egress.tabs.presets")}
      className="flex flex-col gap-2 rounded-lg border bg-card p-3"
    >
      <div className="flex items-center gap-1.5">
        <h2 className="text-sm font-medium">{t("egress.tabs.presets")}</h2>
        <HelpTip content={t("egress.presetsHelp")} />
      </div>
      <div className="flex flex-wrap gap-2">
        {(query.data.items as Preset[]).map((p) => {
          const label = t(`egress.presets.${p.key}` as never, { defaultValue: p.key });
          const id = `egress-preset-${p.key}`;
          return (
            <div
              key={p.key}
              data-testid={id}
              className="flex items-center gap-2 rounded-full border bg-background py-1 pr-2 pl-1.5"
            >
              <Switch
                id={id}
                size="sm"
                checked={p.enabled}
                aria-label={label}
                disabled={toggle.isPending}
                onCheckedChange={(enabled) => toggle.mutate({ key: p.key, enabled })}
              />
              <Label htmlFor={id} className="text-xs font-medium">
                {label}
              </Label>
              <HelpTip
                label={t("egress.presetDomainsLabel", { name: label })}
                content={
                  p.domains.length === 0 ? (
                    t("egress.presetEmpty")
                  ) : (
                    <span className="flex flex-wrap gap-1">
                      {p.domains.map((d) => (
                        <Badge key={d} variant="outline" className="font-mono">
                          {d}
                        </Badge>
                      ))}
                    </span>
                  )
                }
              />
            </div>
          );
        })}
      </div>
    </section>
  );
}

function Blocks({ tenant, search, set }: BlocksProps) {
  const { t } = useTranslation(["config", "common"]);
  const { localDateTimeToRFC3339 } = useTimeZoneFormats();
  const [allowBlock, setAllowBlock] = useState<{
    target: string;
    ports?: string;
    projectId?: string;
  } | null>(null);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [instanceSearch, setInstanceSearch] = useState("");
  const debouncedInstanceSearch = useDebouncedValue(instanceSearch.trim(), 250);
  const instances = useQuery({
    ...instancesQuery(tenant, { q: debouncedInstanceSearch || undefined }),
    enabled: pickerOpen,
    refetchInterval: false,
  });
  const instanceItems = instances.data?.items ?? [];
  const instanceById = new Map(instanceItems.map((inst) => [inst.id, inst]));
  const selectedFromList = search.instance ? instanceById.get(search.instance) : undefined;
  const selectedInstanceQuery = useQuery({
    ...instanceQuery(tenant, search.instance ?? ""),
    enabled: Boolean(search.instance) && !selectedFromList,
    refetchInterval: false,
    retry: false,
  });
  const selectedInstance = selectedFromList ?? selectedInstanceQuery.data;
  const ALL_INSTANCES = "__all__";
  const instanceNeedle = instanceSearch.trim();
  const instanceOptions: SearchPickerOption[] = [
    ...(!instanceNeedle ? [{ value: ALL_INSTANCES, label: t("config:egress.allInstances") }] : []),
    ...instanceItems.map((inst) => ({
      value: inst.id,
      label: `${inst.name} (${inst.id})`,
    })),
  ];
  if (
    instanceNeedle &&
    !instanceOptions.some((o) => o.value.toLowerCase() === instanceNeedle.toLowerCase())
  ) {
    instanceOptions.push({ value: instanceNeedle, label: instanceNeedle });
  }
  const selectedInstanceOption: SearchPickerOption | null = search.instance
    ? {
        value: search.instance,
        label: selectedInstance ? `${selectedInstance.name} (${search.instance})` : search.instance,
      }
    : null;
  const hostFilter = useSyncedDebouncedFilter(search.host, (v) =>
    set({ host: v, cursor: undefined }),
  );
  const hasFilters = Boolean(
    search.instance || hostFilter.text.trim() || search.since || search.until,
  );
  const resetFilters = () => {
    setInstanceSearch("");
    hostFilter.clear();
    set({
      instance: undefined,
      host: undefined,
      since: undefined,
      until: undefined,
      cursor: undefined,
    });
  };
  const blockFilter = {
    instance_id: search.instance,
    host: search.host || undefined,
    since: localDateTimeToRFC3339(search.since),
    until: localDateTimeToRFC3339(search.until),
  };
  const query = useQuery(egressBlocksQuery(tenant, { ...blockFilter, cursor: search.cursor }));
  const pagination = useCursorPage(
    search.cursor,
    (cursor) => set({ cursor }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "egress_blocks", tenant, ...blockFilter },
  );
  const columns: ColumnDef<Block>[] = [
    {
      id: "host",
      header: t("config:egress.fields.host"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-mono">{row.original.host || row.original.addr}</span>
          <span className="font-mono text-muted-foreground">
            {row.original.addr}:{row.original.port}
          </span>
        </div>
      ),
    },
    {
      id: "reason",
      header: t("config:egress.fields.blockReason"),
      cell: ({ row }) =>
        t(`config:egress.blockReasons.${row.original.reason}` as never, {
          defaultValue: row.original.reason,
        }),
    },
    {
      id: "instance",
      header: t("config:egress.fields.instance"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/instances/$instanceId"
          params={{ tenantSlug: tenant, instanceId: row.original.instance_id }}
          className="font-mono text-primary underline-offset-4 hover:underline"
        >
          {row.original.instance_id}
        </Link>
      ),
    },
    {
      id: "count",
      header: t("config:egress.fields.count"),
      meta: { className: "tabular-nums" },
      cell: ({ row }) => row.original.count,
    },
    {
      id: "last",
      header: t("config:egress.fields.lastSeen"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">{formatRelative(row.original.last_seen_at)}</span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-28 text-right" },
      cell: ({ row }) => {
        const target = (row.original.host || row.original.addr || "").trim();
        if (!target || classifyTarget(target) === null) return null;
        return (
          <Button
            variant="outline"
            size="sm"
            aria-label={t("config:egress.allowFromBlockLabel", { target })}
            onClick={() =>
              setAllowBlock({
                target,
                ports: row.original.port > 0 ? String(row.original.port) : undefined,
                projectId: row.original.project_id || undefined,
              })
            }
          >
            <PlusIcon data-icon="inline-start" />
            {t("config:egress.allowFromBlock")}
          </Button>
        );
      },
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(b) => b.id}
        pagination={pagination}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <div className="w-56">
              <SearchPicker
                label={t("config:egress.fields.instance")}
                placeholder={t("config:egress.allInstances")}
                searchPlaceholder={t("config:egress.searchInstance")}
                value={selectedInstanceOption}
                options={instanceOptions}
                search={instanceSearch}
                onSearchChange={setInstanceSearch}
                onOpenChange={setPickerOpen}
                onChange={(o) => {
                  setInstanceSearch("");
                  set({
                    instance: o.value === ALL_INSTANCES ? undefined : o.value,
                    cursor: undefined,
                  });
                }}
                loading={instances.isFetching}
                error={instances.error}
                onRetry={() => void instances.refetch()}
                truncated={Boolean(instances.data?.next_page_token)}
                emptyText={t("config:egress.instanceEmpty")}
              />
            </div>
            <InputGroup className="w-56">
              <InputGroupInput
                placeholder={t("config:egress.searchHost")}
                aria-label={t("config:egress.searchHost")}
                value={hostFilter.text}
                onChange={(e) => hostFilter.onChange(e.target.value)}
              />
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              {hostFilter.text ? (
                <InputGroupAddon align="inline-end">
                  <InputGroupButton
                    size="icon-xs"
                    aria-label={t("common:actions.clear")}
                    onClick={hostFilter.clear}
                  >
                    <XIcon />
                  </InputGroupButton>
                </InputGroupAddon>
              ) : null}
            </InputGroup>
            <Input
              className="w-52"
              type="datetime-local"
              aria-label={t("config:egress.since")}
              value={search.since ?? ""}
              onChange={(e) => set({ since: e.target.value || undefined, cursor: undefined })}
            />
            <Input
              className="w-52"
              type="datetime-local"
              aria-label={t("config:egress.until")}
              value={search.until ?? ""}
              onChange={(e) => set({ until: e.target.value || undefined, cursor: undefined })}
            />
            {hasFilters ? (
              <Button variant="ghost" size="sm" onClick={resetFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
          </div>
        }
        empty={
          hasFilters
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
                icon: ShieldCheckIcon,
                title: t("config:egress.noBlocks"),
                description: t("config:egress.noBlocksDescription"),
              }
        }
      />
      {allowBlock ? (
        <EgressRuleDialog
          tenant={tenant}
          initialProjectId={allowBlock.projectId}
          initialTarget={allowBlock.target}
          initialPorts={allowBlock.ports}
          onClose={() => setAllowBlock(null)}
        />
      ) : null}
    </>
  );
}
