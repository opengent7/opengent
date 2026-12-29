import { useQuery } from "@tanstack/react-query";
import { useBlocker, useNavigate } from "@tanstack/react-router";
import { useEffect, useReducer, useState } from "react";
import { useTranslation } from "react-i18next";

import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { toast } from "~/components/ui/toast";
import type { InstanceFilters } from "~/features/instances/api";
import { projectQuery } from "~/features/projects/api";
import { ProjectOverviewTab } from "~/features/projects/components/ProjectOverviewTab";
import { PROJECT_TABS, type ProjectTab } from "~/features/projects/search";
import { ensureNamespaces, type Namespace } from "~/i18n";

const COMPUTE_TAB_NAMESPACES: readonly Namespace[] = ["instances", "machines", "customImages"];
const QUOTA_TAB_NAMESPACES: readonly Namespace[] = ["config", "gatewaySwitches"];
const CAPABILITIES_TAB_NAMESPACES: readonly Namespace[] = [
  "capabilities",
  "agents",
  "audit",
  "config",
];
const ENVIRONMENT_TAB_NAMESPACES: readonly Namespace[] = ["config", "customImages"];

const loadProjectMembersTab = () =>
  import("~/features/projects/components/ProjectMembersTab").then((m) => ({
    default: m.ProjectMembersTab,
  }));
const loadInstancesTable = () =>
  import("~/features/instances/components/InstancesTable").then((m) => ({
    default: m.InstancesTable,
  }));
const loadProjectMachinesTab = () =>
  import("~/features/projects/components/ProjectMachinesTab").then((m) => ({
    default: m.ProjectMachinesTab,
  }));
const loadProjectQuotaTab = () =>
  import("~/features/projects/components/ProjectQuotaTab").then((m) => ({
    default: m.ProjectQuotaTab,
  }));
const loadProjectLlmBudgetCard = () =>
  import("~/features/projects/components/ProjectLlmBudgetCard").then((m) => ({
    default: m.ProjectLlmBudgetCard,
  }));
const loadProjectModelKeysCard = () =>
  import("~/features/projects/components/ProjectModelKeysCard").then((m) => ({
    default: m.ProjectModelKeysCard,
  }));
const loadProjectCapabilitiesTab = () =>
  import("~/features/projects/components/ProjectCapabilitiesTab").then((m) => ({
    default: m.ProjectCapabilitiesTab,
  }));
const loadSecretsTable = () =>
  import("~/features/config/components/SecretsTable").then((m) => ({
    default: m.SecretsTable,
  }));
const loadProjectEgressTab = () =>
  import("~/features/projects/components/ProjectEgressTab").then((m) => ({
    default: m.ProjectEgressTab,
  }));
const loadProjectLifecycleTab = () =>
  import("~/features/projects/components/ProjectLifecycleTab").then((m) => ({
    default: m.ProjectLifecycleTab,
  }));
