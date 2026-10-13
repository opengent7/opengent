import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { projectQuery } from "~/features/projects/api";
import { ProjectMembersTab } from "~/features/projects/components/ProjectMembersTab";
import { ProjectOverviewTab } from "~/features/projects/components/ProjectOverviewTab";

export const PROJECT_TABS = ["overview", "members"] as const;
export type ProjectTab = (typeof PROJECT_TABS)[number];

type ProjectDetailPageProps = { tenant: string; projectId: string; tab: ProjectTab };

/** 项目详情（需求文档 §10.2.15）：概要与设置、成员；其余标签页（机器、实例、配额、策略、密钥、出站、Skill 与 MCP）随对应页面加入。 */
export function ProjectDetailPage({ tenant, projectId, tab }: ProjectDetailPageProps) {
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
        </Tabs>
      ) : null}
    </div>
  );
}
