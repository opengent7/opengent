import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { CopyIcon, PlayIcon, PlusIcon, RocketIcon } from "~/components/icons";
import { type ComponentProps, type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { BackLink } from "~/components/BackLink";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import {
  LazyDeferredDialog,
  LazyPanelBoundary,
  type LazyPanelLoader,
} from "~/components/LazyPanelBoundary";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { useCan } from "~/features/access/useCan";
import {
  type CustomImage,
  type CustomImageBuild,
  customImageKeys,
  customImageQuery,
  projectImagesInvalidationKey,
  recentBuildsQuery,
  revisionsQuery,
} from "~/features/custom-images/api";
import type { BuildImageDialog } from "~/features/custom-images/components/BuildImageDialog";
import type { BuildsTab } from "~/features/custom-images/components/BuildsTab";
import {
  DeprecateImageButton,
  PublishRevisionDialog,
  revisionPublishable,
} from "~/features/custom-images/components/PublishActions";
import type { ImageInstancesTab } from "~/features/custom-images/components/ImageInstancesTab";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import type { ImageSettingsCard } from "~/features/custom-images/components/ImageSettingsCard";
import type { RevisionsTab } from "~/features/custom-images/components/RevisionsTab";
import { SpecTab } from "~/features/custom-images/components/SpecTab";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { IMAGE_TABS, type ImageTab } from "~/features/custom-images/search";
import {
  useCanApproveImages,
  useCanCreateImage,
  useCanManageImage,
  useCanReadImageRevisions,
  useCanViewImageBuilds,
} from "~/features/custom-images/useImageAccess";
import { tenantKeys, tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

const loadBuildImageDialog: LazyPanelLoader<ComponentProps<typeof BuildImageDialog>> = () =>
  import("~/features/custom-images/components/BuildImageDialog").then((m) => ({
    default: m.BuildImageDialog,
  }));

const loadImageInstancesTab: LazyPanelLoader<ComponentProps<typeof ImageInstancesTab>> = () =>
  import("~/features/custom-images/components/ImageInstancesTab").then((m) => ({
    default: m.ImageInstancesTab,
  }));

const loadRevisionsTab: LazyPanelLoader<ComponentProps<typeof RevisionsTab>> = () =>
  import("~/features/custom-images/components/RevisionsTab").then((m) => ({
    default: m.RevisionsTab,
  }));

const loadBuildsTab: LazyPanelLoader<ComponentProps<typeof BuildsTab>> = () =>
  import("~/features/custom-images/components/BuildsTab").then((m) => ({
    default: m.BuildsTab,
  }));

const loadImageSettingsCard: LazyPanelLoader<ComponentProps<typeof ImageSettingsCard>> = () =>
  import("~/features/custom-images/components/ImageSettingsCard").then((m) => ({
    default: m.ImageSettingsCard,
  }));

type CustomImageDetailPageProps = {
  tenant: string;
  imageId: string;
  tab: ImageTab;
  onTabChange: (tab: ImageTab) => void;
};

export function CustomImageDetailPage(props: CustomImageDetailPageProps) {
  const { t } = useTranslation("nav");
  const query = useQuery(customImageQuery(props.tenant, props.imageId));
  const back = (
    <BackLink to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: props.tenant }}>
      {t("items.customImages")}
    </BackLink>
  );
  return (
    <div className="flex flex-col gap-6">
      {query.isPending ? (
        <div className="flex flex-col gap-3" aria-busy="true">
          {back}
          <Skeleton className="h-7 w-48" />
          <Skeleton className="h-40" />
        </div>
      ) : query.isError ? (
        <>
          {back}
          <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
        </>
      ) : (
        <ImageView {...props} image={query.data} back={back} />
      )}
    </div>
  );
}

