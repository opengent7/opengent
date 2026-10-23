import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import type { InstanceFilters } from "~/features/instances/api";
import { InstancesTable } from "~/features/instances/components/InstancesTable";
import { projectQuery } from "~/features/projects/api";
import { SecretsTable } from "~/features/config/components/SecretsTable";
import { ProjectCapabilitiesTab } from "~/features/projects/components/ProjectCapabilitiesTab";
import { ProjectEgressTab } from "~/features/projects/components/ProjectEgressTab";
import { ProjectImagesTab } from "~/features/projects/components/ProjectImagesTab";
import { ProjectLifecycleTab } from "~/features/projects/components/ProjectLifecycleTab";
import { ProjectMachinesTab } from "~/features/projects/components/ProjectMachinesTab";
import { ProjectQuotaTab } from "~/features/projects/components/ProjectQuotaTab";
import { ProjectMembersTab } from "~/features/projects/components/ProjectMembersTab";
import { ProjectOverviewTab } from "~/features/projects/components/ProjectOverviewTab";

export const PROJECT_TABS = [
  "overview",
  "members",
  "machines",
  "instances",
  "quota",
  "lifecycle",
  "secrets",
  "egress",
  "capabilities",
  "images",
] as const;
export type ProjectTab = (typeof PROJECT_TABS)[number];

type ProjectDetailPageProps = {
  tenant: string;
  projectId: string;
  tab: ProjectTab;
  /** 实例标签页的筛选（与实例页相同的 URL 参数）。 */
  instanceFilters: InstanceFilters;
};

/** 项目详情（需求文档 §10.2.15）：概要与设置、成员、可用机器、实例、配额、生命周期策略、项目级密钥、出站规则与申请、Skill / MCP / 插件、镜像。 */
export function ProjectDetailPage({
  tenant,
  projectId,
  tab,
  instanceFilters,
}: ProjectDetailPageProps) {
  const { t } = useTranslation(["projects", "nav"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/projects/$projectId" });
  const query = useQuery(projectQuery(tenant, projectId));

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <Button
          variant="link"
          className="w-fit px-0 text-muted-foreground"
          render={<Link to="/t/$tenantSlug/projects" params={{ tenantSlug: tenant }} />}
        >
          <ChevronLeftIcon data-icon="inline-start" />
          {t("nav:items.projects")}
        </Button>
        {query.isPending ? (
          <Skeleton className="h-7 w-48" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : (
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl font-semibold tracking-tight">{query.data.name}</h1>
            <StatusBadge kind="project" status={query.data.status} />
            <span className="font-mono text-xs text-muted-foreground">{query.data.slug}</span>
          </div>
        )}
      </div>
      {query.data ? (
        <Tabs
          value={tab}
          onValueChange={(v) => void navigate({ search: { tab: v as ProjectTab }, replace: true })}
        >
          <TabsList>
            {PROJECT_TABS.map((x) => (
              <TabsTrigger key={x} value={x}>
                {t(`projects:tabs.${x}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="overview" className="pt-4">
            <ProjectOverviewTab tenant={tenant} project={query.data} />
          </TabsContent>
          <TabsContent value="members" className="pt-4">
            <ProjectMembersTab tenant={tenant} project={query.data} />
          </TabsContent>
          <TabsContent value="machines" className="pt-4">
            <ProjectMachinesTab tenant={tenant} project={query.data} />
          </TabsContent>
          <TabsContent value="instances" className="pt-4">
            <InstancesTable
              tenant={tenant}
              fixedProject={query.data.id}
              filters={instanceFilters}
              onFiltersChange={(f) =>
                void navigate({ search: { tab: "instances", ...f }, replace: true })
              }
            />
          </TabsContent>
          <TabsContent value="quota" className="pt-4">
            <ProjectQuotaTab tenant={tenant} project={query.data} />
          </TabsContent>
          <TabsContent value="lifecycle" className="pt-4">
            <ProjectLifecycleTab tenant={tenant} project={query.data} />
          </TabsContent>
          <TabsContent value="secrets" className="pt-4">
            <SecretsTable tenant={tenant} scope="project" projectId={query.data.id} />
          </TabsContent>
          <TabsContent value="egress" className="pt-4">
            <ProjectEgressTab tenant={tenant} project={query.data} />
          </TabsContent>
          <TabsContent value="capabilities" className="pt-4">
            <ProjectCapabilitiesTab tenant={tenant} project={query.data} />
          </TabsContent>
          <TabsContent value="images" className="pt-4">
            <ProjectImagesTab tenant={tenant} project={query.data} />
          </TabsContent>
        </Tabs>
      ) : null}
    </div>
  );
}
