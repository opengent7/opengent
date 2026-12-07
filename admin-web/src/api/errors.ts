import { OpenGentApiError } from "@opengent/sdk";

import { i18n } from "~/i18n";

export function errorMessage(err: unknown): string {
  if (err instanceof OpenGentApiError) {
    const key = `common:errors.codes.${err.code}`;
    return i18n.exists(key) ? i18n.t(key as never) : i18n.t("common:errors.generic");
  }
  if (err instanceof TypeError) return i18n.t("common:errors.network");
  return i18n.t("common:errors.generic");
}

export function errorRequestId(err: unknown): string | undefined {
  return err instanceof OpenGentApiError ? err.requestId : undefined;
}

export function isApiError(err: unknown, ...codes: string[]): err is OpenGentApiError {
  return err instanceof OpenGentApiError && (codes.length === 0 || codes.includes(err.code));
}
