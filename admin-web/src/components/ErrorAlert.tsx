import { CircleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { errorMessage, errorRequestId } from "~/api/errors";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";

type ErrorAlertProps = { error: unknown; title?: string; message?: string; className?: string };

/** API 错误提示：按错误码显示文案，未知错误附带 request_id 方便排查。 */
export function ErrorAlert({ error, title, message, className }: ErrorAlertProps) {
  const { t } = useTranslation();
  const requestId = errorRequestId(error);
  return (
    // data-api-error：端到端用例据此判断页面是否出现接口错误。
    <Alert variant="destructive" className={className} data-api-error="">
      <CircleAlertIcon />
      {title ? <AlertTitle>{title}</AlertTitle> : null}
      <AlertDescription>
        <p>{message ?? errorMessage(error)}</p>
        {requestId ? (
          <p className="font-mono text-xs">{t("errors.requestId", { id: requestId })}</p>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
