import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BlocksIcon, PlusIcon, SearchIcon } from "~/components/icons";
import { useDeferredValue, useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { capKeys, skillsQuery } from "~/features/capabilities/api";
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

type Skill = components["schemas"]["Skill"];

const scopeSkills = createScopedCapabilityList<Skill>();
const filterSkills = createCapabilitySearchFilter<Skill>((s) => `${s.name} ${s.description}`);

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
  const scopedRows = scopeSkills(query.data?.items, projectId);
  const rows = filterSkills(scopedRows, needle);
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
