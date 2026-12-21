import { useNavigate } from "@tanstack/react-router";
import { RefreshCwIcon } from "~/components/icons";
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

export function RescanButton({ tenant, build }: RescanButtonProps) {
  const { t } = useTranslation("customImages");
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const rescan = useApiMutation({
    mutationFn: () =>
      api.customImages.rescanBuild({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { build: build.id },
      }),
    invalidate: [customImageKeys.builds(tenant, build.custom_image_id)],
    success: t("rescan.queued"),
    toastError: false,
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
