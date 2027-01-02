import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BotIcon, PlusIcon, SearchIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { subagentsQuery } from "~/features/capabilities/api";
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
} from "~/features/capabilities/components/capabilityTableShared";
import {
  type Mode,
  ModeSelect,
  useCapabilityModeMutation,
} from "~/features/capabilities/components/ModeSelect";

const loadSubagentDialog = () =>
  import("~/features/capabilities/components/SubagentDialog").then((m) => ({
    default: m.SubagentDialog,
  }));

type Subagent = components["schemas"]["Subagent"];

const scopeSubagents = createScopedCapabilityList<Subagent>();
const filterSubagents = createCapabilitySearchFilter<Subagent>((s) => `${s.name} ${s.description}`);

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
  const scopedRows = scopeSubagents(query.data?.items, projectId);
  const rows = filterSubagents(scopedRows, needle);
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
