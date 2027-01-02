import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { PencilIcon, RouteIcon } from "~/components/icons";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDeferredDialog, LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  modelGatewayKeys,
  type RouteGroup,
  routeGroupQuery,
  routeRevisionQuery,
  sameMembers,
} from "~/features/model-gateway/api";
import { AffectedPoliciesAlert } from "~/features/model-gateway/components/AffectedPoliciesAlert";
import { ModelGatewayGate } from "~/features/model-gateway/components/ModelGatewayGate";
import { RouteMemberTable } from "~/features/model-gateway/components/RouteMemberTable";
import { modelKeyKeys } from "~/features/model-keys/api";
import { gatewayErrorMessage, isVersionConflict } from "~/features/model-gateway/errors";
import { isSinkableStrategy } from "~/features/model-gateway/modelFamilies";
import { ROUTE_GROUP_TABS, type RouteGroupTab } from "~/features/model-gateway/search";
import { useApiMutation } from "~/hooks/useApiMutation";

const loadRouteGroupEditorSheet = () =>
  import("~/features/model-gateway/components/RouteGroupEditorSheet").then((m) => ({
    default: m.RouteGroupEditorSheet,
  }));

const loadRouteGroupHealthPanel = () =>
  import("~/features/model-gateway/components/RouteGroupHealthPanel").then((m) => ({
    default: m.RouteGroupHealthPanel,
  }));

const loadRouteGroupProjectsCard = () =>
  import("~/features/model-gateway/components/RouteGroupProjectsCard").then((m) => ({
    default: m.RouteGroupProjectsCard,
  }));

const loadRevisionsTable = () =>
  import("~/features/model-gateway/components/RevisionsTable").then((m) => ({
    default: m.RevisionsTable,
  }));

type RouteGroupDetailPageProps = {
  tenant: string;
  routeGroupId: string;
  tab: RouteGroupTab;
  onTabChange: (tab: RouteGroupTab) => void;
};

export function RouteGroupDetailPage(props: RouteGroupDetailPageProps) {
  const { t } = useTranslation("nav");
  const back = (
    <BackLink to="/t/$tenantSlug/config/route-groups" params={{ tenantSlug: props.tenant }}>
      {t("items.routeGroups")}
    </BackLink>
  );
  return (
    <div className="flex flex-col gap-6">
      <ModelGatewayGate>
        <RouteGroupDetail {...props} back={back} />
      </ModelGatewayGate>
    </div>
  );
}

function RouteGroupDetail({
  tenant,
  routeGroupId,
  tab,
  onTabChange,
  back,
}: RouteGroupDetailPageProps & { back: ReactNode }) {
  const query = useQuery(routeGroupQuery(tenant, routeGroupId));
  if (query.isPending) {
    return (
      <div className="flex flex-col gap-3" aria-busy="true">
        {back}
        <Skeleton className="h-7 w-48" />
        <Skeleton className="h-40" />
      </div>
    );
  }
  if (query.isError) {
    return (
      <>
        {back}
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      </>
    );
  }
  return (
    <RouteGroupView
      key={query.data.id}
      tenant={tenant}
      group={query.data}
      tab={tab}
      onTabChange={onTabChange}
      back={back}
    />
  );
}

type GroupProps = { tenant: string; group: RouteGroup };
type RouteGroupViewProps = GroupProps &
  Pick<RouteGroupDetailPageProps, "tab" | "onTabChange"> & { back: ReactNode };