function ImageView({
  tenant,
  image,
  tab,
  onTabChange,
  back,
}: CustomImageDetailPageProps & { image: CustomImage; back: ReactNode }) {
  const { t } = useTranslation(["customImages", "common"]);
  const canManage = useCanManageImage(image);
  const canViewBuilds = useCanViewImageBuilds(image);
  const canApprove = useCanApproveImages();
  const [building, setBuilding] = useState<{ revision?: number } | null>(null);
  const tabs = IMAGE_TABS.filter((x) => (x !== "builds" && x !== "settings") || canViewBuilds);
  const current = tabs.includes(tab) ? tab : "spec";
  return (
    <>
      <div className="flex flex-col gap-2">
        {back}
        <ImageHeader
          tenant={tenant}
          image={image}
          canManage={canManage}
          onBuild={() => setBuilding({})}
          onReviewPending={() => onTabChange("revisions")}
        />
      </div>
      <ImageReadOnlyNote />
      <Tabs value={current} onValueChange={(v) => onTabChange(v as ImageTab)}>
        <TabsList variant="line">
          {tabs.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`customImages:tabs.${x}`)}
              {x === "revisions" && image.pending_revisions > 0 ? (
                <Badge variant="secondary" className="ml-1.5 h-4 px-1.5 text-xs tabular-nums">
                  {image.pending_revisions}
                </Badge>
              ) : null}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="spec" className="pt-4">
          {current === "spec" ? (
            <SpecTab tenant={tenant} image={image} canManage={canManage} />
          ) : null}
        </TabsContent>
        <TabsContent value="instances" className="pt-4">
          {current === "instances" ? (
            <LazyPanelBoundary
              load={loadImageInstancesTab}
              namespaces={["customImages", "instances"]}
              componentProps={{ tenant, image, canViewBuilds }}
              fallback={<Skeleton className="h-64 w-full" />}
            />
          ) : null}
        </TabsContent>
        <TabsContent value="revisions" className="pt-4">
          {current === "revisions" ? (
            <LazyPanelBoundary
              load={loadRevisionsTab}
              namespaces={["customImages", "common"]}
              componentProps={{
                tenant,
                image,
                canViewBuilds,
                canManage,
                canApprove,
                onBuild: (revision) => setBuilding({ revision }),
              }}
              fallback={<Skeleton className="h-64 w-full" />}
            />
          ) : null}
        </TabsContent>
        {canViewBuilds ? (
          <TabsContent value="builds" className="pt-4">
            {current === "builds" ? (
              <LazyPanelBoundary
                load={loadBuildsTab}
                namespaces={["customImages", "common"]}
                componentProps={{
                  tenant,
                  image,
                  canManage,
                  onBuild: () => setBuilding({}),
                }}
                fallback={<Skeleton className="h-64 w-full" />}
              />
            ) : null}
          </TabsContent>
        ) : null}
        {canViewBuilds ? (
          <TabsContent value="settings" className="flex flex-col gap-6 pt-4">
            {current === "settings" ? (
              <LazyPanelBoundary
                key={image.id}
                load={loadImageSettingsCard}
                namespaces={["customImages", "common", "projects"]}
                componentProps={{ tenant, image, readOnly: !canManage }}
                fallback={<Skeleton className="h-64 w-full" />}
              />
            ) : null}
          </TabsContent>
        ) : null}
      </Tabs>
      {building ? (
        <LazyDeferredDialog
          load={loadBuildImageDialog}
          namespaces={["customImages", "common"]}
          componentProps={{
            tenant,
            image,
            revision: building.revision,
            onClose: () => setBuilding(null),
            onQueued: () => onTabChange("builds"),
          }}
          onClose={() => setBuilding(null)}
        />
      ) : null}
    </>
  );
}

type ImageHeaderProps = {
  tenant: string;
  image: CustomImage;
  canManage: boolean;
  onBuild: () => void;
  onReviewPending: () => void;
};

