import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { FileTextIcon, PlusIcon, SearchIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { instructionsQuery } from "~/features/capabilities/api";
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

const loadInstructionDialog = () =>
  import("~/features/capabilities/components/InstructionDialog").then((m) => ({
    default: m.InstructionDialog,
  }));

type Instruction = components["schemas"]["Instruction"];

const scopeInstructions = createScopedCapabilityList<Instruction>();
const filterInstructions = createCapabilitySearchFilter<Instruction>(
  (i) => `${i.name} ${i.description}`,
);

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
  const scopedRows = scopeInstructions(query.data?.items, projectId);
  const rows = filterInstructions(scopedRows, needle);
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
