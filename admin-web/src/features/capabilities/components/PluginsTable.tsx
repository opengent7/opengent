import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { PlugIcon, PlusIcon, SearchIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { capKeys, pluginsQuery } from "~/features/capabilities/api";
import {
  CapabilityMenu,
  useCapabilityTableActions,
} from "~/features/capabilities/components/CapabilityMenu";
import {
  CAPABILITY_MODES,
  CapabilitySearchInput,
  createCapabilitySearchFilter,
  getCapabilityId,
  nameCell,
} from "~/features/capabilities/components/capabilityTableShared";
import {
  type Mode,
  ModeSelect,
  useCapabilityModeMutation,
} from "~/features/capabilities/components/ModeSelect";

const loadPluginDialog = () =>
  import("~/features/capabilities/components/PluginDialog").then((m) => ({
    default: m.PluginDialog,
  }));
const loadVersionDialog = () =>
  import("~/features/capabilities/components/VersionDialog").then((m) => ({
    default: m.VersionDialog,
  }));
const loadVersionsSheet = () =>
  import("~/features/capabilities/components/VersionsSheet").then((m) => ({
    default: m.VersionsSheet,
  }));
const loadEgressConfirmDialog = () =>
  import("~/features/capabilities/components/EgressConfirmDialog").then((m) => ({
    default: m.EgressConfirmDialog,
  }));
const loadPluginReviewDialog = () =>
  import("~/features/capabilities/components/PluginReviewDialog").then((m) => ({
    default: m.PluginReviewDialog,
  }));

type Plugin = components["schemas"]["AgentPlugin"];
type PluginVersion = components["schemas"]["AgentPluginVersion"];

export type PluginsTableProps = { tenant: string };

const filterPlugins = createCapabilitySearchFilter<Plugin>(
  (p) => `${p.name} ${p.description} ${p.agent}`,
);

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
  const rows = filterPlugins(scopedRows, needle);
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
