import { OpenGentApiError } from "@opengent/sdk";
import type { TFunction } from "i18next";

/**
 * 界面上的错误文案（AGENTS.md §4.6）：按 code 映射 i18n 文案；未登记的错误码显示通用文案。领域页面在各自的命名空间中
 * 登记错误码文案（errors.codes.<CODE>），W1 只提供通用部分。
 */
export function errorMessage(t: TFunction, err: unknown): string {
  if (err instanceof OpenGentApiError) {
    const key = `errors.codes.${err.code}`;
    // 动态键：未登记时 i18next 返回默认值。
    return t(key as never, { defaultValue: t("errors.generic") }) as string;
  }
  return t("errors.generic");
}

export function errorRequestId(err: unknown): string | undefined {
  return err instanceof OpenGentApiError ? err.requestId : undefined;
}
