import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { describe, expect, it } from "vite-plus/test";

import { describeFailure, describeWarning, failureText } from "~/features/instances/failure";
import { i18n } from "~/i18n";

function serverSource(path: string): string {
  return readFileSync(resolve(import.meta.dirname, "../../../../server/internal", path), "utf8");
}

describe("describeFailure", () => {
  it("translates known codes and keeps the code and message as detail", () => {
    expect(describeFailure("NODE_TIMEOUT", "no reply")).toEqual({
      reason: "等待节点响应超时",
      action: expect.stringContaining("请到节点页"),
      detail: "NODE_TIMEOUT: no reply",
    });
  });

  it("does not repeat a code the message already starts with", () => {
    expect(describeFailure("IMAGE_PREPARE_FAILED", "IMAGE_PREPARE_FAILED: denied").detail).toBe(
      "IMAGE_PREPARE_FAILED: denied",
    );
  });

  it("falls back to the raw code and message for unknown codes", () => {
    const failure = describeFailure("SOMETHING_NEW", "boom");
    expect(failure).toEqual({ reason: "SOMETHING_NEW: boom" });
    expect(failureText(failure)).toBe("SOMETHING_NEW: boom");
    expect(describeFailure("", "")).toEqual({ reason: "" });
    expect(describeWarning("", "event")).toEqual({ reason: "event" });
  });

  it("combines reason, action and detail into one sentence", () => {
    expect(failureText({ reason: "原因", action: "建议。", detail: "CODE" })).toBe(
      "原因。建议。（CODE）",
    );
  });

  it("translates every lifecycle reason and warning code the server defines", () => {
    const reasons = [
      "lifecycle/controller.go",
      "lifecycle/snapshot.go",
      "lifecycle/rebuild_protection.go",
    ]
      .flatMap((path) => [...serverSource(path).matchAll(/\bReason\w+\s*=\s*"([A-Z_]+)"/g)])
      .map((m) => m[1]!);
    const warnings = ["lifecycle/warning.go", "lifecycle/rebuild_protection.go"]
      .flatMap((path) => [...serverSource(path).matchAll(/\bWarning\w+\s*=\s*"([a-z_]+)"/g)])
      .map((m) => m[1]!);
    expect(reasons.length).toBeGreaterThan(15);
    expect(warnings.length).toBeGreaterThan(8);
    expect(reasons.filter((c) => !i18n.exists(`instances:statusReasons.${c}`))).toEqual([]);
    expect(warnings.filter((c) => !i18n.exists(`instances:warningReasons.${c}`))).toEqual([]);
  });
});
