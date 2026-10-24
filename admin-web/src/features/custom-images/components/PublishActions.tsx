import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArchiveIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  type CustomImage,
  type CustomImageRevision,
  customImageKeys,
  imagePolicyQuery,
} from "~/features/custom-images/api";
import { blockingBuildId, imageErrorMessage } from "~/features/custom-images/errors";
import { REVISION_ROLLOUTS, type RevisionRollout } from "~/features/custom-images/switches";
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
 * （或不需要审批）且在已发布的 Runtime 版本上有成功的构建（通过扫描或已豁免、验证通过或不需要验证）。使用该镜像的实例
 * 换到新修订的方式（第 78 项）默认取租户镜像策略；策略读不到时不提交，由服务端按租户策略处理。
 */
export function PublishRevisionDialog({
  tenant,
  image,
  revision,
  onClose,
}: PublishRevisionDialogProps) {
  const { t } = useTranslation("customImages");
  const [error, setError] = useState<unknown>(null);
  const [rollout, setRollout] = useState<RevisionRollout>();
  const policy = useQuery({ ...imagePolicyQuery(tenant), enabled: revision !== null });
  const selected = rollout ?? policy.data?.revision_rollout;
  const publish = useApiMutation({
    mutationFn: (n: number) =>
      api.customImages.publish({
        path: { custom_image: image.id },
        body: { revision: n, ...(rollout ? { rollout } : {}) },
      }),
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
          setRollout(undefined);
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
    >
      <Field>
        <FieldLabel>{t("publish.rollout")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("publish.rollout")}
          value={selected ? [selected] : []}
          onValueChange={(v) => v[0] && setRollout(v[0] as RevisionRollout)}
        >
          {REVISION_ROLLOUTS.map((x) => (
            <ToggleGroupItem key={x} value={x}>
              {t(`imageSwitches.rollouts.${x}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        <FieldDescription>
          {policy.data
            ? t("publish.rolloutHelp", {
                policy: t(`imageSwitches.rollouts.${policy.data.revision_rollout}`),
              })
            : t("publish.rolloutFollowPolicy")}
        </FieldDescription>
      </Field>
    </ConfirmDialog>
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
