import type { components } from "@opengent/sdk";
import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  BlocksIcon,
  BotIcon,
  FileTextIcon,
  GlobeIcon,
  KeyRoundIcon,
  PlugIcon,
  PlusIcon,
  SearchIcon,
  ServerCogIcon,
  ShieldCheckIcon,
  TriangleAlertIcon,
} from "~/components/icons";
import { useDeferredValue, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage, errorRequestId } from "~/api/errors";
import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { SearchInput } from "~/components/SearchInput";
import { StatusBadge } from "~/components/StatusBadge";
import { VendorLogo } from "~/components/VendorLogo";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { toast } from "~/components/ui/toast";
import { useCan } from "~/features/access/useCan";
import {
  capKeys,
  instructionsQuery,
  mcpQuery,
  pluginsQuery,
  skillsQuery,
  subagentsQuery,
} from "~/features/capabilities/api";
import type { CustomMcpPrefill } from "~/features/capabilities/components/CapabilityDiscoverSection";
import {
  CapabilityMenu,
  useCapabilityTableActions,
} from "~/features/capabilities/components/CapabilityMenu";
import {
  type Mode,
  ModeSelect,
  useCapabilityModeMutation,
} from "~/features/capabilities/components/ModeSelect";

const loadSkillDialog = () =>
  import("~/features/capabilities/components/SkillDialog").then((m) => ({
    default: m.SkillDialog,
  }));
const loadVersionDialog = () =>
  import("~/features/capabilities/components/VersionDialog").then((m) => ({
    default: m.VersionDialog,
  }));
const loadVersionsSheet = () =>
  import("~/features/capabilities/components/VersionsSheet").then((m) => ({
    default: m.VersionsSheet,
  }));
const loadMcpDialog = () =>
  import("~/features/capabilities/components/McpDialog").then((m) => ({
    default: m.McpDialog,
  }));
const loadEgressConfirmDialog = () =>
  import("~/features/capabilities/components/EgressConfirmDialog").then((m) => ({
    default: m.EgressConfirmDialog,
  }));
const loadMcpProxyAuditSheet = () =>
  import("~/features/capabilities/components/McpProxyAuditSheet").then((m) => ({
    default: m.McpProxyAuditSheet,
  }));
const loadMcpOAuthDialog = () =>
  import("~/features/capabilities/components/McpOAuthDialog").then((m) => ({
    default: m.McpOAuthDialog,
  }));
const loadPluginDialog = () =>
  import("~/features/capabilities/components/PluginDialog").then((m) => ({
    default: m.PluginDialog,
  }));
const loadPluginReviewDialog = () =>
  import("~/features/capabilities/components/PluginReviewDialog").then((m) => ({
    default: m.PluginReviewDialog,
  }));
const loadInstructionDialog = () =>
  import("~/features/capabilities/components/InstructionDialog").then((m) => ({
    default: m.InstructionDialog,
  }));
const loadSubagentDialog = () =>
  import("~/features/capabilities/components/SubagentDialog").then((m) => ({
    default: m.SubagentDialog,
  }));

type Skill = components["schemas"]["Skill"];
type Mcp = components["schemas"]["McpServer"];
type Plugin = components["schemas"]["AgentPlugin"];
type PluginVersion = components["schemas"]["AgentPluginVersion"];
type Instruction = components["schemas"]["Instruction"];
type Subagent = components["schemas"]["Subagent"];
type CapabilityTableProps = { tenant: string; projectId?: string };
type McpTableProps = CapabilityTableProps & {
  prefill?: CustomMcpPrefill | null;
  onClearPrefill?: () => void;
};
type PluginsTableProps = { tenant: string };
type McpScanFinding = NonNullable<Mcp["scan_report"]>["findings"][number];

const CAPABILITY_MODES: readonly Mode[] = ["default", "optional"];
const SCAN_FINDING_ESTIMATED_HEIGHT = 84;
const SCAN_FINDING_VIEWPORT_HEIGHT = 288;
const SCAN_FINDING_VIRTUAL_THRESHOLD = 40;
const SCAN_FINDING_OVERSCAN = 8;
const EMPTY_FINDING_HEIGHTS: ReadonlyMap<number, number> = new Map();
const EMPTY_FINDING_OFFSETS = new Float64Array(0);

function getCapabilityId<T extends { id: string }>(item: T): string {
  return item.id;
}

function buildFindingOffsets(count: number, heights: ReadonlyMap<number, number>): Float64Array {
  const offsets = new Float64Array(count + 1);
  let total = 0;
  for (let i = 0; i < count; i++) {
    offsets[i] = total;
    total += heights.get(i) ?? SCAN_FINDING_ESTIMATED_HEIGHT;
  }
  offsets[count] = total;
  return offsets;
}

function findOffsetIndex(offsets: Float64Array, targetY: number, count: number): number {
  let lo = 0;
  let hi = count - 1;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (offsets[mid + 1]! <= targetY) {
      lo = mid + 1;
    } else {
      hi = mid;
    }
  }
  return lo;
}

function computeMeasuredFindingWindow(
  offsets: Float64Array,
  count: number,
  scrollTop: number,
  viewportHeight: number,
) {
  if (count <= 0) {
    return {
      firstVisible: 0,
      startIndex: 0,
      endIndex: 0,
      topSpacer: 0,
      bottomSpacer: 0,
    };
  }
  const totalHeight = offsets[count] ?? 0;
  const safeHeight = viewportHeight > 0 ? viewportHeight : SCAN_FINDING_VIEWPORT_HEIGHT;
  const clampedScrollTop = Math.max(0, Math.min(scrollTop, Math.max(0, totalHeight - safeHeight)));
  const firstVisible = findOffsetIndex(offsets, clampedScrollTop, count);
  const lastVisible = findOffsetIndex(offsets, clampedScrollTop + safeHeight, count);
  const startIndex = Math.max(0, firstVisible - SCAN_FINDING_OVERSCAN);
  const endIndex = Math.min(count, lastVisible + 1 + SCAN_FINDING_OVERSCAN);
  const topSpacer = offsets[startIndex] ?? 0;
  const bottomSpacer = Math.max(0, totalHeight - (offsets[endIndex] ?? totalHeight));
  return {
    firstVisible,
    startIndex,
    endIndex,
    topSpacer,
    bottomSpacer,
  };
}

