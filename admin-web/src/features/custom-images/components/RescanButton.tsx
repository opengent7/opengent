import { useNavigate } from "@tanstack/react-router";
import { RefreshCwIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { type CustomImageBuild, customImageKeys } from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { rescanAllowed } from "~/features/custom-images/scan";
import { useApiMutation } from "~/hooks/useApiMutation";

type RescanButtonProps = { tenant: string; build: CustomImageBuild };

/**
 * 重新扫描（plan-custom-images.md 6.1）：用构建机当前的漏洞库扫描已推送的产物，不重建；服务端建一条新的构建记录
 * （trigger = rescan），成功后跳转到新构建。只对产物已推送且未回收的构建显示。
 */
export function RescanButton({ tenant, build }: RescanButtonProps) {
  const { t } = useTranslation("customImages");
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const rescan = useApiMutation({
    mutationFn: () => api.customImages.rescanBuild({ path: { build: build.id } }),
    invalidate: [customImageKeys.builds(tenant, build.custom_image_id)],
    success: t("rescan.queued"),
    error: (err) => imageErrorMessage(err, "rescan"),
    onSuccess: (next) =>
      navigate({
        to: "/t/$tenantSlug/config/custom-images/builds/$buildId",
        params: { tenantSlug: tenant, buildId: next.id },
      }),
  });
  if (!rescanAllowed(build)) return null;
  return (
    <>
      <Button
        size="sm"
        variant="outline"
        onClick={() => {
          setError(null);
          setOpen(true);
        }}
      >
        <RefreshCwIcon data-icon="inline-start" />
        {t("rescan.action")}
      </Button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t("rescan.title")}
        description={t("rescan.description", { id: build.id })}
        error={
          error ? <ErrorAlert error={error} message={imageErrorMessage(error, "rescan")} /> : null
        }
        confirmLabel={t("rescan.action")}
        onConfirm={async () => {
          setError(null);
          try {
            await rescan.mutateAsync();
          } catch (err) {
            setError(err);
            throw err;
          }
        }}
      />
    </>
  );
}
