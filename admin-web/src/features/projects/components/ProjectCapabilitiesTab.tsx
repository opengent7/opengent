import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { BlocksIcon } from "~/components/icons";
import { type ComponentProps, useState } from "react";
import { useTranslation } from "react-i18next";

import { AdvancedSection } from "~/components/AdvancedSection";
import { DataTable } from "~/components/DataTable";
import { LazyChunkBoundary, type LazyChunkLoader } from "~/components/LazyChunkBoundary";
import { Badge } from "~/components/ui/badge";
import { Skeleton } from "~/components/ui/skeleton";
import { useCan } from "~/features/access/useCan";
import { assignmentsQuery } from "~/features/capabilities/api";
import type {
  CapabilityDiscoverSection,
  CustomMcpPrefill,
} from "~/features/capabilities/components/CapabilityDiscoverSection";
import {
  InstructionsTable,
  McpTable,
  SkillsTable,
  SubagentsTable,
} from "~/features/capabilities/components/CapabilityTables";
import { type Mode, ModeSelect } from "~/features/capabilities/components/ModeSelect";

const loadCapabilityDiscoverSection: LazyChunkLoader<
  ComponentProps<typeof CapabilityDiscoverSection>
> = () =>
  import("~/features/capabilities/components/CapabilityDiscoverSection").then((m) => ({
    default: m.CapabilityDiscoverSection,
  }));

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
        <h2 className="text-sm font-medium">{t("capabilities:project.shared")}</h2>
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
        <h2 className="text-sm font-medium">{t("capabilities:project.ownSkills")}</h2>
        <SkillsTable tenant={tenant} projectId={project.id} />
        <AdvancedSection
          title={t("capabilities:discover.title.skill")}
          description={t("capabilities:discover.description.skill")}
          testId="project-discover-skills"
        >
          <LazyChunkBoundary
            load={loadCapabilityDiscoverSection}
            componentProps={{
              tenant,
              projectId: project.id,
              kind: "skill",
              compact: true,
              canInstall: canManageProject,
            }}
            fallback={<Skeleton className="h-48 w-full" />}
          />
        </AdvancedSection>
      </section>
      <section className="flex flex-col gap-4">
        <h2 className="text-sm font-medium">{t("capabilities:project.ownMcp")}</h2>
        <McpTable
          tenant={tenant}
          projectId={project.id}
          prefill={customMcp}
          onClearPrefill={() => setCustomMcp(null)}
        />
        <AdvancedSection
          title={t("capabilities:discover.title.mcp")}
          description={t("capabilities:discover.description.mcp")}
          testId="project-discover-mcp"
        >
          <LazyChunkBoundary
            load={loadCapabilityDiscoverSection}
            componentProps={{
              tenant,
              projectId: project.id,
              kind: "mcp",
              compact: true,
              canInstall: canManageProject,
              onAddCustomMcp: setCustomMcp,
            }}
            fallback={<Skeleton className="h-48 w-full" />}
          />
        </AdvancedSection>
      </section>
      <section className="flex flex-col gap-4">
        <h2 className="text-sm font-medium">{t("capabilities:project.ownInstructions")}</h2>
        <InstructionsTable tenant={tenant} projectId={project.id} />
      </section>
      <section className="flex flex-col gap-4">
        <h2 className="text-sm font-medium">{t("capabilities:project.ownSubagents")}</h2>
        <SubagentsTable tenant={tenant} projectId={project.id} />
      </section>
    </div>
  );
}
