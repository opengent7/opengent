import { CircleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { errorMessage, errorRequestId } from "~/api/errors";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";

type ErrorAlertProps = { error: unknown; title?: string; className?: string };

/** API 错误提示：按错误码显示文案，未知错误附带 request_id 方便排查。 */
export function ErrorAlert({ error, title, className }: ErrorAlertProps) {
  const { t } = useTranslation();
  const requestId = errorRequestId(error);
  return (
    <Alert variant="destructive" className={className}>
      <CircleAlertIcon />
      {title ? <AlertTitle>{title}</AlertTitle> : null}
      <AlertDescription>
        <p>{errorMessage(error)}</p>
        {requestId ? (
          <p className="font-mono text-xs">{t("errors.requestId", { id: requestId })}</p>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
