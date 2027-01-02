import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { PlusIcon, RotateCcwIcon, SearchIcon, ShieldCheckIcon, XIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";
import { egressBlocksQuery } from "~/features/config/api";
import type { EgressSearch } from "~/features/config/components/EgressPage";
import { classifyTarget } from "~/features/config/egress";
import { instanceQuery, instancesQuery } from "~/features/instances/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";
import { useSyncedDebouncedFilter } from "~/hooks/useSyncedDebouncedFilter";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { formatRelative } from "~/lib/format";

type Block = components["schemas"]["EgressBlock"];

const loadEgressRuleDialog = () =>
  import("~/features/config/components/EgressRuleDialog").then((m) => ({
    default: m.EgressRuleDialog,
  }));

export type EgressBlocksTabProps = {
  tenant: string;
  search: EgressSearch;
  set: (patch: Partial<EgressSearch>) => void;
};

export function EgressBlocksTab({ tenant, search, set }: EgressBlocksTabProps) {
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
        <LazyDeferredDialog
          load={loadEgressRuleDialog}
          onClose={() => setAllowBlock(null)}
          componentProps={{
            tenant,
            initialProjectId: allowBlock.projectId,
            initialTarget: allowBlock.target,
            initialPorts: allowBlock.ports,
            onClose: () => setAllowBlock(null),
          }}
        />
      ) : null}
    </>
  );
}
