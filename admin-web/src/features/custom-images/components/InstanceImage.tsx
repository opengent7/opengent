import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { TriangleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { customImagesQuery, type Instance, pendingImageId } from "~/features/custom-images/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

/** 实例是否涉及自定义镜像（当前使用、有待生效的镜像变更，或有回退到标准镜像的镜像警告）。 */
export function involvesCustomImage(inst: Instance): boolean {
  return (
    Boolean(inst.custom_image_id) ||
    pendingImageId(inst) !== undefined ||
    Boolean(inst.image_warning)
  );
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
      {pending !== undefined && instance.pending_image?.when_idle ? (
        <span className="text-muted-foreground">{t("instanceImage.pendingWhenIdle")}</span>
      ) : null}
    </span>
  );
}

const FALLBACK_REASONS = ["build_failed", "build_timeout", "build_service_unavailable"] as const;

const imageId = (id: string) => id;

type InstanceImageAlertProps = {
  instance: Instance;
  /** 镜像 ID → 名称（见 useImageNames）；省略时显示 ID。 */
  imageName?: (id: string) => string;
};

/**
 * 实例的镜像提示。Runtime 被拉黑而镜像无法及时重建时，平台自动回退到标准镜像，并把原因保存在实例的 `image_warning`
 * 上（`custom_image_unavailable`），所有能看到实例的角色都能读到：回退待生效时说明下次启动换回标准镜像，回退已生效时
 * 说明实例已改用标准镜像。没有警告而有换回标准镜像的待生效变更时（`:upgrade` 手动换回）只提示待生效。
 */
export function InstanceImageAlert({ instance, imageName = imageId }: InstanceImageAlertProps) {
  const { t } = useTranslation("customImages");
  const { formatDateTime } = useTimeZoneFormats();
  const switching = Boolean(instance.custom_image_id) && pendingImageId(instance) === null;
  const warning =
    instance.image_warning?.code === "custom_image_unavailable"
      ? instance.image_warning
      : undefined;
  if (!warning) {
    if (!switching) return null;
    return (
      <Alert>
        <TriangleAlertIcon />
        <AlertTitle>{t("instanceImage.switchingTitle")}</AlertTitle>
        <AlertDescription>{t("instanceImage.switchingHelp")}</AlertDescription>
      </Alert>
    );
  }
  const reason = (FALLBACK_REASONS as readonly string[]).includes(warning.reason)
    ? t(`instanceImage.reasons.${warning.reason as (typeof FALLBACK_REASONS)[number]}`)
    : warning.reason || "—";
  // 回退已生效（实例已不再使用该镜像）或仍待生效。
  const applied = instance.custom_image_id !== warning.custom_image_id;
  return (
    <Alert>
      <TriangleAlertIcon className="text-warning-foreground" />
      <AlertTitle>
        {applied ? t("instanceImage.fellBackTitle") : t("instanceImage.unavailableTitle")}
      </AlertTitle>
      <AlertDescription>
        {applied
          ? t("instanceImage.fellBackHelp", {
              name: imageName(warning.custom_image_id),
              reason,
              when: formatDateTime(warning.occurred_at),
            })
          : t("instanceImage.unavailableHelp", { reason })}
      </AlertDescription>
    </Alert>
  );
}
