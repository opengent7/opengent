import type { components } from "@opengent/sdk";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { CpuIcon, MoreHorizontalIcon, RotateCcwIcon } from "~/components/icons";
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { DebouncedSearchInput, type SearchInputHandle } from "~/components/DebouncedSearchInput";
import { FilterSelect } from "~/components/FilterSelect";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { nodeMutationFilters, tenantHeaders } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatBytes, formatNumber, formatRelative } from "~/lib/format";

type Node = components["schemas"]["Node"] & { target?: { id: string; name: string } };

type NodeMenuOpenIntent = "pointer" | "first" | "last";

type NodeMenuStore = {
  subscribeRow: (id: string, listener: () => void) => () => void;
  getIntent: (id: string) => NodeMenuOpenIntent | null;
  open: (id: string, intent: NodeMenuOpenIntent) => void;
  clear: (id?: string) => void;
};

function createNodeMenuStore(): NodeMenuStore {
  const listenersById = new Map<string, Set<() => void>>();
  let activeId: string | null = null;
  let activeIntent: NodeMenuOpenIntent | null = null;

  const notify = (id: string | null) => {
    if (!id) return;
    const set = listenersById.get(id);
    if (!set) return;
    for (const listener of set) listener();
  };

  return {
    subscribeRow: (id, listener) => {
      let set = listenersById.get(id);
      if (!set) {
        set = new Set();
        listenersById.set(id, set);
      }
      set.add(listener);
      return () => {
        set.delete(listener);
        if (set.size === 0) listenersById.delete(id);
      };
    },
    getIntent: (id) => (activeId === id ? activeIntent : null),
    open: (id, intent) => {
      if (activeId === id && activeIntent === intent) return;
      const prevId = activeId;
      activeId = id;
      activeIntent = intent;
      if (prevId && prevId !== id) notify(prevId);
      notify(id);
    },
    clear: (id) => {
      if (activeId === null) return;
      if (id !== undefined && activeId !== id) return;
      const prevId = activeId;
      activeId = null;
      activeIntent = null;
      notify(prevId);
    },
  };
}

type IndexedNode = { node: Node; haystack: string };

const nodeIndexCache = new WeakMap<readonly Node[], IndexedNode[]>();

function getIndexedNodes(nodes: readonly Node[] | undefined): IndexedNode[] | undefined {
  if (!nodes) return undefined;
  let indexed = nodeIndexCache.get(nodes);
  if (!indexed) {
    indexed = nodes.map((n) => ({
      node: n,
      haystack: [n.hostname, n.id, n.target?.name, n.status, n.os, n.arch, n.agent_version]
        .filter(Boolean)
        .join(" ")
        .toLowerCase(),
    }));
    nodeIndexCache.set(nodes, indexed);
  }
  return indexed;
}

type NodesTableProps = {
  tenant: string;
  nodes: Node[] | undefined;
  isPending: boolean;
  error: unknown;
  onRetry: () => void;
  showTarget?: boolean;
  targetId?: string;
  empty: { title: string; description?: string; action?: React.ReactNode };
  toolbar?: React.ReactNode;
};

const NODE_STATUS_FILTERS = ["ready", "not_ready", "pending", "cordoned", "draining"] as const;
type NodeStatusFilter = (typeof NODE_STATUS_FILTERS)[number];

