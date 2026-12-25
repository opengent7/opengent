import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vite-plus/test";

import {
  HeadersEditorField,
  parseCustomHeadersInput,
} from "~/features/settings/components/HeadersEditorField";
import { i18n } from "~/i18n";

describe("parseCustomHeadersInput", () => {
  it("rejects x-opengent-* only when forbidOpenGentPrefix is set", () => {
    const raw = "Authorization: Bearer tok\nX-OpenGent-Custom: val";
    expect(parseCustomHeadersInput(raw)).toEqual({
      headers: { Authorization: "Bearer tok", "X-OpenGent-Custom": "val" },
      invalidLines: [],
      tooMany: false,
    });
    expect(parseCustomHeadersInput(raw, { forbidOpenGentPrefix: true })).toEqual({
      headers: { Authorization: "Bearer tok" },
      invalidLines: [2],
      tooMany: false,
    });
  });

  it("flags malformed, forbidden, and control-char header lines and caps count at 10", () => {
    const lines = [
      "no-colon",
      "Host: evil.example",
      "X-Ctrl: bad\u0007val",
      ...Array.from({ length: 11 }, (_, i) => `X-Key-${i}: v${i}`),
    ];
    const parsed = parseCustomHeadersInput(lines.join("\n"));
    expect(parsed.invalidLines).toEqual([1, 2, 3]);
    expect(parsed.tooMany).toBe(true);
    expect(Object.keys(parsed.headers ?? {})).toHaveLength(11);
  });
});

describe("HeadersEditorField", () => {
  it("clears entered headers and disables the textarea when clearHeaders is checked", async () => {
    function Harness() {
      const [value, setValue] = useState("X-Test: 1");
      const [clear, setClear] = useState(false);
      const parsed = clear
        ? { headers: undefined, invalidLines: [], tooMany: false }
        : parseCustomHeadersInput(value);
      return (
        <HeadersEditorField
          id="hdr"
          label="Custom headers"
          existingNames={["Authorization"]}
          value={value}
          onChange={setValue}
          clearHeaders={clear}
          onClearHeadersChange={setClear}
          parsed={parsed}
          invalidMessage="Invalid headers"
          helpMessage="One per line"
          tooManyMessage="Too many"
        />
      );
    }

    const user = userEvent.setup();
    render(<Harness />);
    const input = screen.getByLabelText("Custom headers");
    expect(input).toHaveValue("X-Test: 1");
    expect(screen.getByText("Authorization")).toBeVisible();

    await user.click(screen.getByRole("checkbox", { name: i18n.t("settings:otlp.clearHeaders") }));
    expect(input).toBeDisabled();
    expect(input).toHaveValue("");
  });
});
