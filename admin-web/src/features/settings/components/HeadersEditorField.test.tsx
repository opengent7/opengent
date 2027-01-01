import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vite-plus/test";

import {
  type HeaderRow,
  HeadersEditorField,
  parseCustomHeadersInput,
  parseHeaderRows,
} from "~/features/settings/components/HeadersEditorField";
import { i18n } from "~/i18n";

describe("parseCustomHeadersInput & parseHeaderRows", () => {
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
    expect(
      parseHeaderRows(
        [
          { id: "1", key: "Authorization", value: "Bearer tok" },
          { id: "2", key: "X-OpenGent-Custom", value: "val" },
        ],
        { forbidOpenGentPrefix: true },
      ),
    ).toEqual({
      headers: { Authorization: "Bearer tok" },
      invalidLines: [2],
      tooMany: false,
    });
  });

  it("flags malformed, forbidden, and control-char headers and caps count at 10", () => {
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

    const rowParsed = parseHeaderRows([
      { id: "1", key: "X-Missing-Val", value: "" },
      { id: "2", key: "Host", value: "evil.example" },
      { id: "3", key: "", value: "" },
      { id: "4", key: "X-Ok", value: "123" },
    ]);
    expect(rowParsed).toEqual({
      headers: { "X-Ok": "123" },
      invalidLines: [1, 2],
      tooMany: false,
    });
  });
});

describe("HeadersEditorField", () => {
  it("adds/edits structured key-value rows and clears them when clearHeaders is checked", async () => {
    function Harness() {
      const [rows, setRows] = useState<HeaderRow[]>([{ id: "r1", key: "X-Test", value: "1" }]);
      const [clear, setClear] = useState(false);
      const parsed = clear
        ? { headers: undefined, invalidLines: [], tooMany: false }
        : parseHeaderRows(rows);
      return (
        <HeadersEditorField
          id="hdr"
          label="Custom headers"
          existingNames={["Authorization"]}
          rows={rows}
          onRowsChange={setRows}
          clearHeaders={clear}
          onClearHeadersChange={setClear}
          parsed={parsed}
          invalidMessage="Invalid headers"
          helpMessage="Structured headers"
          tooManyMessage="Too many"
        />
      );
    }

    const user = userEvent.setup();
    render(<Harness />);
    expect(screen.getByLabelText(i18n.t("settings:otlp.headerKeyAria", { n: 1 }))).toHaveValue(
      "X-Test",
    );
    expect(screen.getByLabelText(i18n.t("settings:otlp.headerValueAria", { n: 1 }))).toHaveValue(
      "1",
    );
    expect(screen.getByText("Authorization")).toBeVisible();

    await user.click(screen.getByRole("button", { name: i18n.t("settings:otlp.addHeader") }));
    expect(screen.getByLabelText(i18n.t("settings:otlp.headerKeyAria", { n: 2 }))).toBeVisible();

    await user.click(screen.getByRole("checkbox", { name: i18n.t("settings:otlp.clearHeaders") }));
    expect(screen.queryByLabelText(i18n.t("settings:otlp.headerKeyAria", { n: 1 }))).toBeNull();
    expect(screen.getByRole("button", { name: i18n.t("settings:otlp.addHeader") })).toBeDisabled();
  });
});
