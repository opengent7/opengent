import { CircleAlertIcon, TriangleAlertIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { errorRequestId } from "~/api/errors";
import { CopyButton } from "~/components/CopyButton";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";

export function SandboxStaleRevisionAlert({
  error,
  onReload,
}: {
  error: unknown;
  onReload: () => void;
}) {
  const { t } = useTranslation(["machines", "common"]);
  const requestId = errorRequestId(error);
  return (
    <Alert variant="destructive" data-api-error="">
      <CircleAlertIcon />
      <AlertDescription>
        <p>{t("machines:sandbox.stale")}</p>
        {requestId ? (
          <div className="flex items-center gap-1">
            <p className="font-mono text-xs">{t("common:errors.requestId", { id: requestId })}</p>
            <CopyButton value={requestId} label={requestId} />
          </div>
        ) : null}
        <div className="pt-1">
          <Button type="button" variant="outline" size="xs" onClick={onReload}>
            {t("machines:sandbox.reload")}
          </Button>
        </div>
      </AlertDescription>
    </Alert>
  );
}

type DriverNotOfferedAlertProps = { driver: string };

export function DriverNotOfferedAlert({ driver }: DriverNotOfferedAlertProps) {
  const { t } = useTranslation("machines");
  return (
    <Alert className="*:[svg]:text-warning">
      <TriangleAlertIcon />
      <AlertTitle>{t("targetSettings.driverNotOffered.title")}</AlertTitle>
      <AlertDescription>
        {t("targetSettings.driverNotOffered.description", { driver })}
      </AlertDescription>
    </Alert>
  );
}