export function NodesTable({
  tenant,
  nodes,
  isPending,
  error,
  onRetry,
  showTarget,
  targetId,
  empty,
  toolbar,
}: NodesTableProps) {
  const { t } = useTranslation(["machines", "status", "common"]);
  const searchInput = useRef<SearchInputHandle>(null);
  const [searchText, setSearchText] = useState<string | undefined>();
  const [hasSearchText, setHasSearchText] = useState(false);
  const [statusFilter, setStatusFilter] = useState<NodeStatusFilter | undefined>();
  const [targetFilter, setTargetFilter] = useState<string | undefined>();
  const needle = (searchText ?? "").trim().toLowerCase();
  const targetOptions = showTarget
    ? Array.from(
        new Map(
          (nodes ?? [])
            .filter((n): n is Node & { target: { id: string; name: string } } => Boolean(n.target))
            .map((n) => [n.target.id, n.target.name] as const),
        ).entries(),
      ).map(([value, label]) => ({ value, label }))
    : [];
  const hasFilters = Boolean(hasSearchText || needle || statusFilter || targetFilter);
  const indexedNodes = getIndexedNodes(nodes);
  const filteredNodes = indexedNodes
    ? needle || statusFilter || (showTarget && targetFilter)
      ? indexedNodes
          .filter(({ node: n, haystack }) => {
            if (statusFilter === "cordoned" && !n.cordoned) return false;
            if (statusFilter === "draining" && !n.draining) return false;
            if (
              statusFilter &&
              statusFilter !== "cordoned" &&
              statusFilter !== "draining" &&
              n.status !== statusFilter
            ) {
              return false;
            }
            if (showTarget && targetFilter && n.target?.id !== targetFilter) return false;
            if (!needle) return true;
            return haystack.includes(needle);
          })
          .map((entry) => entry.node)
      : nodes
    : undefined;
  const resetFilters = () => {
    searchInput.current?.resetDraft();
    setSearchText(undefined);
    setStatusFilter(undefined);
    setTargetFilter(undefined);
  };
  const [confirming, setConfirming] = useState<{
    node: Node;
    action: "cordon" | "drain" | "remove";
  } | null>(null);
  const [menuStore] = useState(createNodeMenuStore);
  useEffect(() => () => menuStore.clear(), [menuStore]);
  const op = useApiMutation({
    mutationFn: (v: { node: Node; action: "cordon" | "uncordon" | "drain" | "remove" }) => {
      const path = { target: v.node.target?.id ?? targetId!, node: v.node.id };
      const headers = tenantHeaders(tenant);
      if (v.action === "cordon") return api.targets.cordonNode({ path, headers });
      if (v.action === "uncordon") return api.targets.uncordonNode({ path, headers });
      if (v.action === "drain") return api.targets.drainNode({ path, headers });
      return api.targets.deleteNode({ path, headers });
    },
    invalidateFilters: ({ node }) => nodeMutationFilters(tenant, node.target?.id ?? targetId!),
    success: (_, v) => t(`machines:nodeActions.${v.action}Done`, { name: v.node.hostname }),
  });

  const columns: ColumnDef<Node>[] = [
    {
      id: "hostname",
      header: t("machines:node.hostname"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.hostname || row.original.id}</span>
          <span className="font-mono text-muted-foreground">{row.original.id}</span>
        </div>
      ),
    },
    ...(showTarget
      ? [
          {
            id: "target",
            header: t("machines:node.target"),
            cell: ({ row }) =>
              row.original.target ? (
                <Link
                  to="/t/$tenantSlug/targets/$targetId"
                  params={{ tenantSlug: tenant, targetId: row.original.target.id }}
                  className="hover:underline"
                >
                  {row.original.target.name}
                </Link>
              ) : null,
          } satisfies ColumnDef<Node>,
        ]
      : []),
    {
      id: "status",
      header: t("machines:fields.status"),
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          <StatusBadge kind="node" status={row.original.status} />
          {row.original.draining ? (
            <StatusBadge kind="node" status="draining" />
          ) : row.original.cordoned ? (
            <StatusBadge kind="node" status="cordoned" />
          ) : null}
        </div>
      ),
    },
    {
      id: "firewall",
      header: t("machines:node.firewall"),
      cell: ({ row }) => {
        const status = row.original.firewall_status ?? "unknown";
        return (
          <div className="flex max-w-56 flex-col gap-1">
            <StatusBadge kind="firewall" status={status} />
            {status !== "healthy" ? (
              <span className="text-xs text-muted-foreground">
                {t(`machines:node.firewallHelp.${status}`)}
              </span>
            ) : null}
          </div>
        );
      },
    },
    {
      id: "resources",
      header: t("machines:node.resources"),
      meta: { label: t("machines:node.resources") },
      cell: ({ row }) => {
        const { used, capacity } = row.original;
        return (
          <div className="flex flex-col tabular-nums">
            <span>
              {formatNumber(used.cpu_millis / 1000)} / {formatNumber(capacity.cpu_millis / 1000)}{" "}
              vCPU
            </span>
            <span className="text-muted-foreground">
              {formatBytes(used.memory_bytes)} / {formatBytes(capacity.memory_bytes)}
            </span>
          </div>
        );
      },
    },
    {
      id: "instances",
      header: t("machines:node.instances"),
      meta: { label: t("machines:node.instances"), className: "tabular-nums" },
      cell: ({ row }) => row.original.running_instances,
    },
    {
      id: "platform",
      header: t("machines:node.platform"),
      meta: { label: t("machines:node.platform") },
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span>
            {row.original.os} / {row.original.arch} /{" "}
            {t(`machines:formFactor.${row.original.form_factor}` as never, {
              defaultValue: row.original.form_factor,
            })}
          </span>
          <span className="font-mono text-muted-foreground">{row.original.kernel}</span>
        </div>
      ),
    },
    {
      id: "sandbox",
      header: t("machines:node.sandbox"),
      meta: { label: t("machines:node.sandbox") },
      cell: ({ row }) => (
        <div className="flex flex-wrap gap-1">
          {row.original.sandbox_runtimes.map((r) => (
            <Badge key={r} variant="secondary" className="font-mono">
              {r}
            </Badge>
          ))}
        </div>
      ),
    },
    {
      id: "agent",
      header: t("machines:node.agent"),
      meta: { label: t("machines:node.agent") },
      cell: ({ row }) => <span className="font-mono">{row.original.agent_version || "—"}</span>,
    },
    {
      id: "heartbeat",
      header: t("machines:node.heartbeat"),
      meta: { label: t("machines:node.heartbeat") },
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {row.original.last_heartbeat_at ? formatRelative(row.original.last_heartbeat_at) : "—"}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => (
        <NodeActionsMenu
          node={row.original}
          menuStore={menuStore}
          onUncordon={(node) => op.mutate({ node, action: "uncordon" })}
          onConfirm={(node, action) => setConfirming({ node, action })}
        />
      ),
    },
  ];

  return (
    <>
      <DataTable
        columns={columns}
        data={filteredNodes}
        isPending={isPending}
        error={error}
        onRetry={onRetry}
        getRowId={(n) => n.id}
        defaultHidden={["agent", "sandbox"]}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <DebouncedSearchInput
              ref={searchInput}
              className="w-60"
              value={searchText}
              onCommit={setSearchText}
              onHasTextChange={setHasSearchText}
              clearSize="icon-xs"
              placeholder={t("machines:searchNodesPlaceholder")}
              aria-label={t("machines:searchNodesPlaceholder")}
            />
            <FilterSelect
              label={t("machines:fields.status")}
              allLabel={t("machines:allStatuses")}
              value={statusFilter}
              options={NODE_STATUS_FILTERS.map((s) => ({
                value: s,
                label: t(`status:node.${s}`),
              }))}
              onChange={(v) => setStatusFilter(v as NodeStatusFilter | undefined)}
            />
            {showTarget && targetOptions.length > 0 ? (
              <FilterSelect
                label={t("machines:node.target")}
                allLabel={t("machines:allTargets")}
                value={targetFilter}
                options={targetOptions}
                onChange={setTargetFilter}
              />
            ) : null}
            {hasFilters ? (
              <Button variant="ghost" size="sm" onClick={resetFilters}>
                <RotateCcwIcon data-icon="inline-start" />
                {t("common:actions.resetFilters")}
              </Button>
            ) : null}
            {toolbar}
          </div>
        }
        hasFilters={hasFilters}
        onResetFilters={resetFilters}
        empty={{ icon: CpuIcon, ...empty }}
      />
      <ConfirmDialog
        open={confirming !== null}
        onOpenChange={(o) => !o && setConfirming(null)}
        title={
          confirming
            ? t(`machines:nodeActions.${confirming.action}Title`)
            : t("machines:nodeActions.removeTitle")
        }
        description={
          confirming
            ? t(`machines:nodeActions.${confirming.action}Description`, {
                name: confirming.node.hostname || confirming.node.id,
                count: confirming.node.running_instances,
              })
            : ""
        }
        confirmLabel={
          confirming
            ? t(`machines:nodeActions.${confirming.action}`)
            : t("machines:nodeActions.remove")
        }
        destructive={confirming?.action !== "cordon"}
        onConfirm={async () => {
          if (confirming) {
            await op.mutateAsync({ node: confirming.node, action: confirming.action });
          }
        }}
      />
    </>
  );
}

