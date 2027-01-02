import type { components } from "@opengent/sdk";
import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import {
  GlobeIcon,
  KeyRoundIcon,
  PlusIcon,
  SearchIcon,
  ServerCogIcon,
  ShieldCheckIcon,
  TriangleAlertIcon,
} from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage, errorRequestId } from "~/api/errors";
import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { StatusBadge } from "~/components/StatusBadge";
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
import { mcpQuery } from "~/features/capabilities/api";
import type { CustomMcpPrefill } from "~/features/capabilities/components/CapabilityDiscoverSection";
import {
  CapabilityMenu,
  useCapabilityTableActions,
} from "~/features/capabilities/components/CapabilityMenu";
import {
  agentsColumn,
  CAPABILITY_MODES,
  CapabilitySearchInput,
  type CapabilityTableProps,
  createCapabilitySearchFilter,
  createScopedCapabilityList,
  getCapabilityId,
  nameCell,
} from "~/features/capabilities/components/capabilityTableShared";
import {
  type Mode,
  ModeSelect,
  useCapabilityModeMutation,
} from "~/features/capabilities/components/ModeSelect";
import { useMeasuredVirtualWindow } from "~/hooks/useMeasuredVirtualWindow";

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

type Mcp = components["schemas"]["McpServer"];
type McpScanFinding = NonNullable<Mcp["scan_report"]>["findings"][number];

export type McpTableProps = CapabilityTableProps & {
  prefill?: CustomMcpPrefill | null;
  onClearPrefill?: () => void;
};

const SCAN_FINDING_ESTIMATED_HEIGHT = 84;
const SCAN_FINDING_VIEWPORT_HEIGHT = 288;
const SCAN_FINDING_VIRTUAL_THRESHOLD = 40;
const SCAN_FINDING_OVERSCAN = 8;

const scopeMcps = createScopedCapabilityList<Mcp>();
const filterMcps = createCapabilitySearchFilter<Mcp>(
  (m) => `${m.name} ${m.description} ${m.remote?.url ?? ""} ${m.stdio?.command ?? ""}`,
);

function McpScanFindingsList({ findings }: { findings: readonly McpScanFinding[] }) {
  const { t } = useTranslation("capabilities");
  const count = findings.length;
  const { scrollerRef, measureRow, isVirtualized, virtualWindow } =
    useMeasuredVirtualWindow<HTMLDivElement>({
      totalCount: count,
      estimatedRowHeight: SCAN_FINDING_ESTIMATED_HEIGHT,
      defaultViewportHeight: SCAN_FINDING_VIEWPORT_HEIGHT,
      threshold: SCAN_FINDING_VIRTUAL_THRESHOLD,
      overscan: SCAN_FINDING_OVERSCAN,
      resetKey: findings,
      hasHeader: false,
    });
  const startIndex = virtualWindow?.startIndex ?? 0;
  const endIndex = virtualWindow?.endIndex ?? count;
  const rendered = virtualWindow ? findings.slice(startIndex, endIndex) : findings;

  return (
    <div
      ref={scrollerRef}
      data-slot="mcp-scan-findings-scroller"
      className="max-h-72 overflow-y-auto"
    >
      <div
        style={{
          paddingTop: virtualWindow?.topSpacer ?? 0,
          paddingBottom: virtualWindow?.bottomSpacer ?? 0,
        }}
      >
        {rendered.map((f, localIdx) => {
          const index = startIndex + localIdx;
          return (
            <div
              key={`${f.rule_id}-${f.path}-${f.line ?? 0}-${f.message}`}
              ref={isVirtualized ? measureRow : undefined}
              data-finding-index={index}
              data-virtual-index={isVirtualized ? index : undefined}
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
  const scopedRows = scopeMcps(query.data?.items, projectId);
  const rows = filterMcps(scopedRows, needle);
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