function readElementBlockSize(el: HTMLElement, entry?: ResizeObserverEntry): number {
  if (entry) {
    const box = Array.isArray(entry.borderBoxSize) ? entry.borderBoxSize[0] : entry.borderBoxSize;
    if (box?.blockSize && box.blockSize > 0) return box.blockSize;
    if (entry.contentRect?.height && entry.contentRect.height > 0) return entry.contentRect.height;
  }
  const rect = el.getBoundingClientRect();
  return rect.height > 0 ? rect.height : el.offsetHeight;
}

function McpScanFindingsList({ findings }: { findings: readonly McpScanFinding[] }) {
  const { t } = useTranslation("capabilities");
  const scrollerRef = useRef<HTMLDivElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const [scrollMetrics, setScrollMetrics] = useState({
    scrollTop: 0,
    viewportHeight: SCAN_FINDING_VIEWPORT_HEIGHT,
  });
  const [heightSnapshot, setHeightSnapshot] = useState<{
    source: readonly McpScanFinding[];
    map: ReadonlyMap<number, number>;
  }>(() => ({ source: findings, map: EMPTY_FINDING_HEIGHTS }));
  const heightsMirrorRef = useRef<{
    source: readonly McpScanFinding[];
    map: Map<number, number>;
  }>({ source: findings, map: new Map() });
  const lastMetricsRef = useRef({ scrollTop: 0, viewportHeight: SCAN_FINDING_VIEWPORT_HEIGHT });

  const count = findings.length;
  const enabled = count > SCAN_FINDING_VIRTUAL_THRESHOLD;
  const activeHeights =
    heightSnapshot.source === findings ? heightSnapshot.map : EMPTY_FINDING_HEIGHTS;
  const offsets = enabled ? buildFindingOffsets(count, activeHeights) : EMPTY_FINDING_OFFSETS;
  const range = enabled
    ? computeMeasuredFindingWindow(
        offsets,
        count,
        scrollMetrics.scrollTop,
        scrollMetrics.viewportHeight,
      )
    : {
        firstVisible: 0,
        startIndex: 0,
        endIndex: count,
        topSpacer: 0,
        bottomSpacer: 0,
      };
  const rendered = findings.slice(range.startIndex, range.endIndex);
  const { firstVisible, startIndex, endIndex } = range;

  useLayoutEffect(() => {
    if (heightsMirrorRef.current.source !== findings) {
      heightsMirrorRef.current = { source: findings, map: new Map() };
    }
    const scroller = scrollerRef.current;
    if (!scroller || !enabled) return;
    let rafId: number | null = null;
    let scheduled = false;
    const syncScroll = () => {
      const viewportHeight =
        scroller.clientHeight > 0 ? scroller.clientHeight : SCAN_FINDING_VIEWPORT_HEIGHT;
      const nextScrollTop = scroller.scrollTop;
      const prev = lastMetricsRef.current;
      if (
        Math.abs(prev.scrollTop - nextScrollTop) >= 0.5 ||
        Math.abs(prev.viewportHeight - viewportHeight) >= 0.5
      ) {
        const updated = { scrollTop: nextScrollTop, viewportHeight };
        lastMetricsRef.current = updated;
        setScrollMetrics(updated);
      }
    };
    const cancelScheduled = () => {
      if (rafId !== null) {
        cancelAnimationFrame(rafId);
        rafId = null;
      }
      scheduled = false;
    };
    const scheduleSync = () => {
      if (scheduled) return;
      scheduled = true;
      const id = requestAnimationFrame(() => {
        scheduled = false;
        rafId = null;
        syncScroll();
      });
      if (scheduled) {
        rafId = id;
      }
    };
    const onResize = () => {
      cancelScheduled();
      syncScroll();
    };
    scheduleSync();
    scroller.addEventListener("scroll", scheduleSync, { passive: true });
    const observer = typeof ResizeObserver === "function" ? new ResizeObserver(onResize) : null;
    observer?.observe(scroller);
    return () => {
      scroller.removeEventListener("scroll", scheduleSync);
      observer?.disconnect();
      cancelScheduled();
    };
  }, [enabled, findings]);

  useLayoutEffect(() => {
    if (!enabled) return;
    const listEl = listRef.current;
    if (!listEl) return;
    if (heightsMirrorRef.current.source !== findings) {
      heightsMirrorRef.current = { source: findings, map: new Map() };
    }
    const mirror = heightsMirrorRef.current.map;

    const applyMeasurements = (entries?: readonly ResizeObserverEntry[]) => {
      let changed = false;
      let aboveDelta = 0;
      const recordNode = (el: HTMLElement, entry?: ResizeObserverEntry) => {
        const idxAttr = el.getAttribute("data-finding-index");
        if (idxAttr === null) return;
        const idx = Number(idxAttr);
        if (!Number.isInteger(idx) || idx < startIndex || idx >= endIndex) return;
        const measured = readElementBlockSize(el, entry);
        if (measured <= 0) return;
        const prev = mirror.get(idx) ?? SCAN_FINDING_ESTIMATED_HEIGHT;
        if (Math.abs(measured - prev) >= 0.5) {
          mirror.set(idx, measured);
          changed = true;
          if (idx < firstVisible) {
            aboveDelta += measured - prev;
          }
        }
      };

      if (entries && entries.length > 0) {
        for (const entry of entries) {
          if (entry.target instanceof HTMLElement) {
            recordNode(entry.target, entry);
          }
        }
      } else {
        const nodes = listEl.querySelectorAll<HTMLElement>("[data-finding-index]");
        for (const node of nodes) {
          recordNode(node);
        }
      }

      if (!changed) return;
      const scroller = scrollerRef.current;
      if (aboveDelta !== 0 && scroller && scroller.scrollTop > 0) {
        scroller.scrollTop = Math.max(0, scroller.scrollTop + aboveDelta);
      }
      setHeightSnapshot({ source: findings, map: new Map(mirror) });
    };

    const nodes = listEl.querySelectorAll<HTMLElement>("[data-finding-index]");
    if (typeof ResizeObserver === "function") {
      const observer = new ResizeObserver((entries) => {
        applyMeasurements(entries);
      });
      for (const node of nodes) {
        observer.observe(node);
      }
      const rafId = requestAnimationFrame(() => applyMeasurements());
      return () => {
        cancelAnimationFrame(rafId);
        observer.disconnect();
      };
    }

    const rafId = requestAnimationFrame(() => applyMeasurements());
    return () => cancelAnimationFrame(rafId);
  }, [enabled, findings, startIndex, endIndex, firstVisible]);

  return (
    <div
      ref={scrollerRef}
      data-slot="mcp-scan-findings-scroller"
      className="max-h-72 overflow-y-auto"
    >
      <div ref={listRef} style={{ paddingTop: range.topSpacer, paddingBottom: range.bottomSpacer }}>
        {rendered.map((f, localIdx) => {
          const index = range.startIndex + localIdx;
          return (
            <div
              key={`${f.rule_id}-${f.path}-${f.line ?? 0}-${f.message}`}
              data-finding-index={index}
              className={index < count - 1 ? "pb-2" : undefined}
            >
              <div className="flex flex-col gap-1 rounded-md border bg-muted/20 p-2.5">
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge
                    variant={
                      f.severity === "critical" || f.severity === "high" ? "destructive" : "outline"
                    }
                    className="text-xs"
                  >
                    {t(`scan.severity.${f.severity}`)}
                  </Badge>
                  <span className="font-mono font-medium break-all">{f.rule_id}</span>
                  <span className="font-mono text-muted-foreground break-all">{f.path}</span>
                </div>
                <p className="text-muted-foreground break-words">{f.message}</p>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

function agentsColumn<T extends { applicable_agents: string[] }>(
  t: (k: never, opts?: { defaultValue: string }) => string,
): ColumnDef<T> {
  const tr = (k: string, defaultValue?: string) =>
    defaultValue !== undefined ? t(k as never, { defaultValue }) : t(k as never);
  return {
    id: "agents",
    header: tr("capabilities:fields.agents"),
    meta: { label: tr("capabilities:fields.agents") },
    cell: ({ row }) =>
      row.original.applicable_agents.length === 0 ? (
        <span className="text-muted-foreground">{tr("capabilities:allAgents")}</span>
      ) : (
        <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted-foreground">
          {row.original.applicable_agents.map((a) => (
            <span key={a} className="inline-flex items-center gap-1 text-foreground">
              <VendorLogo vendor={a} className="text-muted-foreground" />
              <span>{tr(`capabilities:agents.${a}`, a)}</span>
            </span>
          ))}
        </div>
      ),
  };
}

function nameCell(name: string, description: string) {
  return (
    <div className="flex flex-col">
      <span className="font-mono font-medium">{name}</span>
      {description ? <span className="text-muted-foreground">{description}</span> : null}
    </div>
  );
}

function CapabilitySearchInput({
  value,
  onChange,
  onClear,
}: {
  value: string;
  onChange: (next: string) => void;
  onClear: () => void;
}) {
  const { t } = useTranslation("capabilities");
  return (
    <SearchInput
      value={value}
      onChange={onChange}
      onClear={onClear}
      placeholder={t("searchPlaceholder")}
    />
  );
}

function matchesNeedle(needle: string, fields: readonly (string | undefined | null)[]): boolean {
  if (!needle) return true;
  return fields.filter(Boolean).join(" ").toLowerCase().includes(needle);
}

export function SkillsTable({ tenant, projectId }: CapabilityTableProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const admin = useCan("capabilities.view");
  const canManageProject = useCan("project.manage", { projectId });
  const canManage = projectId ? admin || canManageProject : admin;
  const query = useQuery(skillsQuery(tenant, projectId));
  const [editing, setEditing] = useState<Skill | "new" | null>(null);
  const [uploading, setUploading] = useState<Skill | null>(null);
  const [history, setHistory] = useState<Skill | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const needle = deferredSearch.trim().toLowerCase();
  const scopedRows = query.data?.items.filter((s) =>
    projectId ? s.scope === "project" && s.project_id === projectId : s.scope === "tenant",
  );
  const rows = scopedRows?.filter((s) => matchesNeedle(needle, [s.name, s.description]));
  const { selectMode, isPendingFor } = useCapabilityModeMutation(tenant, "skill", projectId);
  const { controller: actionsController, confirmDialog } = useCapabilityTableActions({
    tenant,
    kind: "skill",
    projectId,
    items: scopedRows,
    canBlock: admin,
    canManage,
  });
  const columns: ColumnDef<Skill>[] = [
    {
      id: "name",
      header: t("capabilities:fields.name"),
      cell: ({ row }) => nameCell(row.original.name, row.original.description),
    },
    agentsColumn<Skill>(t),
    {
      id: "version",
      header: t("capabilities:fields.version"),
      cell: ({ row }) =>
        row.original.current_version > 0 ? (
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="tabular-nums">v{row.original.current_version}</span>
            {row.original.scan_status === "high" || row.original.scan_status === "warn" ? (
              <Badge
                variant={row.original.scan_status === "high" ? "destructive" : "outline"}
                className="cursor-pointer text-xs hover:opacity-80 focus-visible:ring-2 focus-visible:ring-ring"
                render={<button type="button" onClick={() => setHistory(row.original)} />}
              >
                {t(`capabilities:scan.status.${row.original.scan_status}`)}
                {(row.original.scan_findings_count ?? 0) > 0
                  ? ` (${row.original.scan_findings_count})`
                  : ""}
              </Badge>
            ) : null}
          </div>
        ) : (
          <Badge variant="outline">{t("capabilities:noVersion")}</Badge>
        ),
    },
    {
      id: "mode",
      header: t("capabilities:fields.mode"),
      cell: ({ row }) => (
        <ModeSelect
          tenant={tenant}
          kind="skill"
          id={row.original.id}
          name={row.original.name}
          value={row.original.mode as Mode}
          options={CAPABILITY_MODES}
          projectId={projectId}
          onSelectMode={selectMode}
          pending={isPendingFor(row.original.id)}
        />
      ),
    },
    {
      id: "status",
      header: t("capabilities:fields.status"),
      cell: ({ row }) => <StatusBadge kind="capability" status={row.original.status} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => (
        <CapabilityMenu
          tenant={tenant}
          kind="skill"
          item={row.original}
          canBlock={admin}
          controller={actionsController}
          actions={[
            {
              key: "upload",
              label: t("capabilities:uploadVersion"),
              onSelect: () => setUploading(row.original),
            },
            {
              key: "versions",
              label: t("capabilities:versions.open"),
              onSelect: () => setHistory(row.original),
            },
            {
              key: "edit",
              label: t("common:actions.edit"),
              onSelect: () => setEditing(row.original),
            },
          ]}
        />
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={getCapabilityId}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <CapabilitySearchInput
              value={searchText}
              onChange={setSearchText}
              onClear={() => setSearchText("")}
            />
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("capabilities:skill.create")}
            </Button>
          </div>
        }
        empty={
          needle
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => setSearchText("")}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: BlocksIcon,
                title: t("capabilities:skill.empty"),
                description: t("capabilities:skill.emptyDescription"),
              }
        }
      />
      {editing ? (
        <LazyDialogBoundary
          load={loadSkillDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            projectId,
            initial: editing === "new" ? null : editing,
            onClose: () => setEditing(null),
            onCreated: (s) => {
              if (s.current_version === 0) setUploading(s);
            },
          }}
        />
      ) : null}
      {uploading ? (
        <LazyDialogBoundary
          load={loadVersionDialog}
          onClose={() => setUploading(null)}
          componentProps={{
            tenant,
            projectId,
            kind: "skill",
            id: uploading.id,
            name: uploading.name,
            invalidate: [capKeys.kind(tenant, "skill")],
            onClose: () => setUploading(null),
          }}
        />
      ) : null}
      {history ? (
        <LazyDialogBoundary
          load={loadVersionsSheet}
          onClose={() => setHistory(null)}
          componentProps={{
            tenant,
            kind: "skill",
            id: history.id,
            name: history.name,
            current: history.current_version,
            onClose: () => setHistory(null),
            onUpload: () => {
              const target = history;
              setHistory(null);
              setUploading(target);
            },
          }}
        />
      ) : null}
      {confirmDialog}
    </>
  );
}

export function McpTable({ tenant, projectId, prefill, onClearPrefill }: McpTableProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const admin = useCan("capabilities.view");
  const canAudit = useCan("audit.view");
  const canManageProject = useCan("project.manage", { projectId });
  const canManage = projectId ? admin || canManageProject : admin;
  const query = useQuery(mcpQuery(tenant, projectId));
  const [editing, setEditing] = useState<Mcp | "new" | null>(null);
  const [egress, setEgress] = useState<Mcp | null>(null);
  const [auditMcp, setAuditMcp] = useState<Mcp | null>(null);
  const [oauthMcp, setOauthMcp] = useState<Mcp | null>(null);
  const [scanMcp, setScanMcp] = useState<Mcp | null>(null);
  const [testingIds, setTestingIds] = useState<ReadonlySet<string>>(() => new Set());
  const { mutate: runTestConnection } = useMutation({
    mutationFn: (m: Mcp) =>
      api.mcpServers.test({ headers: { "X-OpenGent-Tenant": tenant }, path: { mcp_server: m.id } }),
    onMutate: (m) =>
      setTestingIds((prev) => {
        const next = new Set(prev);
        next.add(m.id);
        return next;
      }),
    onSuccess: (res, m) => {
      if (res.ok) {
        const isDirect = m.delivery_mode !== "gateway";
        const toolCount = res.tools?.length ?? 0;
        toast.add({
          type: "success",
          title:
            toolCount > 0
              ? t("capabilities:mcp.testOkWithTools", {
                  name: m.name,
                  ms: res.latency_ms,
                  count: toolCount,
                })
              : t("capabilities:mcp.testOk", { name: m.name, ms: res.latency_ms }),
          description: isDirect ? t("capabilities:mcp.testOkDirectNote") : undefined,
        });
        return;
      }
      const reason = res.error_class
        ? t(`capabilities:mcp.errorClasses.${res.error_class}`, {
            defaultValue: res.error_class,
          })
        : t("capabilities:mcp.errorClasses.internal");
      toast.add({
        type: "error",
        title: t("capabilities:mcp.testFailed", {
          name: m.name,
          reason: res.status_code ? `${reason} (HTTP ${res.status_code})` : reason,
        }),
      });
    },
    onError: (err) => {
      const id = errorRequestId(err);
      toast.add({
        type: "error",
        title: errorMessage(err),
        description: id ? t("common:errors.requestId", { id }) : undefined,
      });
    },
    onSettled: (_data, _err, m) =>
      setTestingIds((prev) => {
        if (!prev.has(m.id)) return prev;
        const next = new Set(prev);
        next.delete(m.id);
        return next;
      }),
  });
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const needle = deferredSearch.trim().toLowerCase();
  const scopedRows = query.data?.items.filter((s) =>
    projectId ? s.scope === "project" && s.project_id === projectId : s.scope === "tenant",
  );
  const rows = scopedRows?.filter((s) =>
    matchesNeedle(needle, [s.name, s.description, s.remote?.url, s.stdio?.command]),
  );
  const { selectMode, isPendingFor } = useCapabilityModeMutation(tenant, "mcp", projectId);
  const { controller: actionsController, confirmDialog } = useCapabilityTableActions({
    tenant,
    kind: "mcp",
    projectId,
    items: scopedRows,
    canBlock: admin,
    canManage,
  });
  const columns: ColumnDef<Mcp>[] = [
    {
      id: "name",
      header: t("capabilities:fields.name"),
      cell: ({ row }) => nameCell(row.original.name, row.original.description),
    },
    {
      id: "target",
      header: t("capabilities:mcp.kind"),
      cell: ({ row }) => {
        const isGateway =
          row.original.kind === "remote" && row.original.delivery_mode === "gateway";
        return (
          <div className="flex flex-col gap-0.5">
            <div className="flex flex-wrap items-center gap-1.5">
              <span>{t(`capabilities:mcp.kinds.${row.original.kind}`)}</span>
              {row.original.kind === "remote" ? (
                <Badge variant={isGateway ? "secondary" : "outline"}>
                  {isGateway ? <ShieldCheckIcon className="mr-1 size-3" /> : null}
                  {t(
                    isGateway
                      ? "capabilities:mcp.deliveryBadges.gateway"
                      : "capabilities:mcp.deliveryBadges.direct",
                  )}
                </Badge>
              ) : (
                <>
                  <Badge variant="outline">{t("capabilities:mcp.deliveryBadges.stdio")}</Badge>
                  {row.original.scan_status && row.original.scan_status !== "pending" ? (
                    <button
                      type="button"
                      className="cursor-pointer"
                      onClick={() => setScanMcp(row.original)}
                    >
                      <Badge
                        variant={
                          row.original.scan_status === "high"
                            ? "destructive"
                            : row.original.scan_status === "warn"
                              ? "outline"
                              : "secondary"
                        }
                        className="text-xs"
                      >
                        {t(`capabilities:scan.status.${row.original.scan_status}`)}
                        {(row.original.scan_report?.findings.length ?? 0) > 0
                          ? ` (${row.original.scan_report?.findings.length})`
                          : ""}
                      </Badge>
                    </button>
                  ) : null}
                </>
              )}
              {row.original.remote?.builtin_web_search ? (
                <Badge variant="outline" className="gap-1">
                  <GlobeIcon className="size-3" />
                  {t("capabilities:mcp.webSearch.badge", {
                    provider: t(
                      `capabilities:mcp.webSearch.providers.${row.original.remote.builtin_web_search.provider}`,
                    ),
                  })}
                </Badge>
              ) : null}
              {row.original.remote?.oauth ? (
                <Badge variant="outline" className="gap-1">
                  <KeyRoundIcon className="size-3" />
                  {t("capabilities:mcp.oauth.badge")}
                </Badge>
              ) : null}
              {row.original.disabled_tools?.length ? (
                <Badge variant="outline">
                  {t("capabilities:mcp.disabledToolsBadge", {
                    count: row.original.disabled_tools.length,
                  })}
                </Badge>
              ) : null}
            </div>
            <span className="max-w-64 truncate font-mono text-muted-foreground">
              {row.original.kind === "remote"
                ? row.original.remote?.url
                : [row.original.stdio?.command, ...(row.original.stdio?.args ?? [])].join(" ")}
            </span>
            {!isGateway && row.original.uncovered_domains?.length ? (
              <button
                type="button"
                className="flex items-center gap-1 text-warning-foreground hover:underline"
                onClick={() => setEgress(row.original)}
              >
                <TriangleAlertIcon className="size-3.5" />
                {t("capabilities:egress.uncovered", {
                  count: row.original.uncovered_domains.length,
                })}
              </button>
            ) : null}
          </div>
        );
      },
    },
    agentsColumn<Mcp>(t),
    {
      id: "mode",
      header: t("capabilities:fields.mode"),
      cell: ({ row }) => (
        <ModeSelect
          tenant={tenant}
          kind="mcp"
          id={row.original.id}
          name={row.original.name}
          value={row.original.mode as Mode}
          options={CAPABILITY_MODES}
          projectId={projectId}
          onSelectMode={selectMode}
          pending={isPendingFor(row.original.id)}
        />
      ),
    },
    {
      id: "status",
      header: t("capabilities:fields.status"),
      cell: ({ row }) => <StatusBadge kind="capability" status={row.original.status} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => {
        const isRemote = row.original.kind === "remote";
        const isGateway = isRemote && row.original.delivery_mode === "gateway";
        const canManageMcp = admin || (row.original.scope === "project" && canManageProject);
        const canSeeAudit = canManageMcp || canAudit;
        return (
          <CapabilityMenu
            tenant={tenant}
            kind="mcp"
            item={row.original}
            canBlock={admin}
            controller={actionsController}
            actions={[
              {
                key: "edit",
                label: t("common:actions.edit"),
                onSelect: () => setEditing(row.original),
              },
              ...(isRemote && canManageMcp
                ? [
                    {
                      key: "test",
                      label: testingIds.has(row.original.id)
                        ? t("capabilities:mcp.testing")
                        : t("capabilities:mcp.test"),
                      disabled: testingIds.has(row.original.id),
                      onSelect: () => runTestConnection(row.original),
                    },
                  ]
                : []),
              ...(isGateway && row.original.remote?.oauth
                ? [
                    {
                      key: "oauth",
                      label: t("capabilities:mcp.oauth.menuAction"),
                      onSelect: () => setOauthMcp(row.original),
                    },
                  ]
                : []),
              ...(isGateway && canSeeAudit
                ? [
                    {
                      key: "audit",
                      label: t("capabilities:proxyAudit.open"),
                      onSelect: () => setAuditMcp(row.original),
                    },
                  ]
                : []),
              ...(isRemote && !isGateway && canManageMcp
                ? [
                    {
                      key: "egress",
                      label: t("capabilities:egress.open"),
                      onSelect: () => setEgress(row.original),
                    },
                  ]
                : []),
            ]}
          />
        );
      },
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={getCapabilityId}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <CapabilitySearchInput
              value={searchText}
              onChange={setSearchText}
              onClear={() => setSearchText("")}
            />
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("capabilities:mcp.create")}
            </Button>
          </div>
        }
        empty={
          needle
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => setSearchText("")}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: ServerCogIcon,
                title: t("capabilities:mcp.empty"),
                description: t("capabilities:mcp.emptyDescription"),
              }
        }
      />
      {editing || prefill ? (
        <LazyDialogBoundary
          key={
            editing && editing !== "new"
              ? editing.id
              : prefill
                ? `prefill:${prefill.name}:${prefill.url}`
                : "new"
          }
          load={loadMcpDialog}
          onClose={() => {
            setEditing(null);
            onClearPrefill?.();
          }}
          componentProps={{
            tenant,
            projectId,
            initial: editing && editing !== "new" ? editing : null,
            prefill: editing && editing !== "new" ? null : prefill,
            onClose: () => {
              setEditing(null);
              onClearPrefill?.();
            },
            onCreated: (m) => {
              if (m.delivery_mode !== "gateway" && m.uncovered_domains?.length) setEgress(m);
            },
          }}
        />
      ) : null}
      {egress ? (
        <LazyDialogBoundary
          load={loadEgressConfirmDialog}
          onClose={() => setEgress(null)}
          componentProps={{
            tenant,
            kind: "mcp",
            id: egress.id,
            name: egress.name,
            onClose: () => setEgress(null),
          }}
        />
      ) : null}
      {auditMcp ? (
        <LazyDialogBoundary
          load={loadMcpProxyAuditSheet}
          onClose={() => setAuditMcp(null)}
          componentProps={{
            tenant,
            mcp: auditMcp,
            onClose: () => setAuditMcp(null),
          }}
        />
      ) : null}
      {oauthMcp ? (
        <LazyDialogBoundary
          load={loadMcpOAuthDialog}
          onClose={() => setOauthMcp(null)}
          componentProps={{
            tenant,
            mcp: oauthMcp,
            onClose: () => setOauthMcp(null),
          }}
        />
      ) : null}
      {scanMcp ? (
        <Dialog open onOpenChange={(open) => !open && setScanMcp(null)}>
          <DialogContent className="sm:max-w-lg">
            <DialogHeader>
              <DialogTitle>
                {t("capabilities:scan.mcpReport.title", { name: scanMcp.name })}
              </DialogTitle>
              <DialogDescription>{t("capabilities:scan.mcpReport.description")}</DialogDescription>
            </DialogHeader>
            <div className="flex flex-col gap-3 text-xs">
              <div className="flex items-center gap-2">
                <Badge
                  variant={
                    scanMcp.scan_status === "high"
                      ? "destructive"
                      : scanMcp.scan_status === "warn"
                        ? "outline"
                        : "secondary"
                  }
                >
                  {t(`capabilities:scan.status.${scanMcp.scan_status ?? "pending"}`)}
                </Badge>
                {scanMcp.scan_report ? (
                  <span className="text-muted-foreground tabular-nums">
                    {t("capabilities:scan.findingsHeading", {
                      count: scanMcp.scan_report.findings.length,
                      score: scanMcp.scan_report.score,
                    })}
                  </span>
                ) : null}
              </div>
              {scanMcp.scan_report && scanMcp.scan_report.findings.length > 0 ? (
                <McpScanFindingsList findings={scanMcp.scan_report.findings} />
              ) : (
                <p className="rounded-md border border-dashed p-4 text-center text-muted-foreground">
                  {t("capabilities:scan.mcpReport.empty")}
                </p>
              )}
            </div>
          </DialogContent>
        </Dialog>
      ) : null}
      {confirmDialog}
    </>
  );
}

