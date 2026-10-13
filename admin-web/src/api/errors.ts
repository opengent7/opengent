import { OpenGentApiError } from "@opengent/sdk";

import { i18n } from "~/i18n";

/**
 * 界面上的错误文案（AGENTS.md §4.6）：按 code 映射 common 命名空间的 errors.codes.<CODE>；未登记的错误码显示通用文案，
 * 由调用方另外展示 request_id。网络错误（fetch 抛出 TypeError）单独提示。
 */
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