function ImageHeader({ tenant, image, canManage, onBuild, onReviewPending }: ImageHeaderProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const canViewInstances = useCan("instances.view");
  const canCreateImage = useCanCreateImage();
  const canReadRevisions = useCanReadImageRevisions(image);
  const canDuplicate = canCreateImage && canReadRevisions;
  const canLaunch =
    canViewInstances && image.status === "active" && Boolean(image.published_revision);
  const canOfferHeaderPublish =
    canManage &&
    (image.status === "deprecated" ||
      image.published_revision === undefined ||
      image.published_revision < image.latest_revision);
  const projects = useQuery({
    ...tenantProjectsQuery(tenant),
    enabled: image.scope === "project" && Boolean(image.project_id),
  });
  const builds = useQuery({
    ...recentBuildsQuery(tenant, image.id, { poll: false }),
    enabled: canOfferHeaderPublish,
  });
  const revisions = useQuery({
    ...revisionsQuery(tenant, image.id),
    enabled: canOfferHeaderPublish,
  });
  const [deleting, setDeleting] = useState(false);
  const [publishing, setPublishing] = useState<number | null>(null);
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const publishableRevs = new Set(
    (revisions.data?.items ?? []).filter(revisionPublishable).map((r) => r.revision),
  );
  const latestSucceededRevision = (builds.data ?? [])
    .filter((b) => b.status === "succeeded" && publishableRevs.has(b.revision))
    .reduce<number | null>((max, b) => (max === null || b.revision > max ? b.revision : max), null);
  const readyToPublishRevision =
    latestSucceededRevision !== null &&
    (image.published_revision !== latestSucceededRevision || image.status === "deprecated")
      ? latestSucceededRevision
      : null;
  const projectName =
    projects.data?.find((p) => p.id === image.project_id)?.name ?? image.project_id ?? "";
  const remove = useApiMutation({
    mutationFn: () =>
      api.customImages.delete({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id },
      }),
    invalidateFilters: () => [
      { queryKey: customImageKeys.lists(tenant) },
      { queryKey: projectImagesInvalidationKey(tenant, image) },
      ...(image.scope === "tenant" ? [{ queryKey: tenantKeys.detail(tenant), exact: true }] : []),
    ],
    success: t("customImages:deleted"),
    toastError: false,
    onSuccess: async () => {
      await navigate({ to: "/t/$tenantSlug/config/custom-images", params: { tenantSlug: tenant } });
      queryClient.removeQueries({ queryKey: customImageKeys.detail(tenant, image.id) });
      queryClient.removeQueries({
        queryKey: customImageKeys.standaloneBuilds(tenant),
        predicate: (q) => {
          if (q.queryKey.length !== 5) return false;
          const data = q.state.data as CustomImageBuild | undefined;
          return data?.custom_image_id === image.id;
        },
      });
    },
  });
  return (
    <div className="flex flex-wrap items-start justify-between gap-4">
      <div className="flex min-w-0 flex-col gap-1">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-xl font-medium tracking-tight">{image.name}</h1>
          <StatusBadge kind="customImage" status={image.status} />
          {image.pending_revisions > 0 ? (
            <Badge
              variant="outline"
              className="cursor-pointer hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring"
              render={<button type="button" onClick={onReviewPending} />}
            >
              {t("customImages:pendingCount", { count: image.pending_revisions })}
            </Badge>
          ) : null}
        </div>
        <p className="flex flex-wrap items-center gap-1 text-sm text-muted-foreground">
          <span className="font-mono text-foreground">{image.key}</span>
          <CopyButton value={image.key} label={image.name} />
          {" / "}
          {image.scope === "project"
            ? t("customImages:scope.projectOf", { name: projectName })
            : t("customImages:scope.tenant")}
          {" / "}
          <span className="tabular-nums">
            {image.published_revision
              ? t("customImages:revisionPublished", { n: image.published_revision })
              : t("customImages:unpublished")}
          </span>
          {image.description ? ` / ${image.description}` : null}
        </p>
      </div>
      {canManage || canLaunch || canDuplicate ? (
        <div className="flex flex-wrap gap-2">
          {canLaunch ? (
            <Button
              variant={canManage ? "outline" : "default"}
              size="sm"
              nativeButton={false}
              render={
                <Link
                  to="/t/$tenantSlug/instances"
                  params={{ tenantSlug: tenant }}
                  search={{
                    create: true,
                    template: image.id,
                    ...(image.scope === "project" && image.project_id
                      ? { project: image.project_id }
                      : {}),
                  }}
                />
              }
            >
              <PlusIcon data-icon="inline-start" />
              {t("customImages:catalog.createInstance")}
            </Button>
          ) : null}
          {canDuplicate ? (
            <Button
              variant="outline"
              size="sm"
              nativeButton={false}
              render={
                <Link
                  to="/t/$tenantSlug/config/custom-images/new"
                  params={{ tenantSlug: tenant }}
                  search={{
                    from: image.id,
                    ...(image.scope === "project" && image.project_id
                      ? { project: image.project_id }
                      : {}),
                  }}
                />
              }
            >
              <CopyIcon data-icon="inline-start" />
              {t("customImages:catalog.duplicate")}
            </Button>
          ) : null}
          {canManage ? (
            <>
              <DeprecateImageButton tenant={tenant} image={image} />
              <Button
                variant="outline"
                size="sm"
                onClick={() => {
                  setDeleteError(null);
                  setDeleting(true);
                }}
              >
                {t("common:actions.delete")}
              </Button>
              <Button
                size="sm"
                variant={readyToPublishRevision ? "outline" : "default"}
                onClick={onBuild}
              >
                <PlayIcon data-icon="inline-start" />
                {t("customImages:build.action")}
              </Button>
              {readyToPublishRevision !== null ? (
                <Button size="sm" onClick={() => setPublishing(readyToPublishRevision)}>
                  <RocketIcon data-icon="inline-start" />
                  {t("customImages:publish.title", { n: readyToPublishRevision })}
                </Button>
              ) : null}
            </>
          ) : null}
        </div>
      ) : null}
      <PublishRevisionDialog
        tenant={tenant}
        image={image}
        revision={publishing}
        onClose={() => setPublishing(null)}
      />
      <ConfirmDialog
        open={deleting}
        onOpenChange={setDeleting}
        title={t("customImages:deleteTitle")}
        description={t("customImages:deleteDescription", { name: image.name })}
        error={
          deleteError ? (
            <ErrorAlert error={deleteError} message={imageErrorMessage(deleteError, "delete")} />
          ) : null
        }
        confirmLabel={t("common:actions.delete")}
        destructive
        typeToConfirm={image.name}
        onConfirm={async () => {
          setDeleteError(null);
          try {
            await remove.mutateAsync();
          } catch (err) {
            setDeleteError(err);
            throw err;
          }
        }}
      />
    </div>
  );
}
