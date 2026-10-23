import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  buildInProgress,
  type CustomImageBuild,
  customImageKeys,
} from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

type CancelBuildButtonProps = {
  tenant: string;
  build: CustomImageBuild;
  size?: "sm" | "default";
  variant?: "outline" | "ghost";
};

/**
 * 取消构建（二次确认）：排队中的构建立即取消；进行中的构建由构建机终止并清理，回报后（或 2 分钟宽限期后）才变为
 * cancelled，期间状态保持进行中。只对进行中的构建显示。
 */
export function CancelBuildButton({
  tenant,
  build,
  size = "sm",
  variant = "outline",
}: CancelBuildButtonProps) {
  const { t } = useTranslation("customImages");
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const cancel = useApiMutation({
    mutationFn: () => api.customImages.cancelBuild({ path: { build: build.id } }),
    invalidate: [
      customImageKeys.build(tenant, build.id),
      customImageKeys.builds(tenant, build.custom_image_id),
    ],
    success: (b) => (b.status === "cancelled" ? t("cancel.done") : t("cancel.requested")),
    error: (err) => imageErrorMessage(err, "cancel"),
  });
  if (!buildInProgress(build.status)) return null;
  return (
    <>
      <Button
        size={size}
        variant={variant}
        onClick={() => {
          setError(null);
          setOpen(true);
        }}
      >
        {t("cancel.action")}
      </Button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t("cancel.title")}
        description={t("cancel.description", { id: build.id })}
        error={
          error ? <ErrorAlert error={error} message={imageErrorMessage(error, "cancel")} /> : null
        }
        confirmLabel={t("cancel.action")}
        destructive
        onConfirm={async () => {
          setError(null);
          try {
            await cancel.mutateAsync();
          } catch (err) {
            setError(err);
            throw err;
          }
        }}
      />
    </>
  );
}
