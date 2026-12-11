import { CircleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { errorMessage, errorRequestId } from "~/api/errors";
import { CopyButton } from "~/components/CopyButton";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";

type ErrorAlertProps = {
  error: unknown;
  title?: string;
  message?: string;
  onRetry?: () => void;
  className?: string;
};

export function ErrorAlert({ error, title, message, onRetry, className }: ErrorAlertProps) {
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
          <div className="flex items-center gap-1">
            <p className="font-mono text-xs">{t("errors.requestId", { id: requestId })}</p>
            <CopyButton value={requestId} label={requestId} />
          </div>
        ) : null}
        {onRetry ? (
          <div className="pt-1">
            <Button type="button" variant="outline" size="xs" onClick={onRetry}>
              {t("actions.retry")}
            </Button>
          </div>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
