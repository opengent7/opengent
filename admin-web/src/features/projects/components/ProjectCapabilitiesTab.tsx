import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BlocksIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { DataTable } from "~/components/DataTable";
import { Badge } from "~/components/ui/badge";
import { useCan } from "~/features/access/useCan";
import { assignmentsQuery } from "~/features/capabilities/api";
import {
  CapabilityDiscoverSection,
  type CustomMcpPrefill,
} from "~/features/capabilities/components/CapabilityDiscoverSection";
import {
  InstructionsTable,
  McpTable,
  SkillsTable,
  SubagentsTable,
} from "~/features/capabilities/components/CapabilityTables";
import { type Mode, ModeSelect } from "~/features/capabilities/components/ModeSelect";

type Assignment = components["schemas"]["CapabilityAssignment"];
type ProjectCapabilitiesTabProps = {
  tenant: string;
  project: components["schemas"]["Project"];
};

export function ProjectCapabilitiesTab({ tenant, project }: ProjectCapabilitiesTabProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const admin = useCan("capabilities.view");
  const managesProject = useCan("project.manage", { projectId: project.id });
  const canManageProject = admin || managesProject;
  const [customMcp, setCustomMcp] = useState<CustomMcpPrefill | null>(null);
  const query = useQuery(assignmentsQuery(tenant, project.id));
  const rows = query.data?.items.filter((a) => a.scope === "tenant");
  const columns: ColumnDef<Assignment>[] = [
    {
      id: "name",
      header: t("capabilities:fields.name"),
      cell: ({ row }) => <span className="font-mono font-medium">{row.original.name}</span>,
    },
    {
      id: "type",
      header: t("capabilities:fields.type"),
      cell: ({ row }) => (
        <Badge variant="outline">{t(`capabilities:types.${row.original.capability_type}`)}</Badge>
      ),
    },
    {
      id: "tenantMode",
      header: t("capabilities:tenantMode"),
      cell: ({ row }) => (
        <span className="text-muted-foreground">
          {t(`capabilities:modes.${row.original.tenant_mode as Mode}`)}
        </span>
      ),
    },
    {
      id: "projectMode",
      header: t("capabilities:projectMode"),
      cell: ({ row }) => (
        <ModeSelect
          tenant={tenant}
          kind={row.original.capability_type}
          id={row.original.capability_id}
          name={row.original.name}
          value={(row.original.project_mode || "inherit") as Mode}
          options={["inherit", "default", "optional", "disabled"]}
          projectId={project.id}
        />
      ),
    },
    {
      id: "effective",
      header: t("capabilities:effectiveMode"),
      cell: ({ row }) => (
        <Badge variant="secondary">{t(`capabilities:modes.${row.original.mode}`)}</Badge>
      ),
    },
  ];
  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-2">
        <h2 className="text-base font-semibold">{t("capabilities:project.shared")}</h2>
        <DataTable
          columns={columns}
          data={rows}
          isPending={query.isPending}
          error={query.error}
          onRetry={() => void query.refetch()}
          getRowId={(a) => `${a.capability_type}/${a.capability_id}`}
          empty={{ icon: BlocksIcon, title: t("capabilities:project.noShared") }}
        />
      </section>
      <section className="flex flex-col gap-4">
        <h2 className="text-base font-semibold">{t("capabilities:project.ownSkills")}</h2>
        <SkillsTable tenant={tenant} projectId={project.id} />
        <CapabilityDiscoverSection
          tenant={tenant}
          projectId={project.id}
          kind="skill"
          canInstall={canManageProject}
        />
      </section>
      <section className="flex flex-col gap-4">
        <h2 className="text-base font-semibold">{t("capabilities:project.ownMcp")}</h2>
        <McpTable
          tenant={tenant}
          projectId={project.id}
          prefill={customMcp}
          onClearPrefill={() => setCustomMcp(null)}
        />
        <CapabilityDiscoverSection
          tenant={tenant}
          projectId={project.id}
          kind="mcp"
          canInstall={canManageProject}
          onAddCustomMcp={setCustomMcp}
        />
      </section>
      <section className="flex flex-col gap-4">
        <h2 className="text-base font-semibold">{t("capabilities:project.ownInstructions")}</h2>
        <InstructionsTable tenant={tenant} projectId={project.id} />
      </section>
      <section className="flex flex-col gap-4">
        <h2 className="text-base font-semibold">{t("capabilities:project.ownSubagents")}</h2>
        <SubagentsTable tenant={tenant} projectId={project.id} />
      </section>
    </div>
  );
}
