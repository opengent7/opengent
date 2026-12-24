import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { fireEvent } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect } from "vite-plus/test";

export const supportUrlCases: { name: string; raw: string; valid: boolean }[] = JSON.parse(
  readFileSync(
    resolve(
      import.meta.dirname,
      "../../../../server/internal/domain/testdata/t3_support_urls.json",
    ),
    "utf8",
  ),
);

export async function checkSupportUrlControls(
  field: HTMLInputElement,
  save: HTMLButtonElement,
  preview?: HTMLButtonElement,
) {
  const user = userEvent.setup();
  for (const { name, raw, valid } of supportUrlCases) {
    if (/[\r\n]/.test(raw)) {
      field.focus();
      field.select();
      await user.paste(raw);
    } else {
      fireEvent.change(field, { target: { value: raw } });
    }
    expect(field, name).toHaveAttribute("aria-invalid", String(!valid));
    expect(save.disabled, name).toBe(!valid);
    if (preview) expect(preview.disabled, name).toBe(!valid);
    if (name === "newline") {
      field.select();
      await user.paste(raw.trim());
      expect(field).toHaveAttribute("aria-invalid", "false");
      expect(save).toBeEnabled();
      if (preview) expect(preview).toBeEnabled();
    }
  }
}