export function PluginsTable({ tenant }: PluginsTableProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const admin = useCan("capabilities.view");
  const query = useQuery(pluginsQuery(tenant));
  const [editing, setEditing] = useState<Plugin | "new" | null>(null);
  const [uploading, setUploading] = useState<Plugin | null>(null);
  const [history, setHistory] = useState<Plugin | null>(null);
  const [egress, setEgress] = useState<Plugin | null>(null);
  const [review, setReview] = useState<{ plugin: Plugin; version: PluginVersion } | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const needle = deferredSearch.trim().toLowerCase();
  const scopedRows = query.data?.items;
  const rows = scopedRows?.filter((p) => matchesNeedle(needle, [p.name, p.description, p.agent]));
  const { selectMode, isPendingFor } = useCapabilityModeMutation(tenant, "plugin");
  const { controller: actionsController, confirmDialog } = useCapabilityTableActions({
    tenant,
    kind: "plugin",
    items: scopedRows,
    canBlock: admin,
    canManage: admin,
  });
  const columns: ColumnDef<Plugin>[] = [
    {
      id: "name",
      header: t("capabilities:fields.name"),
      cell: ({ row }) => nameCell(row.original.name, row.original.description),
    },
    {
      id: "agent",
      header: t("capabilities:plugin.agent"),
      cell: ({ row }) => t(`capabilities:agents.${row.original.agent}`),
    },
    {
      id: "version",
      header: t("capabilities:fields.version"),
      cell: ({ row }) =>
        row.original.current_version > 0 ? (
          <button
            type="button"
            className="tabular-nums hover:underline"
            onClick={() => setHistory(row.original)}
          >
            v{row.original.current_version}
          </button>
        ) : (
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant="outline">{t("capabilities:plugin.unpublished")}</Badge>
            <button
              type="button"
              className="text-xs font-medium text-primary hover:underline"
              onClick={() => setHistory(row.original)}
            >
              {t("capabilities:versions.review")}
            </button>
          </div>
        ),
    },
    {
      id: "mode",
      header: t("capabilities:fields.mode"),
      cell: ({ row }) => (
        <ModeSelect
          tenant={tenant}
          kind="plugin"
          id={row.original.id}
          name={row.original.name}
          value={row.original.mode as Mode}
          options={CAPABILITY_MODES}
          onSelectMode={selectMode}
          pending={isPendingFor(row.original.id)}
        />
      ),
    },
    {
      id: "status",
      header: t("capabilities:fields.status"),
      cell: ({ row }) => <StatusBadge kind="capability" status={row.original.status} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => (
        <CapabilityMenu
          tenant={tenant}
          kind="plugin"
          item={row.original}
          canBlock
          controller={actionsController}
          actions={[
            {
              key: "upload",
              label: t("capabilities:uploadVersion"),
              onSelect: () => setUploading(row.original),
            },
            {
              key: "versions",
              label: t("capabilities:versions.open"),
              onSelect: () => setHistory(row.original),
            },
            ...(row.original.current_version > 0
              ? [
                  {
                    key: "egress",
                    label: t("capabilities:egress.open"),
                    onSelect: () => setEgress(row.original),
                  },
                ]
              : []),
            {
              key: "edit",
              label: t("common:actions.edit"),
              onSelect: () => setEditing(row.original),
            },
          ]}
        />
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={getCapabilityId}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <CapabilitySearchInput
              value={searchText}
              onChange={setSearchText}
              onClear={() => setSearchText("")}
            />
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("capabilities:plugin.create")}
            </Button>
          </div>
        }
        empty={
          needle
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => setSearchText("")}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: PlugIcon,
                title: t("capabilities:plugin.empty"),
                description: t("capabilities:plugin.emptyDescription"),
              }
        }
      />
      {editing ? (
        <LazyDialogBoundary
          load={loadPluginDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            initial: editing === "new" ? null : editing,
            onClose: () => setEditing(null),
            onCreated: (p) => setUploading(p),
          }}
        />
      ) : null}
      {uploading ? (
        <LazyDialogBoundary
          load={loadVersionDialog}
          onClose={() => setUploading(null)}
          componentProps={{
            tenant,
            kind: "plugin",
            id: uploading.id,
            name: uploading.name,
            invalidate: [capKeys.kind(tenant, "plugin")],
            onClose: () => setUploading(null),
            onCreated: (v) => setReview({ plugin: uploading, version: v as PluginVersion }),
          }}
        />
      ) : null}
      {history ? (
        <LazyDialogBoundary
          load={loadVersionsSheet}
          onClose={() => setHistory(null)}
          componentProps={{
            tenant,
            kind: "plugin",
            id: history.id,
            name: history.name,
            current: history.current_version,
            onClose: () => setHistory(null),
            onReview: (v) => {
              setHistory(null);
              setReview({ plugin: history, version: v });
            },
            onUpload: () => {
              const target = history;
              setHistory(null);
              setUploading(target);
            },
          }}
        />
      ) : null}
      {egress ? (
        <LazyDialogBoundary
          load={loadEgressConfirmDialog}
          onClose={() => setEgress(null)}
          componentProps={{
            tenant,
            kind: "plugin",
            id: egress.id,
            name: egress.name,
            onClose: () => setEgress(null),
          }}
        />
      ) : null}
      {review ? (
        <LazyDialogBoundary
          load={loadPluginReviewDialog}
          onClose={() => setReview(null)}
          componentProps={{
            tenant,
            plugin: review.plugin,
            version: review.version,
            onClose: () => setReview(null),
          }}
        />
      ) : null}
      {confirmDialog}
    </>
  );
}

