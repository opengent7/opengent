import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ChevronLeftIcon, PlayIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { type CustomImage, customImageKeys, customImageQuery } from "~/features/custom-images/api";
import { BuildImageDialog } from "~/features/custom-images/components/BuildImageDialog";
import { BuildsTab } from "~/features/custom-images/components/BuildsTab";
import { DeprecateImageButton } from "~/features/custom-images/components/PublishActions";
import { ImageInstancesTab } from "~/features/custom-images/components/ImageInstancesTab";
import { ImageReadOnlyNote } from "~/features/custom-images/components/ImageReadOnlyNote";
import { ImageSettingsCard } from "~/features/custom-images/components/ImageSettingsCard";
import { ImageVerificationCard } from "~/features/custom-images/components/ImageVerificationCard";
import { RevisionsTab } from "~/features/custom-images/components/RevisionsTab";
import { SpecTab } from "~/features/custom-images/components/SpecTab";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { IMAGE_TABS, type ImageTab } from "~/features/custom-images/search";
import {
  useCanApproveImages,
  useCanManageImage,
  useCanViewImageBuilds,
} from "~/features/custom-images/useImageAccess";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type CustomImageDetailPageProps = {
  tenant: string;
  imageId: string;
  tab: ImageTab;
  onTabChange: (tab: ImageTab) => void;
};

/**
 * 自定义镜像详情（plan-custom-images.md 第九节）：规范（只读预览与新修订）、修订（审批、发布与各 Runtime 版本上的构建）、
 * 构建、使用中的实例、设置（含在线验证）；可以弃用已发布的镜像。构建与设置只对能管理该镜像的角色显示（服务端同样只对这些角色返回构建）。
 */
export function CustomImageDetailPage(props: CustomImageDetailPageProps) {
  const { t } = useTranslation("nav");
  const query = useQuery(customImageQuery(props.tenant, props.imageId));
  return (
    <div className="flex flex-col gap-6">
      <Button
        variant="link"
        className="h-7 w-fit px-0 text-muted-foreground hover:text-foreground hover:no-underline"
        nativeButton={false}
        render={
          <Link to="/t/$tenantSlug/config/custom-images" params={{ tenantSlug: props.tenant }} />
        }
      >
        <ChevronLeftIcon data-icon="inline-start" />
        {t("items.customImages")}
      </Button>
      {query.isPending ? (
        <div className="flex flex-col gap-3" aria-busy="true">
          <Skeleton className="h-7 w-48" />
          <Skeleton className="h-40" />
        </div>
      ) : query.isError ? (
        <ErrorAlert error={query.error} />
      ) : (
        <ImageView {...props} image={query.data} />
      )}
    </div>
  );
}

function ImageView({
  tenant,
  image,
  tab,
  onTabChange,
}: CustomImageDetailPageProps & { image: CustomImage }) {
  const { t } = useTranslation(["customImages", "common"]);
  const canManage = useCanManageImage(image);
  const canViewBuilds = useCanViewImageBuilds(image);
  const canApprove = useCanApproveImages();
  const [building, setBuilding] = useState<{ revision?: number } | null>(null);
  // 超级管理员只读时（第 64 项）仍可查看构建，但不显示只有写操作的设置标签。
  const tabs = IMAGE_TABS.filter(
    (x) => (x !== "builds" || canViewBuilds) && (x !== "settings" || canManage),
  );
  const current = tabs.includes(tab) ? tab : "spec";
  return (
    <>
      <ImageHeader
        tenant={tenant}
        image={image}
        canManage={canManage}
        onBuild={() => setBuilding({})}
      />
      <ImageReadOnlyNote />
      <Tabs value={current} onValueChange={(v) => onTabChange(v as ImageTab)}>
        <TabsList variant="line">
          {tabs.map((x) => (
            <TabsTrigger key={x} value={x}>
              {t(`customImages:tabs.${x}`)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="spec" className="pt-4">
          <SpecTab tenant={tenant} image={image} canManage={canManage} />
        </TabsContent>
        <TabsContent value="instances" className="pt-4">
          <ImageInstancesTab tenant={tenant} image={image} />
        </TabsContent>
        <TabsContent value="revisions" className="pt-4">
          <RevisionsTab
            tenant={tenant}
            image={image}
            canManage={canManage}
            canApprove={canApprove}
            onBuild={(revision) => setBuilding({ revision })}
          />
        </TabsContent>
        {canViewBuilds ? (
          <TabsContent value="builds" className="pt-4">
            <BuildsTab
              tenant={tenant}
              image={image}
              canManage={canManage}
              onBuild={() => setBuilding({})}
            />
          </TabsContent>
        ) : null}
        {canManage ? (
          <>
            <TabsContent value="settings" className="flex flex-col gap-6 pt-4">
              <ImageSettingsCard key={image.updated_at} tenant={tenant} image={image} />
              <ImageVerificationCard
                key={`verification:${image.updated_at}`}
                tenant={tenant}
                image={image}
              />
            </TabsContent>
          </>
        ) : null}
      </Tabs>
      {building ? (
        <BuildImageDialog
          tenant={tenant}
          image={image}
          revision={building.revision}
          onClose={() => setBuilding(null)}
          onQueued={() => onTabChange("builds")}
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
};

function ImageHeader({ tenant, image, canManage, onBuild }: ImageHeaderProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const navigate = useNavigate();
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [deleting, setDeleting] = useState(false);
  const [deleteError, setDeleteError] = useState<unknown>(null);
  const projectName =
    projects.data?.find((p) => p.id === image.project_id)?.name ?? image.project_id ?? "";
  const remove = useApiMutation({
    mutationFn: () => api.customImages.delete({ path: { custom_image: image.id } }),
    invalidate: [customImageKeys.lists(tenant)],
    success: t("customImages:deleted"),
    error: (err) => imageErrorMessage(err, "delete"),
    onSuccess: () =>
      navigate({ to: "/t/$tenantSlug/config/custom-images", params: { tenantSlug: tenant } }),
  });
  return (
    <div className="flex flex-wrap items-start justify-between gap-4">
      <div className="flex min-w-0 flex-col gap-1">
        <div className="flex flex-wrap items-center gap-3">
          <h1 className="text-2xl font-semibold tracking-tight">{image.name}</h1>
          <StatusBadge kind="customImage" status={image.status} />
          {image.pending_revisions > 0 ? (
            <Badge variant="outline">
              {t("customImages:pendingCount", { count: image.pending_revisions })}
            </Badge>
          ) : null}
        </div>
        <p className="text-sm text-muted-foreground">
          <span className="font-mono text-foreground">{image.key}</span>
          {" · "}
          {image.scope === "project"
            ? t("customImages:scope.projectOf", { name: projectName })
            : t("customImages:scope.tenant")}
          {" · "}
          <span className="tabular-nums">
            {image.published_revision
              ? t("customImages:revisionPublished", { n: image.published_revision })
              : t("customImages:unpublished")}
          </span>
          {image.description ? ` · ${image.description}` : null}
        </p>
      </div>
      {canManage ? (
        <div className="flex flex-wrap gap-2">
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
          <Button size="sm" onClick={onBuild}>
            <PlayIcon data-icon="inline-start" />
            {t("customImages:build.action")}
          </Button>
        </div>
      ) : null}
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
