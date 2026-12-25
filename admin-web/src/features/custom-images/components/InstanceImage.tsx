import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { TriangleAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { customImagesQuery, type Instance, pendingImageId } from "~/features/custom-images/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

export function involvesCustomImage(inst: Instance): boolean {
  return (
    Boolean(inst.custom_image_id) ||
    pendingImageId(inst) !== undefined ||
    Boolean(inst.image_warning)
  );
}

export function useImageNames(tenant: string, enabled: boolean): (id: string) => string {
  const query = useQuery({ ...customImagesQuery(tenant), enabled });
  const imageNameById = new Map((query.data?.items ?? []).map((x) => [x.id, x.name]));
  return (id) => imageNameById.get(id) ?? id;
}

type InstanceImageProps = {
  tenant: string;
  instance: Instance;
  imageName: (id: string) => string;
  showBuild?: boolean;
};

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
  imageName?: (id: string) => string;
};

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
