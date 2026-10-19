import { useTranslation } from "react-i18next";

import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";

type BreakGlassErrorProps = { error: unknown };

/** Explain recoverable connection and stale grant errors without parsing server messages. */
export function BreakGlassError({ error }: BreakGlassErrorProps) {
  const { t } = useTranslation("breakGlass");
  const messages = {
    NOT_FOUND: t("errors.invalidLink"),
    INVALID_STATE: t("errors.invalidState"),
    INSTANCE_WAKING: t("errors.waking"),
    INSTANCE_UNAVAILABLE: t("errors.unavailable"),
  };
  const message = isApiError(error) ? messages[error.code as keyof typeof messages] : undefined;
  return <ErrorAlert error={error} message={message} />;
}
