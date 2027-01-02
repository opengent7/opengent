import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import {
  ChevronDownIcon,
  LayersIcon,
  PinIcon,
  SearchIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FilterSelect } from "~/components/FilterSelect";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { useCan } from "~/features/access/useCan";
import {
  InstanceImage,
  involvesCustomImage,
  useImageNames,
} from "~/features/custom-images/components/InstanceImage";
import { canRun } from "~/features/instances/actions";
import { type InstanceFilters, instanceKeys, instancesQuery } from "~/features/instances/api";
import {
  createRowMenuStore,
  InstanceActionsMenu,
} from "~/features/instances/components/InstanceActionsMenu";
import { resolveEnvironmentStatus } from "~/features/instances/components/InstanceT3SyncCard";
import { formatResources } from "~/features/instances/format";
import { useBulkInstanceAction } from "~/features/instances/useInstanceAction";
import { useInstanceActionUI } from "~/features/instances/useInstanceActionUI";
import { targetsQuery } from "~/features/machines/api";
import { useMemberNames } from "~/features/projects/api";
import { MemberFilterPicker } from "~/features/projects/components/MemberFilterPicker";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useCursorPage } from "~/hooks/useCursorPage";
import { formatRelative } from "~/lib/format";
import { STATUS_STYLES } from "~/lib/status";

type Instance = components["schemas"]["Instance"];
type Target = components["schemas"]["Target"];
type BulkAction = "hibernate" | "stop" | "delete";
const STATES = Object.keys(STATUS_STYLES.instance).filter((s) => s !== "purged");
const BULK: BulkAction[] = ["hibernate", "stop", "delete"];
const EMPTY_INSTANCES: Instance[] = [];
let bulkDeletePreviewSeq = 0;

function nextBulkDeletePreviewSeq() {
  return ++bulkDeletePreviewSeq;
}

export type SelectionCheckState = "none" | "some" | "all";

export type SelectionStore = {
  subscribe: (listener: () => void) => () => void;
  isSelected: (id: string) => boolean;
  getCheckState: () => SelectionCheckState;
  getSelectedIds: () => ReadonlySet<string>;
  toggle: (id: string, next?: boolean) => void;
  toggleAll: (next?: boolean) => void;
  clear: () => void;
  syncRows: (nextRowIds: readonly string[]) => void;
  getListenerCount: () => number;
};

export function createSelectionStore(): SelectionStore {
  const listeners = new Set<() => void>();
  const selected = new Set<string>();
  let rowIds: readonly string[] = [];
  let rowIdSet = new Set<string>();
  let selectedSnapshot: ReadonlySet<string> = new Set();

  const emit = () => {
    for (const listener of listeners) listener();
  };

  const rebuildSnapshot = () => {
    selectedSnapshot = new Set(selected);
  };

  const getCheckState = (): SelectionCheckState => {
    if (rowIds.length === 0 || selected.size === 0) return "none";
    if (selected.size >= rowIds.length) return "all";
    return "some";
  };

  return {
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    isSelected: (id) => selected.has(id),
    getCheckState,
    getSelectedIds: () => selectedSnapshot,
    toggle: (id, next) => {
      const has = selected.has(id);
      const shouldSelect = next ?? !has;
      if (shouldSelect && !rowIdSet.has(id)) return;
      if (shouldSelect === has) return;
      if (shouldSelect) selected.add(id);
      else selected.delete(id);
      rebuildSnapshot();
      emit();
    },
    toggleAll: (next) => {
      if (rowIds.length === 0) {
        if (selected.size === 0) return;
        selected.clear();
        rebuildSnapshot();
        emit();
        return;
      }
      const shouldSelectAll = next ?? selected.size < rowIds.length;
      if (shouldSelectAll) {
        if (selected.size === rowIds.length) return;
        selected.clear();
        for (const id of rowIds) selected.add(id);
      } else {
        if (selected.size === 0) return;
        selected.clear();
      }
      rebuildSnapshot();
      emit();
    },
    clear: () => {
      if (selected.size === 0) return;
      selected.clear();
      rebuildSnapshot();
      emit();
    },
    syncRows: (nextRowIds) => {
      const sameRows =
        nextRowIds.length === rowIds.length &&
        nextRowIds.every((id, index) => id === rowIds[index]);
      if (sameRows) return;
      const prevCheckState = getCheckState();
      const nextSet = new Set(nextRowIds);
      rowIds = Array.from(nextSet);
      rowIdSet = nextSet;
      let pruned = false;
      for (const id of selected) {
        if (!nextSet.has(id)) {
          selected.delete(id);
          pruned = true;
        }
      }
      if (pruned) rebuildSnapshot();
      const nextCheckState = getCheckState();
      if (pruned || prevCheckState !== nextCheckState) emit();
    },
    getListenerCount: () => listeners.size,
  };
}

