import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { SecretsTable } from "~/features/config/components/SecretsTable";
import type { InstanceFilters } from "~/features/instances/api";
import { InstancesTable } from "~/features/instances/components/InstancesTable";
import { projectQuery } from "~/features/projects/api";
import { ProjectCapabilitiesTab } from "~/features/projects/components/ProjectCapabilitiesTab";
import { ProjectEgressTab } from "~/features/projects/components/ProjectEgressTab";
import { ProjectImagesTab } from "~/features/projects/components/ProjectImagesTab";
import { ProjectLifecycleTab } from "~/features/projects/components/ProjectLifecycleTab";
import { ProjectLlmBudgetCard } from "~/features/projects/components/ProjectLlmBudgetCard";
import { ProjectMachinesTab } from "~/features/projects/components/ProjectMachinesTab";
import { ProjectMembersTab } from "~/features/projects/components/ProjectMembersTab";
import { ProjectModelKeysCard } from "~/features/projects/components/ProjectModelKeysCard";
import { ProjectOverviewTab } from "~/features/projects/components/ProjectOverviewTab";
import { ProjectQuotaTab } from "~/features/projects/components/ProjectQuotaTab";
import { PROJECT_TABS, type ProjectTab } from "~/features/projects/search";

type ProjectDetailPageProps = {
  tenant: string;
  projectId: string;
  tab: ProjectTab;
  instanceFilters: InstanceFilters;
};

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
          className="h-7 w-fit px-0 text-muted-foreground hover:text-foreground hover:no-underline"
          nativeButton={false}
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
            <h1 className="text-2xl font-semibold tracking-tight">{query.data.name}</h1>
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
          <TabsList variant="line">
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
          <TabsContent value="compute" className="flex flex-col gap-6 pt-4">
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium text-muted-foreground">
                {t("projects:sections.instances")}
              </h2>
              <InstancesTable
                tenant={tenant}
                fixedProject={query.data.id}
                filters={instanceFilters}
                onFiltersChange={(f) =>
                  void navigate({ search: { tab: "compute", ...f }, replace: true })
                }
              />
            </section>
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium text-muted-foreground">
                {t("projects:sections.machines")}
              </h2>
              <ProjectMachinesTab tenant={tenant} project={query.data} />
            </section>
          </TabsContent>
          <TabsContent value="quota" className="flex flex-col gap-6 pt-4">
            <ProjectQuotaTab tenant={tenant} project={query.data} />
            <ProjectLlmBudgetCard tenant={tenant} project={query.data} />
            <ProjectModelKeysCard
              key={query.data.model_key_issuers}
              tenant={tenant}
              project={query.data}
            />
          </TabsContent>
          <TabsContent value="capabilities" className="flex flex-col gap-6 pt-4">
            <ProjectCapabilitiesTab tenant={tenant} project={query.data} />
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium text-muted-foreground">
                {t("projects:sections.secrets")}
              </h2>
              <SecretsTable tenant={tenant} scope="project" projectId={query.data.id} />
            </section>
          </TabsContent>
          <TabsContent value="environment" className="flex flex-col gap-6 pt-4">
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium text-muted-foreground">
                {t("projects:sections.egress")}
              </h2>
              <ProjectEgressTab tenant={tenant} project={query.data} />
            </section>
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium text-muted-foreground">
                {t("projects:sections.lifecycle")}
              </h2>
              <ProjectLifecycleTab tenant={tenant} project={query.data} />
            </section>
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium text-muted-foreground">
                {t("projects:sections.images")}
              </h2>
              <ProjectImagesTab tenant={tenant} project={query.data} />
            </section>
          </TabsContent>
        </Tabs>
      ) : null}
    </div>
  );
}