export function InstructionsTable({ tenant, projectId }: CapabilityTableProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const admin = useCan("capabilities.view");
  const canManageProject = useCan("project.manage", { projectId });
  const canManage = projectId ? admin || canManageProject : admin;
  const query = useQuery(instructionsQuery(tenant, projectId));
  const [editing, setEditing] = useState<Instruction | "new" | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const needle = deferredSearch.trim().toLowerCase();
  const scopedRows = query.data?.items.filter((i) =>
    projectId ? i.scope === "project" && i.project_id === projectId : i.scope === "tenant",
  );
  const rows = scopedRows?.filter((i) => matchesNeedle(needle, [i.name, i.description]));
  const { selectMode, isPendingFor } = useCapabilityModeMutation(tenant, "instruction", projectId);
  const { controller: actionsController, confirmDialog } = useCapabilityTableActions({
    tenant,
    kind: "instruction",
    projectId,
    items: scopedRows,
    canBlock: false,
    canManage,
  });
  const columns: ColumnDef<Instruction>[] = [
    {
      id: "name",
      header: t("capabilities:fields.name"),
      cell: ({ row }) => nameCell(row.original.name, row.original.description),
    },
    agentsColumn<Instruction>(t),
    {
      id: "version",
      header: t("capabilities:fields.version"),
      cell: ({ row }) => <span className="tabular-nums">v{row.original.version}</span>,
    },
    {
      id: "mode",
      header: t("capabilities:fields.mode"),
      cell: ({ row }) => (
        <ModeSelect
          tenant={tenant}
          kind="instruction"
          id={row.original.id}
          name={row.original.name}
          value={row.original.mode as Mode}
          options={CAPABILITY_MODES}
          projectId={projectId}
          onSelectMode={selectMode}
          pending={isPendingFor(row.original.id)}
        />
      ),
    },
    {
      id: "status",
      header: t("capabilities:fields.status"),
      cell: ({ row }) => <StatusBadge kind="capability" status={row.original.status} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => (
        <CapabilityMenu
          tenant={tenant}
          kind="instruction"
          item={row.original}
          canBlock={false}
          controller={actionsController}
          actions={[
            {
              key: "edit",
              label: t("common:actions.edit"),
              onSelect: () => setEditing(row.original),
            },
          ]}
        />
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={getCapabilityId}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <CapabilitySearchInput
              value={searchText}
              onChange={setSearchText}
              onClear={() => setSearchText("")}
            />
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("capabilities:instruction.create")}
            </Button>
          </div>
        }
        empty={
          needle
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => setSearchText("")}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: FileTextIcon,
                title: t("capabilities:instruction.empty"),
                description: t("capabilities:instruction.emptyDescription"),
              }
        }
      />
      {editing ? (
        <LazyDialogBoundary
          load={loadInstructionDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            projectId,
            initial: editing === "new" ? null : editing,
            onClose: () => setEditing(null),
          }}
        />
      ) : null}
      {confirmDialog}
    </>
  );
}