function SelectAllCheckbox({ store, label }: { store: SelectionStore; label: string }) {
  const checkState = useSyncExternalStore(
    store.subscribe,
    store.getCheckState,
    store.getCheckState,
  );
  return (
    <Checkbox
      aria-label={label}
      checked={checkState === "all"}
      indeterminate={checkState === "some"}
      onCheckedChange={(v) => store.toggleAll(Boolean(v))}
    />
  );
}

function RowSelectCheckbox({
  store,
  id,
  label,
}: {
  store: SelectionStore;
  id: string;
  label: string;
}) {
  const checked = useSyncExternalStore(
    store.subscribe,
    () => store.isSelected(id),
    () => false,
  );
  return (
    <Checkbox
      aria-label={label}
      checked={checked}
      onCheckedChange={(v) => store.toggle(id, Boolean(v))}
    />
  );
}

type SelectionToolbarProps = {
  store: SelectionStore;
  items: readonly Instance[];
  targetMap: ReadonlyMap<string, Target>;
  onRequestBulk: (action: BulkAction, selected: Instance[]) => void;
  searchInput: RefObject<SearchInputHandle | null>;
  searchValue: string | undefined;
  onCommitSearch: (q: string | undefined) => void;
  onHasTextChange: (hasText: boolean) => void;
  searchPlaceholder: string;
  filterControls: ReactNode;
};

function SelectionToolbar({
  store,
  items,
  targetMap,
  onRequestBulk,
  searchInput,
  searchValue,
  onCommitSearch,
  onHasTextChange,
  searchPlaceholder,
  filterControls,
}: SelectionToolbarProps) {
  const { t } = useTranslation(["instances", "common"]);
  const selectedIds = useSyncExternalStore(
    store.subscribe,
    store.getSelectedIds,
    store.getSelectedIds,
  );
  const selected =
    selectedIds.size > 0 ? items.filter((i) => selectedIds.has(i.id)) : EMPTY_INSTANCES;
  const bulkCounts: Record<BulkAction, number> = { hibernate: 0, stop: 0, delete: 0 };
  for (const inst of selected) {
    const caps = inst.target_id ? targetMap.get(inst.target_id)?.sandbox?.capabilities : undefined;
    if (canRun(inst.state, "hibernate", true, false, caps)) bulkCounts.hibernate += 1;
    if (canRun(inst.state, "stop", true, false, caps)) bulkCounts.stop += 1;
    if (canRun(inst.state, "delete", true, false, caps)) bulkCounts.delete += 1;
  }
  const hasSelection = selected.length > 0;
  return (
    <>
      <DebouncedSearchInput
        className={hasSelection ? "hidden" : "w-56"}
        ref={searchInput}
        value={searchValue}
        onCommit={onCommitSearch}
        clearSize="icon-xs"
        onHasTextChange={onHasTextChange}
        placeholder={searchPlaceholder}
        aria-label={searchPlaceholder}
      />
      {hasSelection ? (
        <div className="flex items-center gap-2">
          <span className="text-xs text-muted-foreground">
            {t("instances:selected", { count: selected.length })}
          </span>
          {BULK.map((a) => {
            const n = bulkCounts[a];
            return (
              <Button
                key={a}
                size="sm"
                variant={a === "delete" ? "destructive-outline" : "outline"}
                disabled={n === 0}
                onClick={() => onRequestBulk(a, selected)}
              >
                {t(`instances:actions.${a}.label`)}
                {n > 0 && n < selected.length ? ` (${n})` : ""}
              </Button>
            );
          })}
          <Button size="sm" variant="ghost" onClick={() => store.clear()}>
            {t("common:actions.cancel")}
          </Button>
        </div>
      ) : null}
      <div className={hasSelection ? "hidden" : "contents"}>{filterControls}</div>
    </>
  );
}