function MountedNodeActionsMenu({
  node,
  onUncordon,
  onConfirm,
  initialOpenIntent,
}: {
  node: Node;
  onUncordon: (node: Node) => void;
  onConfirm: (node: Node, action: "cordon" | "drain" | "remove") => void;
  initialOpenIntent: NodeMenuOpenIntent;
}) {
  const { t } = useTranslation(["machines", "common"]);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const didReplayRef = useRef(false);
  const isKeyboardMount = initialOpenIntent !== "pointer";

  useLayoutEffect(() => {
    if (didReplayRef.current) return;
    didReplayRef.current = true;
    if (!isKeyboardMount) return;
    const trigger = triggerRef.current;
    if (!trigger) return;
    trigger.focus();
    trigger.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: initialOpenIntent === "last" ? "ArrowUp" : "ArrowDown",
        bubbles: true,
        cancelable: true,
      }),
    );
  }, [initialOpenIntent, isKeyboardMount]);

  return (
    <DropdownMenu defaultOpen={!isKeyboardMount}>
      <DropdownMenuTrigger
        render={
          <Button
            ref={triggerRef}
            variant="ghost"
            size="icon-sm"
            aria-label={t("machines:node.actionsFor", { name: node.hostname || node.id })}
          />
        }
      >
        <MoreHorizontalIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        className="w-44"
        finalFocus={(closeType) => (closeType === "keyboard" ? triggerRef.current : true)}
      >
        <DropdownMenuGroup>
          {node.cordoned ? (
            <DropdownMenuItem onClick={() => onUncordon(node)}>
              {t("machines:nodeActions.uncordon")}
            </DropdownMenuItem>
          ) : (
            <DropdownMenuItem onClick={() => onConfirm(node, "cordon")}>
              {t("machines:nodeActions.cordon")}
            </DropdownMenuItem>
          )}
          {node.draining ? null : (
            <DropdownMenuItem onClick={() => onConfirm(node, "drain")}>
              {t("machines:nodeActions.drain")}
            </DropdownMenuItem>
          )}
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuGroup>
          <DropdownMenuItem variant="destructive" onClick={() => onConfirm(node, "remove")}>
            {t("machines:nodeActions.remove")}
          </DropdownMenuItem>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function NodeActionsMenu({
  node,
  menuStore,
  onUncordon,
  onConfirm,
}: {
  node: Node;
  menuStore: NodeMenuStore;
  onUncordon: (node: Node) => void;
  onConfirm: (node: Node, action: "cordon" | "drain" | "remove") => void;
}) {
  const { t } = useTranslation(["machines", "common"]);
  const openIntent = useSyncExternalStore(
    (listener) => menuStore.subscribeRow(node.id, listener),
    () => menuStore.getIntent(node.id),
    () => null,
  );

  if (openIntent === null) {
    return (
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={t("machines:node.actionsFor", { name: node.hostname || node.id })}
        aria-haspopup="menu"
        aria-expanded={false}
        onClick={() => menuStore.open(node.id, "pointer")}
        onKeyDown={(e) => {
          if (e.key === "ArrowUp") {
            e.preventDefault();
            menuStore.open(node.id, "last");
          } else if (e.key === "ArrowDown" || e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            menuStore.open(node.id, "first");
          }
        }}
      >
        <MoreHorizontalIcon />
      </Button>
    );
  }

  return (
    <MountedNodeActionsMenu
      node={node}
      onUncordon={onUncordon}
      onConfirm={onConfirm}
      initialOpenIntent={openIntent}
    />
  );
}
