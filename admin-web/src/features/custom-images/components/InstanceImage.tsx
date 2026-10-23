import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { useCan } from "~/features/access/useCan";
import { customImagesQuery, type Instance, pendingImageId } from "~/features/custom-images/api";
import { tenantKeys } from "~/features/tenants/api";

/** 实例是否涉及自定义镜像（当前使用或有待生效的镜像变更）。 */
export function involvesCustomImage(inst: Instance): boolean {
  return Boolean(inst.custom_image_id) || pendingImageId(inst) !== undefined;
}

/**
 * 镜像 ID → 名称。实例只返回镜像 ID（plan-custom-images.md CI5 与方案的差别①），名称取自可见的镜像列表；只在有实例使用
 * 自定义镜像时才读取，读不到（已删除或不可见）时显示 ID。
 */
export function useImageNames(tenant: string, enabled: boolean): (id: string) => string {
  const query = useQuery({ ...customImagesQuery(tenant), enabled });
  return (id) => query.data?.items.find((x) => x.id === id)?.name ?? id;
}

type InstanceImageProps = {
  tenant: string;
  instance: Instance;
  imageName: (id: string) => string;
  /** 详情页同时显示构建（按 digest 固定的产物）。 */
  showBuild?: boolean;
};

/** 实例使用的镜像：自定义镜像名称（链接到镜像详情）或平台标准镜像，以及待生效的镜像变更。 */
export function InstanceImage({ tenant, instance, imageName, showBuild }: InstanceImageProps) {
  const { t } = useTranslation("customImages");
  const pending = pendingImageId(instance);
  return (
    <span className="flex flex-wrap items-center gap-2">
      {instance.custom_image_id ? (
        <Link
          to="/t/$tenantSlug/config/custom-images/$imageId"
          params={{ tenantSlug: tenant, imageId: instance.custom_image_id }}
          className="hover:underline"
        >
          {imageName(instance.custom_image_id)}
        </Link>
      ) : (
        <span className="text-muted-foreground">{t("instanceImage.standard")}</span>
      )}
      {showBuild && instance.custom_image_build_id ? (
        <Link
          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
          params={{ tenantSlug: tenant, buildId: instance.custom_image_build_id }}
          className="font-mono text-muted-foreground hover:underline"
          aria-label={t("instanceImage.buildLink", { id: instance.custom_image_build_id })}
        >
          {instance.custom_image_build_id}
        </Link>
      ) : null}
      {pending !== undefined ? (
        <Badge variant="secondary">
          {pending === null
            ? t("instanceImage.pendingStandard")
            : t("instanceImage.pendingImage", { name: imageName(pending) })}
        </Badge>
      ) : null}
    </span>
  );
}

const FALLBACK_REASONS = ["build_failed", "build_timeout", "build_service_unavailable"] as const;

type InstanceImageAlertProps = { tenant: string; instance: Instance };

/**
 * 使用自定义镜像的实例将在下次启动时换回平台标准镜像时的提示。Runtime 被拉黑而镜像无法及时重建时，平台会自动回退
 * （实例警告 `custom_image_unavailable`，审计 `fallbackCustomImage`）；能读审计日志的角色（租户管理员）据此区分自动回退与
 * 手动换回并显示原因。实例警告本身只经事件流推送给客户端，Admin Web 不订阅事件流。
 */
export function InstanceImageAlert({ tenant, instance }: InstanceImageAlertProps) {
  const { t } = useTranslation("customImages");
  const canAudit = useCan("audit.view");
  const switching = Boolean(instance.custom_image_id) && pendingImageId(instance) === null;
  const fallback = useQuery({
    queryKey: [...tenantKeys.all(tenant), "instances", "image-fallback", instance.id],
    queryFn: () =>
      api.auditLogs.list({
        query: { action: "fallbackCustomImage", resource_id: instance.id, page_size: 1 },
      }),
    enabled: switching && canAudit,
    staleTime: 60_000,
  });
  if (!switching) return null;
  const entry = fallback.data?.items[0];
  const reason = typeof entry?.params.reason === "string" ? entry.params.reason : "";
  if (!entry) {
    return (
      <Alert>
        <TriangleAlertIcon />
        <AlertTitle>{t("instanceImage.switchingTitle")}</AlertTitle>
        <AlertDescription>{t("instanceImage.switchingHelp")}</AlertDescription>
      </Alert>
    );
  }
  return (
    <Alert>
      <TriangleAlertIcon className="text-warning-foreground" />
      <AlertTitle>{t("instanceImage.unavailableTitle")}</AlertTitle>
      <AlertDescription>
        {t("instanceImage.unavailableHelp", {
          reason: (FALLBACK_REASONS as readonly string[]).includes(reason)
            ? t(`instanceImage.reasons.${reason as (typeof FALLBACK_REASONS)[number]}`)
            : reason || "—",
        })}
      </AlertDescription>
    </Alert>
  );
}