type InstancesTableProps = {
  tenant: string;
  filters: InstanceFilters;
  onFiltersChange: (patch: Partial<InstanceFilters>) => void;
  fixedProject?: string;
  onCreateInstance?: () => void;
  emptyCreateVariant?: "default" | "outline";
};

export function InstancesTable({
  tenant,
  filters,
  onFiltersChange,
  fixedProject,
  onCreateInstance,
  emptyCreateVariant = "default",
}: InstancesTableProps) {
  const { t } = useTranslation(["instances", "common", "status"]);
  const navigate = useNavigate();
  const canViewProjects = useCan("projects.view");
  const canViewMachines = useCan("machines.view");
  const canViewTemplates = useCan("custom_images.view");
  const f = fixedProject ? { ...filters, project: fixedProject } : filters;
  const query = useQuery(instancesQuery(tenant, f));
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: !fixedProject });
  const members = useMemberNames(
    tenant,
    (query.data?.items ?? []).map((i) => i.owner_id),
  );
  const targets = useQuery(targetsQuery(tenant, fixedProject));
  const ui = useInstanceActionUI(tenant);
  const runBulkAction = useBulkInstanceAction(tenant);
  const [bulkPending, setBulkPending] = useState<{
    action: BulkAction;
    eligible: Instance[];
    skipped: number;
    openSeq: number;
  } | null>(null);
  const imageName = useImageNames(tenant, (query.data?.items ?? []).some(involvesCustomImage));
  const [selectionStore] = useState(createSelectionStore);
  const [menuStore] = useState(createRowMenuStore);
  const items = query.data?.items;
  useLayoutEffect(() => {
    selectionStore.syncRows((items ?? EMPTY_INSTANCES).map((i) => i.id));
  }, [items, selectionStore]);
  const selectionScopeKey = `${tenant}\0${f.project ?? ""}\0${f.owner ?? ""}\0${f.target ?? ""}\0${f.q ?? ""}\0${f.cursor ?? ""}\0${(f.state ?? []).join(",")}`;
  const prevScopeKeyRef = useRef(selectionScopeKey);
  useLayoutEffect(() => {
    if (prevScopeKeyRef.current !== selectionScopeKey) {
      prevScopeKeyRef.current = selectionScopeKey;
      selectionStore.clear();
      menuStore.clear();
    }
  }, [selectionScopeKey, selectionStore, menuStore]);
  useEffect(
    () => () => {
      selectionStore.clear();
      menuStore.clear();
    },
    [selectionStore, menuStore],
  );
  const set = (patch: Partial<InstanceFilters>) => {
    selectionStore.clear();
    onFiltersChange({ ...patch, cursor: undefined });
  };
  const searchInput = useRef<SearchInputHandle>(null);
  const [hasSearchText, setHasSearchText] = useState(false);
  const pagination = useCursorPage(
    filters.cursor,
    (cursor) => onFiltersChange({ cursor }),
    query.data?.next_page_token,
    query.isPlaceholderData,
    { list: "instances", tenant, ...f, q: f.q || undefined, cursor: undefined },
  );

  const projectNameById = new Map((projects.data ?? []).map((p) => [p.id, p.name]));
  const targetMap = new Map((targets.data?.items ?? []).map((x) => [x.id, x]));
  const projectName = (id: string) => projectNameById.get(id) ?? id;
  const member = (id: string) => members.member(id);
  const targetById = (id?: string) => (id ? targetMap.get(id) : undefined);
  const targetName = (id?: string) => (id ? (targetById(id)?.name ?? id) : "—");

  const columns: ColumnDef<Instance>[] = [
    {
      id: "select",
      meta: { className: "w-8" },
      header: () => <SelectAllCheckbox store={selectionStore} label={t("instances:selectAll")} />,
      cell: ({ row }) => (
        <RowSelectCheckbox
          store={selectionStore}
          id={row.original.id}
          label={t("instances:select", { name: row.original.name })}
        />
      ),
    },
    {
      id: "name",
      header: t("instances:fields.name"),
      cell: ({ row }) => (
        <Link
          to="/t/$tenantSlug/instances/$instanceId"
          params={{ tenantSlug: tenant, instanceId: row.original.id }}
          className="flex items-center gap-1.5 font-medium hover:underline"
        >
          {row.original.name}
          {row.original.pinned ? (
            <PinIcon className="size-3 text-muted-foreground" aria-label={t("instances:pinned")} />
          ) : null}
        </Link>
      ),
    },
    ...(fixedProject
      ? []
      : [
          {
            id: "project",
            header: t("instances:fields.project"),
            meta: { label: t("instances:fields.project") },
            cell: ({ row }) =>
              canViewProjects ? (
                <Link
                  to="/t/$tenantSlug/projects/$projectId"
                  params={{ tenantSlug: tenant, projectId: row.original.project_id }}
                  className="hover:underline"
                >
                  {projectName(row.original.project_id)}
                </Link>
              ) : (
                projectName(row.original.project_id)
              ),
          } satisfies ColumnDef<Instance>,
        ]),
    {
      id: "owner",
      header: t("instances:fields.owner"),
      meta: { label: t("instances:fields.owner") },
      cell: ({ row }) => {
        const m = member(row.original.owner_id);
        if (!m && members.query.isPending) return <Skeleton className="h-4 w-24" />;
        return <span title={m?.email}>{m ? m.name || m.email : row.original.owner_id}</span>;
      },
    },
    {
      id: "state",
      header: t("instances:fields.state"),
      meta: { label: t("instances:fields.state") },
      cell: ({ row }) => <StatusBadge kind="instance" status={row.original.state} />,
    },
    {
      id: "t3Sync",
      header: t("instances:fields.t3Sync"),
      meta: { label: t("instances:fields.t3Sync") },
      cell: ({ row }) => {
        const inst = row.original;
        const envStatus = resolveEnvironmentStatus(inst);
        const policyDrift =
          Boolean(inst.policy_restart_required_at) ||
          Boolean(
            inst.desired_managed_policy_digest &&
            inst.applied_managed_policy_digest &&
            inst.desired_managed_policy_digest !== inst.applied_managed_policy_digest,
          );
        const restartBadges = [
          inst.capability_restart_required_at ? "capability" : null,
          inst.model_restart_required_at ? "model" : null,
          policyDrift ? "policy" : null,
        ].filter((x): x is "capability" | "model" | "policy" => x !== null);
        const warningBadges = [
          inst.image_warning ? "image" : null,
          inst.egress_warning ? "egress" : null,
          inst.rebuild_warning ? "rebuild" : null,
        ].filter((x): x is "image" | "egress" | "rebuild" => x !== null);
        if (!envStatus && restartBadges.length === 0 && warningBadges.length === 0) {
          return <span className="text-muted-foreground">—</span>;
        }
        return (
          <div className="flex flex-wrap items-center gap-1">
            {envStatus ? (
              <Badge
                variant={envStatus === "applied" ? "secondary" : "outline"}
                title={inst.environment_id}
              >
                {t(`instances:t3.statuses.${envStatus}`)}
              </Badge>
            ) : null}
            {restartBadges.map((kind) => (
              <Badge key={kind} variant="outline">
                {t(`instances:t3.restartBadge.${kind}`)}
              </Badge>
            ))}
            {warningBadges.map((kind) => (
              <Badge key={kind} variant="destructive">
                {t(`instances:t3.warningBadge.${kind}`)}
              </Badge>
            ))}
          </div>
        );
      },
    },
    {
      id: "target",
      header: t("instances:fields.target"),
      meta: { label: t("instances:fields.target") },
      cell: ({ row }) =>
        canViewMachines && row.original.target_id ? (
          <Link
            to="/t/$tenantSlug/targets/$targetId"
            params={{ tenantSlug: tenant, targetId: row.original.target_id }}
            className="text-muted-foreground hover:text-foreground hover:underline"
          >
            {targetName(row.original.target_id)}
          </Link>
        ) : (
          <span className="text-muted-foreground">{targetName(row.original.target_id)}</span>
        ),
    },
    {
      id: "class",
      header: t("instances:fields.class"),
      meta: { label: t("instances:fields.class") },
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-mono">{row.original.instance_class}</span>
          <span className="text-muted-foreground tabular-nums">
            {formatResources(row.original.resources)}
          </span>
        </div>
      ),
    },
    {
      id: "runtime",
      header: t("instances:fields.runtime"),
      meta: { label: t("instances:fields.runtime") },
      cell: ({ row }) => (
        <div className="flex flex-col gap-1 font-mono text-muted-foreground">
          <span>
            {row.original.sandbox?.upgrade_pending?.sandbox_runtime_version_id ??
              row.original.runtime_version_id}
          </span>
          {row.original.pending_runtime_version_id || row.original.sandbox?.upgrade_pending ? (
            <span>
              {t("instances:upgrade.pending", {
                version: row.original.pending_runtime_version_id ?? row.original.runtime_version_id,
              })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "image",
      header: t("instances:fields.image"),
      meta: { label: t("instances:fields.image") },
      cell: ({ row }) => (
        <InstanceImage tenant={tenant} instance={row.original} imageName={imageName} />
      ),
    },
    {
      id: "lastActive",
      header: t("instances:fields.lastActive"),
      meta: { label: t("instances:fields.lastActive") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.last_active_at ? formatRelative(row.original.last_active_at) : "—"}
        </span>
      ),
    },
    {
      id: "deleteAfter",
      header: t("instances:fields.deleteAfter"),
      meta: { label: t("instances:fields.deleteAfter") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.delete_after ? formatRelative(row.original.delete_after) : "—"}
        </span>
      ),
    },
    {
      id: "hibernateAt",
      header: t("instances:fields.hibernateAt"),
      meta: { label: t("instances:fields.hibernateAt") },
      cell: ({ row }) =>
        row.original.hibernate_at ? (
          <span className="text-muted-foreground">{formatRelative(row.original.hibernate_at)}</span>
        ) : null,
    },
    {
      id: "reclaimAt",
      header: t("instances:fields.reclaimAt"),
      meta: { label: t("instances:fields.reclaimAt") },
      cell: ({ row }) =>
        row.original.reclaim_at ? (
          <span className="text-muted-foreground">{formatRelative(row.original.reclaim_at)}</span>
        ) : null,
    },
    {
      id: "archiveExpiresAt",
      header: t("instances:fields.archiveExpiresAt"),
      meta: { label: t("instances:fields.archiveExpiresAt") },
      cell: ({ row }) =>
        row.original.archive_expires_at ? (
          <span className="text-muted-foreground">
            {formatRelative(row.original.archive_expires_at)}
          </span>
        ) : null,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => (
        <InstanceActionsMenu
          instance={row.original}
          capabilities={targetById(row.original.target_id)?.sandbox?.capabilities}
          onAction={ui.request}
          menuStore={menuStore}
        />
      ),
    },
  ];

  const deletePreviewIds =
    bulkPending?.action === "delete" ? bulkPending.eligible.map((i) => i.id) : [];
  const deletePreview = useQuery({
    queryKey: [
      ...instanceKeys.all(tenant),
      "delete-preview",
      bulkPending?.openSeq ?? 0,
      deletePreviewIds,
    ],
    queryFn: ({ signal }) =>
      api.instances.previewDelete({
        body: { instance_ids: deletePreviewIds, force: false },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    enabled: deletePreviewIds.length > 0,
    networkMode: "always",
    staleTime: 0,
    gcTime: 0,
    refetchOnMount: "always",
    retry: false,
  });
  const deletePreviewPending =
    deletePreview.isPending || deletePreview.isFetching || deletePreview.isPaused;
  const deletePreviewBlocked =
    bulkPending?.action === "delete" &&
    (deletePreviewPending || deletePreview.isError || !deletePreview.data);
  const requestBulk = (action: BulkAction, selected: Instance[]) => {
    const eligible = selected.filter((i) =>
      canRun(i.state, action, true, false, targetById(i.target_id)?.sandbox?.capabilities),
    );
    if (eligible.length === 0) return;
    setBulkPending({
      action,
      eligible,
      skipped: selected.length - eligible.length,
      openSeq: nextBulkDeletePreviewSeq(),
    });
  };
  const bulkDescription = (req: { action: BulkAction; eligible: Instance[]; skipped: number }) => {
    const preview = req.eligible
      .slice(0, 5)
      .map((i) => i.name)
      .join(", ");
    const names =
      req.eligible.length > 5
        ? t("instances:bulk.moreNames", { names: preview, count: req.eligible.length })
        : preview;
    const parts = [
      t(`instances:bulk.${req.action}.description`, { count: req.eligible.length }),
      t("instances:bulk.targets", { names }),
    ];
    if (req.skipped > 0) parts.push(t("instances:bulk.skipped", { count: req.skipped }));
    return parts.join(" ");
  };
  const filtered = Boolean(
    hasSearchText ||
    filters.q ||
    filters.owner ||
    filters.target ||
    filters.state?.length ||
    (!fixedProject && filters.project),
  );

  const filterControls = (
    <>
      {fixedProject ? null : (
        <FilterSelect
          label={t("instances:fields.project")}
          allLabel={t("instances:filters.allProjects")}
          value={filters.project}
          options={(projects.data ?? []).map((p) => ({ value: p.id, label: p.name }))}
          onChange={(project) => set({ project })}
        />
      )}
      <DropdownMenu>
        <DropdownMenuTrigger
          render={
            <Button variant="outline" size="sm" className="border-input font-normal shadow-none" />
          }
        >
          {filters.state?.length
            ? t("instances:filters.states", { count: filters.state.length })
            : t("instances:filters.allStates")}
          <ChevronDownIcon data-icon="inline-end" className="text-muted-foreground" />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="max-h-80 w-44 overflow-y-auto">
          <DropdownMenuGroup>
            {STATES.map((s) => (
              <DropdownMenuCheckboxItem
                key={s}
                checked={filters.state?.includes(s) ?? false}
                onCheckedChange={(v) => {
                  const cur = filters.state ?? [];
                  const next = v ? [...cur, s] : cur.filter((x) => x !== s);
                  set({ state: next.length ? next : undefined });
                }}
              >
                {t(`status:instance.${s}` as never)}
              </DropdownMenuCheckboxItem>
            ))}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <MemberFilterPicker
        tenant={tenant}
        projectId={fixedProject}
        label={t("instances:fields.owner")}
        allLabel={t("instances:filters.allOwners")}
        value={filters.owner}
        onChange={(owner) => set({ owner })}
      />
      <FilterSelect
        label={t("instances:fields.target")}
        allLabel={t("instances:filters.allTargets")}
        value={filters.target}
        options={(targets.data?.items ?? []).map((x) => ({ value: x.id, label: x.name }))}
        onChange={(target) => set({ target })}
      />
      {filtered ? (
        <Button
          variant="ghost"
          size="sm"
          onClick={() => {
            searchInput.current?.resetDraft();
            set({
              q: undefined,
              owner: undefined,
              target: undefined,
              state: undefined,
              project: undefined,
            });
          }}
        >
          <XIcon data-icon="inline-start" />
          {t("instances:filters.clear")}
        </Button>
      ) : null}
    </>
  );

  return (
    <>
      <DataTable
        columns={columns}
        data={items}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(i) => i.id}
        onRowClick={(row) =>
          void navigate({
            to: "/t/$tenantSlug/instances/$instanceId",
            params: { tenantSlug: tenant, instanceId: row.id },
          })
        }
        pagination={pagination}
        defaultHidden={[
          "runtime",
          "deleteAfter",
          "image",
          "hibernateAt",
          "reclaimAt",
          "archiveExpiresAt",
        ]}
        toolbar={
          <SelectionToolbar
            store={selectionStore}
            items={items ?? EMPTY_INSTANCES}
            targetMap={targetMap}
            onRequestBulk={requestBulk}
            searchInput={searchInput}
            searchValue={filters.q}
            onCommitSearch={(q) => set({ q })}
            onHasTextChange={setHasSearchText}
            searchPlaceholder={t("instances:search")}
            filterControls={filterControls}
          />
        }
        empty={
          filtered
            ? { icon: SearchIcon, title: t("instances:empty.filtered") }
            : {
                icon: LayersIcon,
                title: t("instances:empty.title"),
                description: t("instances:empty.description"),
                ...(onCreateInstance || canViewTemplates
                  ? {
                      action: (
                        <div className="flex flex-wrap items-center justify-center gap-2">
                          {onCreateInstance ? (
                            <Button
                              size="sm"
                              variant={emptyCreateVariant}
                              onClick={onCreateInstance}
                            >
                              {t("instances:create.button")}
                            </Button>
                          ) : null}
                          {canViewTemplates ? (
                            <Button
                              size="sm"
                              variant="outline"
                              nativeButton={false}
                              render={
                                <Link
                                  to="/t/$tenantSlug/config/custom-images"
                                  params={{ tenantSlug: tenant }}
                                  search={f.project ? { project: f.project } : {}}
                                />
                              }
                            >
                              {t("instances:create.browseTemplates")}
                            </Button>
                          ) : null}
                        </div>
                      ),
                    }
                  : {}),
              }
        }
      />
      {ui.dialog}
      {bulkPending ? (
        <ConfirmDialog
          open
          onOpenChange={(o) => !o && setBulkPending(null)}
          title={t(`instances:bulk.${bulkPending.action}.title`, {
            count: bulkPending.eligible.length,
          })}
          description={bulkDescription(bulkPending)}
          confirmLabel={t("instances:bulk.confirm", {
            action: t(`instances:actions.${bulkPending.action}.label`),
            count: bulkPending.eligible.length,
          })}
          confirmDisabled={deletePreviewBlocked}
          destructive={bulkPending.action === "stop" || bulkPending.action === "delete"}
          onConfirm={async () => {
            const { action, eligible } = bulkPending;
            selectionStore.clear();
            void runBulkAction(action, eligible);
          }}
        >
          {bulkPending.action === "delete" && deletePreviewPending ? (
            <div
              className="flex items-center gap-2 text-xs text-muted-foreground"
              data-testid="bulk-delete-preview-loading"
            >
              <Spinner />
              <span>{t("common:status.loading")}</span>
            </div>
          ) : bulkPending.action === "delete" && deletePreview.isError ? (
            <ErrorAlert error={deletePreview.error} onRetry={() => void deletePreview.refetch()} />
          ) : null}
          {bulkPending.action === "delete" && deletePreview.data ? (
            <Alert data-testid="bulk-delete-preview">
              <TriangleAlertIcon />
              <AlertTitle>{t("instances:bulk.deletePreview.title")}</AlertTitle>
              <AlertDescription>
                <ul className="mt-1 flex flex-col gap-1 text-xs">
                  {deletePreview.data.immediate_purge_count > 0 ? (
                    <li className="font-medium text-destructive">
                      {t("instances:bulk.deletePreview.immediatePurge", {
                        count: deletePreview.data.immediate_purge_count,
                      })}
                    </li>
                  ) : null}
                  {deletePreview.data.grace_period_count > 0 ? (
                    <li>
                      {t("instances:bulk.deletePreview.gracePeriod", {
                        count: deletePreview.data.grace_period_count,
                      })}
                    </li>
                  ) : null}
                  {deletePreview.data.recovery_protected_count > 0 ? (
                    <li>
                      {t("instances:bulk.deletePreview.recoveryProtected", {
                        count: deletePreview.data.recovery_protected_count,
                      })}
                    </li>
                  ) : null}
                  {deletePreview.data.recovery_blocked_count > 0 ? (
                    <li className="font-medium text-destructive">
                      {t("instances:bulk.deletePreview.recoveryBlocked", {
                        count: deletePreview.data.recovery_blocked_count,
                      })}
                    </li>
                  ) : null}
                  {deletePreview.data.ineligible_count > 0 ? (
                    <li className="text-muted-foreground">
                      {t("instances:bulk.deletePreview.ineligible", {
                        count: deletePreview.data.ineligible_count,
                      })}
                    </li>
                  ) : null}
                </ul>
              </AlertDescription>
            </Alert>
          ) : null}
        </ConfirmDialog>
      ) : null}
    </>
  );
}
