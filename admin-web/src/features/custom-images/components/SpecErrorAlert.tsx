import { CircleAlertIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { errorRequestId } from "~/api/errors";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import {
  type ImageErrorContext,
  imageErrorMessage,
  specViolations,
} from "~/features/custom-images/errors";

type SpecErrorAlertProps = { error: unknown; context: ImageErrorContext };

/** 保存规范失败：按错误码显示文案；IMAGE_SPEC_INVALID 时逐项列出违规的位置与说明。 */
export function SpecErrorAlert({ error, context }: SpecErrorAlertProps) {
  const { t } = useTranslation();
  const violations = specViolations(error);
  const requestId = errorRequestId(error);
  return (
    <Alert variant="destructive" data-api-error="">
      <CircleAlertIcon />
      <AlertTitle>{imageErrorMessage(error, context)}</AlertTitle>
      <AlertDescription>
        {violations.length > 0 ? (
          <ul className="flex flex-col gap-1">
            {violations.map((v) => (
              <li key={`${v.field}:${v.message}`} className="flex flex-wrap gap-x-2">
                <span className="font-mono">{v.field}</span>
                <span>{v.message}</span>
              </li>
            ))}
          </ul>
        ) : null}
        {requestId ? (
          <p className="font-mono text-xs">{t("errors.requestId", { id: requestId })}</p>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
