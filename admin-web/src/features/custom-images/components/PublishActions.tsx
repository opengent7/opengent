import { Link } from "@tanstack/react-router";
import { ArchiveIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  type CustomImage,
  type CustomImageRevision,
  customImageKeys,
} from "~/features/custom-images/api";
import { blockingBuildId, imageErrorMessage } from "~/features/custom-images/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

/** 能否发布该修订（与服务端 RevisionPublishable 一致）：不需要审批或已被批准。 */
export function revisionPublishable(r: Pick<CustomImageRevision, "approval_status">): boolean {
  return r.approval_status === "not_required" || r.approval_status === "approved";
}

type PublishErrorProps = { tenant: string; error: unknown };

/**
 * 发布失败的说明：IMAGE_SCAN_BLOCKED 链接到被阻断构建的漏洞标签页（可豁免或重新扫描），IMAGE_NOT_READY 有最近一次构建
 * 时链接到该构建。
 */
function PublishError({ tenant, error }: PublishErrorProps) {
  const { t } = useTranslation("customImages");
  const buildId = blockingBuildId(error);
  return (
    <div className="flex flex-col gap-2">
      <ErrorAlert error={error} message={imageErrorMessage(error, "publish")} />
      {buildId ? (
        <Link
          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
          params={{ tenantSlug: tenant, buildId }}
          search={{ tab: "scan" }}
          className="text-sm text-primary hover:underline"
        >
          {t("publish.openBuild", { id: buildId })}
        </Link>
      ) : null}
    </div>
  );
}

type PublishRevisionDialogProps = {
  tenant: string;
  image: CustomImage;
  revision: number | null;
  onClose: () => void;
};

/**
 * 发布修订（plan-custom-images.md 3.2）：成为成员可选、实例解析使用的修订；弃用的镜像同时恢复可用。服务端要求修订已批准
 * （或不需要审批）且在已发布的 Runtime 版本上有成功的构建（通过扫描或已豁免、验证通过或不需要验证）。
 */
export function PublishRevisionDialog({
  tenant,
  image,
  revision,
  onClose,
}: PublishRevisionDialogProps) {
  const { t } = useTranslation("customImages");
  const [error, setError] = useState<unknown>(null);
  const publish = useApiMutation({
    mutationFn: (n: number) =>
      api.customImages.publish({ path: { custom_image: image.id }, body: { revision: n } }),
    invalidate: [customImageKeys.detail(tenant, image.id), customImageKeys.lists(tenant)],
    success: (_img, n) => t("publish.done", { n }),
    error: (err) => imageErrorMessage(err, "publish"),
  });
  return (
    <ConfirmDialog
      open={revision !== null}
      onOpenChange={(o) => {
        if (!o) {
          setError(null);
          onClose();
        }
      }}
      title={t("publish.title", { n: revision ?? 0 })}
      description={
        image.published_revision
          ? t("publish.replaceDescription", {
              name: image.name,
              n: revision ?? 0,
              current: image.published_revision,
            })
          : t("publish.description", { name: image.name, n: revision ?? 0 })
      }
      error={error ? <PublishError tenant={tenant} error={error} /> : null}
      confirmLabel={t("publish.action")}
      onConfirm={async () => {
        if (revision === null) return;
        setError(null);
        try {
          await publish.mutateAsync(revision);
        } catch (err) {
          setError(err);
          throw err;
        }
      }}
    />
  );
}

type DeprecateImageButtonProps = { tenant: string; image: CustomImage };

/** 弃用镜像：停止新选择，已使用的实例继续使用；再次发布修订恢复可用。只对可用且已发布的镜像显示。 */
export function DeprecateImageButton({ tenant, image }: DeprecateImageButtonProps) {
  const { t } = useTranslation("customImages");
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const deprecate = useApiMutation({
    mutationFn: () => api.customImages.deprecate({ path: { custom_image: image.id } }),
    invalidate: [customImageKeys.detail(tenant, image.id), customImageKeys.lists(tenant)],
    success: t("deprecate.done"),
    error: (err) => imageErrorMessage(err, "deprecate"),
  });
  if (image.status !== "active" || !image.published_revision) return null;
  return (
    <>
      <Button
        variant="outline"
        size="sm"
        onClick={() => {
          setError(null);
          setOpen(true);
        }}
      >
        <ArchiveIcon data-icon="inline-start" />
        {t("deprecate.action")}
      </Button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t("deprecate.title")}
        description={t("deprecate.description", { name: image.name })}
        error={
          error ? (
            <ErrorAlert error={error} message={imageErrorMessage(error, "deprecate")} />
          ) : null
        }
        confirmLabel={t("deprecate.action")}
        destructive
        onConfirm={async () => {
          setError(null);
          try {
            await deprecate.mutateAsync();
          } catch (err) {
            setError(err);
            throw err;
          }
        }}
      />
    </>
  );
}
