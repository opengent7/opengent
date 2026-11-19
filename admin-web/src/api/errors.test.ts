import { ErrorCodes, OpenGentApiError } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import { errorMessage } from "~/api/errors";
import { i18n, LOCALES } from "~/i18n";

describe("errorMessage", () => {
  // 契约中的每个错误码都要有界面文案（AGENTS.md §4.6）：新增错误码时在各语言的 common.json errors.codes 中补上。
  it.each(LOCALES)("translates every contract error code in %s", (locale) => {
    const { codes } = (
      i18n.getResourceBundle(locale, "common") as { errors: { codes: Record<string, string> } }
    ).errors;
    expect(Object.keys(ErrorCodes).filter((code) => !codes[code])).toEqual([]);
  });

  it("falls back to the generic message for codes from a newer server", () => {
    const err = new OpenGentApiError(400, "SOMETHING_NEW", "x");
    expect(errorMessage(err)).toBe(errorMessage(new Error("x")));
  });
});