function RouteGroupView({ tenant, group: g, tab, onTabChange, back }: RouteGroupViewProps) {
  const { t } = useTranslation("modelGateway");
  const [editing, setEditing] = useState(false);

  return (
    <>
      <div className="flex flex-col gap-2">
        {back}
        <RouteGroupHeader tenant={tenant} group={g} onEdit={() => setEditing(true)} />
      </div>
      <Tabs value={tab} onValueChange={(v) => onTabChange(v as RouteGroupTab)}>
        <TabsList variant="line">
          {ROUTE_GROUP_TABS.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`routeGroupTabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="members" className="pt-4">
          <MembersOverview tenant={tenant} group={g} onEdit={() => setEditing(true)} />
        </TabsContent>
        <TabsContent value="health" className="pt-4">
          {tab === "health" ? (
            <LazyPanelBoundary
              load={loadRouteGroupHealthPanel}
              componentProps={{ tenant, group: g }}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="projects" className="pt-4">
          {tab === "projects" ? (
            <LazyPanelBoundary
              key={g.draft_version}
              load={loadRouteGroupProjectsCard}
              componentProps={{ tenant, group: g }}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="revisions" className="pt-4">
          {tab === "revisions" ? (
            <LazyPanelBoundary load={loadRevisionsTable} componentProps={{ tenant, group: g }} />
          ) : null}
        </TabsContent>
      </Tabs>
      {editing ? (
        <LazyDeferredDialog
          load={loadRouteGroupEditorSheet}
          componentProps={{ tenant, initial: g, onClose: () => setEditing(false) }}
          onClose={() => setEditing(false)}
        />
      ) : null}
    </>
  );
}

function RouteGroupHeader({ tenant, group: g, onEdit }: GroupProps & { onEdit: () => void }) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [publishing, setPublishing] = useState(false);
  const [publishError, setPublishError] = useState<unknown>(null);
  const [deleting, setDeleting] = useState(false);
  const [deleteOpenSeq, setDeleteOpenSeq] = useState(0);
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const published = useQuery({
    ...routeRevisionQuery(tenant, g.id, g.published_revision_id ?? ""),
    enabled: Boolean(g.published_revision_id) && g.has_unpublished_changes === undefined,
  });
  const unpublished =
    g.has_unpublished_changes !== undefined
      ? g.has_unpublished_changes
      : !g.published_revision_id ||
        (published.data !== undefined &&
          (!sameMembers(g.members, published.data.members) ||
            g.strategy !== published.data.strategy));
  const disabled = g.status === "disabled";
  const detailKeys = [
    modelGatewayKeys.routeGroup(tenant, g.id),
    modelGatewayKeys.routeGroups(tenant),
    modelGatewayKeys.routeGroupHealth(tenant, g.id),
    modelGatewayKeys.globalHealth(tenant),
  ];

  const publish = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.publish({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: g.id },
        body: { expected_version: g.draft_version },
      }),
    invalidate: [...detailKeys, modelGatewayKeys.revisions(tenant, g.id)],
    success: (r) => t("modelGateway:publish.done", { n: r.revision.revision_no }),
    toastError: false,
  });
  const toggle = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { route_group: g.id },
        body: {
          status: disabled ? (g.published_revision_id ? "published" : "draft") : "disabled",
          expected_version: g.draft_version,
        },
      }),
    invalidate: detailKeys,
    success: disabled
      ? t("modelGateway:routeGroups.enabled")
      : t("modelGateway:routeGroups.disabled"),
    error: (err) => gatewayErrorMessage(err, "routeGroupDraft"),
  });
  const remove = useApiMutation({
    mutationFn: () =>
      api.modelRouteGroups.delete({
        path: { route_group: g.id },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    invalidate: [
      modelGatewayKeys.routeGroups(tenant),
      modelGatewayKeys.globalHealth(tenant),
      modelGatewayKeys.policies(tenant),
      modelKeyKeys.tenantAll(tenant),
    ],
    success: t("modelGateway:routeGroups.deleted"),
    toastError: false,
    onSuccess: () =>
      navigate({ to: "/t/$tenantSlug/config/route-groups", params: { tenantSlug: tenant } }),
  });
  const deletePreview = useQuery({
    queryKey: [...modelGatewayKeys.routeGroup(tenant, g.id), "delete-preview", deleteOpenSeq],
    queryFn: ({ signal }) =>
      api.modelRouteGroups.previewDelete({
        path: { route_group: g.id },
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
      }),
    enabled: deleting && deleteOpenSeq > 0 && !remove.isPending && !remove.isSuccess,
    networkMode: "always",
    staleTime: 0,
    gcTime: 0,
    refetchOnMount: "always",
    retry: false,
  });
  const deletePreviewPending =
    deletePreview.isPending || deletePreview.isFetching || deletePreview.isPaused;
  const deletePreviewBlocked = deletePreviewPending || deletePreview.isError || !deletePreview.data;
  const hasDeleteImpact = Boolean(
    deletePreview.data &&
    (deletePreview.data.affected_policies.length > 0 ||
      deletePreview.data.affected_virtual_keys_count > 0 ||
      deletePreview.data.fail_closed_virtual_keys_count > 0),
  );
  const reload = () =>
    queryClient.invalidateQueries({ queryKey: modelGatewayKeys.routeGroup(tenant, g.id) });

  return (
    <div className="flex flex-wrap items-start justify-between gap-4">
      <div className="flex flex-col gap-1">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-xl font-medium tracking-tight">{g.name}</h1>
          <StatusBadge kind="routeGroup" status={g.status} />
          {g.published_revision_id && unpublished ? (
            <Badge variant="outline">{t("modelGateway:routeGroups.unpublishedChanges")}</Badge>
          ) : null}
        </div>
        <p className="flex flex-wrap items-center gap-1.5 text-sm text-muted-foreground">
          <span className="inline-flex items-center gap-1 font-mono text-foreground">
            {g.model_slug}
            <CopyButton value={g.model_slug} label={g.model_slug} />
          </span>
          {" / "}
          {t(`modelGateway:strategies.${g.strategy}`)}
          {" / "}
          <span className="tabular-nums">
            {t("modelGateway:routeGroups.version", { n: g.draft_version })}
          </span>
          {g.description ? ` / ${g.description}` : null}
        </p>
      </div>
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" size="sm" onClick={onEdit}>
          <PencilIcon data-icon="inline-start" />
          {t("common:actions.edit")}
        </Button>
        <Button
          variant="outline"
          size="sm"
          disabled={toggle.isPending}
          onClick={() =>
            toggle.mutate(undefined, { onError: (e) => isVersionConflict(e) && reload() })
          }
        >
          {toggle.isPending ? <Spinner data-icon="inline-start" /> : null}
          {disabled ? t("modelGateway:routeGroups.enable") : t("modelGateway:routeGroups.disable")}
        </Button>
        <Button
          variant="outline"
          size="sm"
          onClick={() => {
            setDeleteError(null);
            setDeleteOpenSeq((n) => n + 1);
            setDeleting(true);
          }}
        >
          {t("common:actions.delete")}
        </Button>
        <Button
          size="sm"
          disabled={disabled || g.members.filter((m) => m.enabled !== false).length === 0}
          onClick={() => {
            setPublishError(null);
            setPublishing(true);
          }}
        >
          {t("modelGateway:publish.action")}
        </Button>
      </div>
      <ConfirmDialog
        open={publishing}
        onOpenChange={setPublishing}
        title={t("modelGateway:publish.title", { name: g.name })}
        description={t("modelGateway:publish.description", {
          version: g.draft_version,
          count: g.members.filter((m) => m.enabled !== false).length,
        })}
        error={
          publishError ? (
            <ErrorAlert
              error={publishError}
              message={gatewayErrorMessage(publishError, "publish")}
            />
          ) : null
        }
        confirmLabel={t("modelGateway:publish.action")}
        onConfirm={async () => {
          setPublishError(null);
          try {
            await publish.mutateAsync();
          } catch (err) {
            setPublishError(err);
            if (isVersionConflict(err)) await reload();
            throw err;
          }
        }}
      />
      <ConfirmDialog
        open={deleting}
        onOpenChange={setDeleting}
        title={t("modelGateway:routeGroups.deleteTitle")}
        description={t("modelGateway:routeGroups.deleteDescription", { name: g.name })}
        error={
          deleteError ? (
            <ErrorAlert
              error={deleteError}
              message={gatewayErrorMessage(deleteError, "routeGroupDelete")}
            />
          ) : null
        }
        confirmLabel={t("common:actions.delete")}
        confirmDisabled={deletePreviewBlocked}
        destructive
        typeToConfirm={g.name}
        onConfirm={async () => {
          setDeleteError(null);
          try {
            await remove.mutateAsync();
          } catch (err) {
            setDeleteError(err);
            throw err;
          }
        }}
      >
        {deletePreviewPending ? (
          <div
            className="flex items-center gap-2 text-xs text-muted-foreground"
            data-testid="route-group-delete-preview-loading"
          >
            <Spinner />
            <span>{t("common:status.loading")}</span>
          </div>
        ) : deletePreview.isError ? (
          <ErrorAlert error={deletePreview.error} onRetry={() => void deletePreview.refetch()} />
        ) : null}
        {hasDeleteImpact && deletePreview.data ? (
          <AffectedPoliciesAlert
            items={deletePreview.data.affected_policies}
            title={t("modelGateway:cascadePreview.routeGroupTitle")}
            testId="route-group-delete-preview"
            listMaxHeightClass="max-h-40"
            footer={
              deletePreview.data.affected_virtual_keys_count > 0 ||
              deletePreview.data.fail_closed_virtual_keys_count > 0 ? (
                <ul className="mt-1.5 flex flex-col gap-1 text-xs">
                  {deletePreview.data.affected_virtual_keys_count > 0 ? (
                    <li>
                      {t("modelGateway:cascadePreview.virtualKeysUpdated", {
                        count: deletePreview.data.affected_virtual_keys_count,
                      })}
                    </li>
                  ) : null}
                  {deletePreview.data.fail_closed_virtual_keys_count > 0 ? (
                    <li className="font-medium text-destructive">
                      {t("modelGateway:cascadePreview.virtualKeysFailClosed", {
                        count: deletePreview.data.fail_closed_virtual_keys_count,
                      })}
                    </li>
                  ) : null}
                </ul>
              ) : null
            }
          />
        ) : null}
      </ConfirmDialog>
    </div>
  );
}

function MembersOverview({ tenant, group: g, onEdit }: GroupProps & { onEdit: () => void }) {
  const { t } = useTranslation("modelGateway");
  const affinity = g.affinity_mode ?? "session";
  const sink = g.sink_mode ?? "sink";
  const firstToken = g.first_token_timeout_sec ?? 0;
  const patience = g.patience_sec ?? 0;
  const rulesCount = g.content_routing?.rules?.length ?? 0;
  const decisionModel = g.content_routing?.decision_model;

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant="secondary">{t(`strategies.${g.strategy}`)}</Badge>
            <span className="text-xs text-muted-foreground">
              {t(`strategyHints.${g.strategy}`)}
            </span>
          </div>
        </div>
        <Button variant="outline" size="sm" onClick={onEdit}>
          <PencilIcon data-icon="inline-start" />
          {t("routeGroups.editConfig")}
        </Button>
      </div>

      {g.members.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <RouteIcon />
            </EmptyMedia>
            <EmptyTitle>{t("members.empty")}</EmptyTitle>
            <EmptyDescription>{t("members.emptyDescription")}</EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button size="sm" onClick={onEdit}>
              <PencilIcon data-icon="inline-start" />
              {t("routeGroups.editConfig")}
            </Button>
          </EmptyContent>
        </Empty>
      ) : (
        <RouteMemberTable tenant={tenant} members={g.members} strategy={g.strategy} />
      )}

      <div className="flex flex-col gap-2 rounded-lg border bg-muted/15 px-4 py-3 text-xs">
        <span className="font-medium text-foreground">{t("routeGroups.policySummaryTitle")}</span>
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge variant="outline" className="font-normal">
            {t("affinity.label")}: {t(`affinity.${affinity}`)}
          </Badge>
          {isSinkableStrategy(g.strategy) ? (
            <Badge variant="outline" className="font-normal">
              {t("sink.label")}: {t(`sink.${sink}`)}
            </Badge>
          ) : null}
          <Badge variant="outline" className="font-normal tabular-nums">
            {t("firstToken.label")}: {firstToken > 0 ? `${firstToken}s` : t("firstToken.wait")}
          </Badge>
          <Badge variant="outline" className="font-normal tabular-nums">
            {t("patience.label")}: {patience > 0 ? `${patience}s` : t("patience.off")}
          </Badge>
          {rulesCount > 0 ? (
            <Badge variant="secondary" className="font-normal tabular-nums">
              {t("routeGroups.contentRulesSummary", { count: rulesCount })}
            </Badge>
          ) : null}
          {decisionModel?.backend_model ? (
            <Badge variant="secondary" className="font-mono font-normal">
              {t("routeGroups.decisionModelSummary", { model: decisionModel.backend_model })}
            </Badge>
          ) : null}
        </div>
      </div>
    </div>
  );
}