export function SubagentsTable({ tenant, projectId }: CapabilityTableProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const admin = useCan("capabilities.view");
  const canManageProject = useCan("project.manage", { projectId });
  const canManage = projectId ? admin || canManageProject : admin;
  const query = useQuery(subagentsQuery(tenant, projectId));
  const [editing, setEditing] = useState<Subagent | "new" | null>(null);
  const [searchText, setSearchText] = useState("");
  const deferredSearch = useDeferredValue(searchText);
  const needle = deferredSearch.trim().toLowerCase();
  const scopedRows = query.data?.items.filter((s) =>
    projectId ? s.scope === "project" && s.project_id === projectId : s.scope === "tenant",
  );
  const rows = scopedRows?.filter((s) => matchesNeedle(needle, [s.name, s.description]));
  const { selectMode, isPendingFor } = useCapabilityModeMutation(tenant, "subagent", projectId);
  const { controller: actionsController, confirmDialog } = useCapabilityTableActions({
    tenant,
    kind: "subagent",
    projectId,
    items: scopedRows,
    canBlock: false,
    canManage,
  });
  const columns: ColumnDef<Subagent>[] = [
    {
      id: "name",
      header: t("capabilities:fields.name"),
      cell: ({ row }) => (
        <div className="flex flex-col">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="font-mono font-medium">{row.original.name}</span>
            {row.original.model ? (
              <Badge variant="outline" className="font-mono text-xs">
                {row.original.model}
              </Badge>
            ) : null}
            {row.original.effort ? (
              <Badge variant="secondary" className="text-xs">
                {t(`capabilities:subagent.efforts.${row.original.effort}`)}
              </Badge>
            ) : null}
          </div>
          {row.original.description ? (
            <span className="text-muted-foreground">{row.original.description}</span>
          ) : null}
        </div>
      ),
    },
    agentsColumn<Subagent>(t),
    {
      id: "version",
      header: t("capabilities:fields.version"),
      cell: ({ row }) => <span className="tabular-nums">v{row.original.version}</span>,
    },
    {
      id: "mode",
      header: t("capabilities:fields.mode"),
      cell: ({ row }) => (
        <ModeSelect
          tenant={tenant}
          kind="subagent"
          id={row.original.id}
          name={row.original.name}
          value={row.original.mode as Mode}
          options={CAPABILITY_MODES}
          projectId={projectId}
          onSelectMode={selectMode}
          pending={isPendingFor(row.original.id)}
        />
      ),
    },
    {
      id: "status",
      header: t("capabilities:fields.status"),
      cell: ({ row }) => <StatusBadge kind="capability" status={row.original.status} />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      meta: { className: "w-10" },
      cell: ({ row }) => (
        <CapabilityMenu
          tenant={tenant}
          kind="subagent"
          item={row.original}
          canBlock={false}
          controller={actionsController}
          actions={[
            {
              key: "edit",
              label: t("common:actions.edit"),
              onSelect: () => setEditing(row.original),
            },
          ]}
        />
      ),
    },
  ];
  return (
    <>
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={getCapabilityId}
        toolbar={
          <div className="flex flex-wrap items-center gap-2">
            <CapabilitySearchInput
              value={searchText}
              onChange={setSearchText}
              onClear={() => setSearchText("")}
            />
            <Button size="sm" onClick={() => setEditing("new")}>
              <PlusIcon data-icon="inline-start" />
              {t("capabilities:subagent.create")}
            </Button>
          </div>
        }
        empty={
          needle
            ? {
                icon: SearchIcon,
                title: t("common:table.noMatch"),
                description: t("common:table.noMatchDescription"),
                action: (
                  <Button variant="outline" size="sm" onClick={() => setSearchText("")}>
                    {t("common:actions.resetFilters")}
                  </Button>
                ),
              }
            : {
                icon: BotIcon,
                title: t("capabilities:subagent.empty"),
                description: t("capabilities:subagent.emptyDescription"),
              }
        }
      />
      {editing ? (
        <LazyDialogBoundary
          load={loadSubagentDialog}
          onClose={() => setEditing(null)}
          componentProps={{
            tenant,
            projectId,
            initial: editing === "new" ? null : editing,
            onClose: () => setEditing(null),
          }}
        />
      ) : null}
      {confirmDialog}
    </>
  );
}