const loadProjectImagesTab = () =>
  import("~/features/projects/components/ProjectImagesTab").then((m) => ({
    default: m.ProjectImagesTab,
  }));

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
  const { t, i18n } = useTranslation(["projects", "nav", "common"]);
  const navigate = useNavigate({ from: "/t/$tenantSlug/projects/$projectId" });
  const query = useQuery(projectQuery(tenant, projectId));
  useEffect(() => {
    if (!oauth) return;
    let cancelled = false;
    void ensureNamespaces(["capabilities"]).then(() => {
      if (cancelled) return;
      toast.add({
        type: oauth === "ok" ? "success" : "error",
        title:
          oauth === "ok"
            ? i18n.t("capabilities:mcp.oauth.callbackOk")
            : i18n.t("capabilities:mcp.oauth.callbackError"),
      });
      void navigate({ search: (prev) => ({ ...prev, tab, oauth: undefined }), replace: true });
    });
    return () => {
      cancelled = true;
    };
  }, [oauth, navigate, i18n, tab]);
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
            {tab === "members" ? (
              <LazyPanelBoundary
                load={loadProjectMembersTab}
                componentProps={{ tenant, project: query.data }}
              />
            ) : null}
          </TabsContent>
          <TabsContent value="compute" className="flex flex-col gap-6 pt-4">
            {tab === "compute" ? (
              <>
                <section className="flex flex-col gap-3">
                  <h2 className="text-sm font-medium text-muted-foreground">
                    {t("projects:sections.instances")}
                  </h2>
                  <LazyPanelBoundary
                    load={loadInstancesTable}
                    namespaces={COMPUTE_TAB_NAMESPACES}
                    componentProps={{
                      tenant,
                      fixedProject: query.data.id,
                      filters: instanceFilters,
                      onFiltersChange: (patch) =>
                        void navigate({
                          search: (prev) => ({ ...prev, tab: "compute", ...patch }),
                          replace: true,
                        }),
                    }}
                  />
                </section>
                <section className="flex flex-col gap-3">
                  <h2 className="text-sm font-medium text-muted-foreground">
                    {t("projects:sections.machines")}
                  </h2>
                  <LazyPanelBoundary
                    load={loadProjectMachinesTab}
                    namespaces={COMPUTE_TAB_NAMESPACES}
                    componentProps={{ tenant, project: query.data }}
                  />
                </section>
              </>
            ) : null}
          </TabsContent>
          <TabsContent value="quota" className="flex flex-col gap-6 pt-4">
            {tab === "quota" ? (
              <>
                <LazyPanelBoundary
                  load={loadProjectQuotaTab}
                  namespaces={QUOTA_TAB_NAMESPACES}
                  componentProps={{ tenant, project: query.data }}
                />
                <LazyPanelBoundary
                  load={loadProjectLlmBudgetCard}
                  namespaces={QUOTA_TAB_NAMESPACES}
                  componentProps={{
                    tenant,
                    project: query.data,
                    onDirtyChange: dirtyCallbacks.budget,
                  }}
                />
                <LazyPanelBoundary
                  key={query.data.model_key_issuers}
                  load={loadProjectModelKeysCard}
                  namespaces={QUOTA_TAB_NAMESPACES}
                  componentProps={{
                    tenant,
                    project: query.data,
                    onDirtyChange: dirtyCallbacks.modelKeys,
                  }}
                />
              </>
            ) : null}
          </TabsContent>
          <TabsContent value="capabilities" className="flex flex-col gap-6 pt-4">
            {tab === "capabilities" ? (
              <>
                <LazyPanelBoundary
                  load={loadProjectCapabilitiesTab}
                  namespaces={CAPABILITIES_TAB_NAMESPACES}
                  componentProps={{ tenant, project: query.data }}
                />
                <section className="flex flex-col gap-3">
                  <h2 className="text-sm font-medium text-muted-foreground">
                    {t("projects:sections.secrets")}
                  </h2>
                  <LazyPanelBoundary
                    load={loadSecretsTable}
                    namespaces={CAPABILITIES_TAB_NAMESPACES}
                    componentProps={{
                      tenant,
                      scope: "project" as const,
                      projectId: query.data.id,
                    }}
                  />
                </section>
              </>
            ) : null}
          </TabsContent>
          <TabsContent value="environment" className="flex flex-col gap-6 pt-4">
            {tab === "environment" ? (
              <>
                <section className="flex flex-col gap-3">
                  <h2 className="text-sm font-medium text-muted-foreground">
                    {t("projects:sections.egress")}
                  </h2>
                  <LazyPanelBoundary
                    load={loadProjectEgressTab}
                    namespaces={ENVIRONMENT_TAB_NAMESPACES}
                    componentProps={{ tenant, project: query.data }}
                  />
                </section>
                <section className="flex flex-col gap-3">
                  <h2 className="text-sm font-medium text-muted-foreground">
                    {t("projects:sections.lifecycle")}
                  </h2>
                  <LazyPanelBoundary
                    load={loadProjectLifecycleTab}
                    namespaces={ENVIRONMENT_TAB_NAMESPACES}
                    componentProps={{
                      tenant,
                      project: query.data,
                      onDirtyChange: dirtyCallbacks.lifecycle,
                    }}
                  />
                </section>
                <section className="flex flex-col gap-3">
                  <h2 className="text-sm font-medium text-muted-foreground">
                    {t("projects:sections.images")}
                  </h2>
                  <LazyPanelBoundary
                    load={loadProjectImagesTab}
                    namespaces={ENVIRONMENT_TAB_NAMESPACES}
                    componentProps={{
                      tenant,
                      project: query.data,
                      onDirtyChange: dirtyCallbacks.images,
                    }}
                  />
                </section>
              </>
            ) : null}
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
