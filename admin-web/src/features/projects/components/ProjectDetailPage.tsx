import { useQuery } from "@tanstack/react-query";
import { useBlocker, useNavigate } from "@tanstack/react-router";
import { useEffect, useReducer, useState } from "react";
import { useTranslation } from "react-i18next";

import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { toast } from "~/components/ui/toast";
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
  oauth?: "ok" | "error";
  instanceFilters: InstanceFilters;
};

type DirtyAction = { source: string; dirty: boolean } | { reset: true };

function dirtyReducer(state: readonly string[], action: DirtyAction): readonly string[] {
  if ("reset" in action) return state.length === 0 ? state : [];
  const exists = state.includes(action.source);
  if (action.dirty === exists) return state;
  return action.dirty ? [...state, action.source] : state.filter((x) => x !== action.source);
}

export function ProjectDetailPage({
  tenant,
  projectId,
  tab,
  oauth,
  instanceFilters,
}: ProjectDetailPageProps) {
  const { t } = useTranslation(["projects", "nav", "common", "capabilities"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/projects/$projectId" });
  const query = useQuery(projectQuery(tenant, projectId));
  useEffect(() => {
    if (!oauth) return;
    toast.add({
      type: oauth === "ok" ? "success" : "error",
      title:
        oauth === "ok"
          ? t("capabilities:mcp.oauth.callbackOk")
          : t("capabilities:mcp.oauth.callbackError"),
    });
    void navigate({ search: (prev) => ({ ...prev, tab, oauth: undefined }), replace: true });
  }, [oauth, navigate, t, tab]);
  const [dirtySources, dispatchDirty] = useReducer(dirtyReducer, []);
  const hasDirty = dirtySources.length > 0;
  const [dirtyCallbacks] = useState(() => ({
    overview: (dirty: boolean) => dispatchDirty({ source: "overview", dirty }),
    modelDefaults: (dirty: boolean) => dispatchDirty({ source: "modelDefaults", dirty }),
    budget: (dirty: boolean) => dispatchDirty({ source: "budget", dirty }),
    modelKeys: (dirty: boolean) => dispatchDirty({ source: "modelKeys", dirty }),
    lifecycle: (dirty: boolean) => dispatchDirty({ source: "lifecycle", dirty }),
    images: (dirty: boolean) => dispatchDirty({ source: "images", dirty }),
  }));

  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) => {
      if (!hasDirty) return false;
      const sameProject =
        current.pathname === next.pathname &&
        (current.search as { tab?: string }).tab === (next.search as { tab?: string }).tab;
      return !sameProject;
    },
    enableBeforeUnload: hasDirty,
    withResolver: true,
  });

  const handleTabChange = (next: ProjectTab) => {
    if (next === tab) return;
    void navigate({ search: { tab: next }, replace: true });
  };

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-col gap-2">
        <BackLink to="/t/$tenantSlug/projects" params={{ tenantSlug: tenant }}>
          {t("nav:items.projects")}
        </BackLink>
        {query.isPending ? (
          <Skeleton className="h-7 w-48" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        ) : (
          <div className="flex flex-wrap items-center gap-3">
            <h1 className="text-xl font-medium tracking-tight">{query.data.name}</h1>
            <StatusBadge kind="project" status={query.data.status} />
            <span className="font-mono text-xs text-muted-foreground">{query.data.slug}</span>
          </div>
        )}
      </div>
      {query.data ? (
        <Tabs key={projectId} value={tab} onValueChange={(v) => handleTabChange(v as ProjectTab)}>
          <TabsList variant="line">
            {PROJECT_TABS.map((x) => (
              <TabsTrigger key={x} value={x}>
                {t(`projects:tabs.${x}`)}
              </TabsTrigger>
            ))}
          </TabsList>
          <TabsContent value="overview" className="pt-4">
            <ProjectOverviewTab
              tenant={tenant}
              project={query.data}
              onDirtyChange={dirtyCallbacks.overview}
              onModelDefaultsDirtyChange={dirtyCallbacks.modelDefaults}
            />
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
                onFiltersChange={(patch) =>
                  void navigate({
                    search: (prev) => ({ ...prev, tab: "compute", ...patch }),
                    replace: true,
                  })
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
            <ProjectLlmBudgetCard
              tenant={tenant}
              project={query.data}
              onDirtyChange={dirtyCallbacks.budget}
            />
            <ProjectModelKeysCard
              key={query.data.model_key_issuers}
              tenant={tenant}
              project={query.data}
              onDirtyChange={dirtyCallbacks.modelKeys}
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
              <ProjectLifecycleTab
                tenant={tenant}
                project={query.data}
                onDirtyChange={dirtyCallbacks.lifecycle}
              />
            </section>
            <section className="flex flex-col gap-3">
              <h2 className="text-sm font-medium text-muted-foreground">
                {t("projects:sections.images")}
              </h2>
              <ProjectImagesTab
                tenant={tenant}
                project={query.data}
                onDirtyChange={dirtyCallbacks.images}
              />
            </section>
          </TabsContent>
        </Tabs>
      ) : null}
      <ConfirmDialog
        open={blocker.status === "blocked"}
        onOpenChange={(open) => {
          if (!open) blocker.reset?.();
        }}
        title={t("common:unsavedChanges.title")}
        description={t("common:unsavedChanges.description")}
        confirmLabel={t("common:unsavedChanges.discard")}
        destructive
        onConfirm={async () => {
          dispatchDirty({ reset: true });
          blocker.proceed?.();
        }}
      />
    </div>
  );
}
