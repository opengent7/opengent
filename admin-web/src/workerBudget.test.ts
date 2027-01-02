import { describe, expect, it } from "vite-plus/test";

import {
  isCIEnv,
  parsePositiveInt,
  resolvePlaywrightWorkers,
  resolveVitestMaxWorkers,
} from "../scripts/worker-budget";

describe("worker-budget", () => {
  it("parses CI truthiness across unset, false-like, and truthy values", () => {
    expect(isCIEnv({})).toBe(false);
    expect(isCIEnv({ CI: "" })).toBe(false);
    expect(isCIEnv({ CI: "   " })).toBe(false);
    expect(isCIEnv({ CI: "0" })).toBe(false);
    expect(isCIEnv({ CI: "false" })).toBe(false);
    expect(isCIEnv({ CI: "FALSE" })).toBe(false);
    expect(isCIEnv({ CI: "1" })).toBe(true);
    expect(isCIEnv({ CI: "true" })).toBe(true);
  });

  it("validates strictly positive safe decimal integers only", () => {
    for (const bad of [
      undefined,
      "",
      " ",
      "0",
      "00",
      "01",
      "-1",
      "1.5",
      "0x10",
      "1e2",
      "NaN",
      "Infinity",
      "9007199254740993",
      "abc",
    ]) {
      expect(parsePositiveInt(bad), `input=${String(bad)}`).toBeUndefined();
    }
    expect(parsePositiveInt("1")).toBe(1);
    expect(parsePositiveInt(" 6 ")).toBe(6);
    expect(parsePositiveInt("16")).toBe(16);
  });

  it("resolves Vitest maxWorkers for local, CI, single-CPU, and explicit overrides", () => {
    expect(resolveVitestMaxWorkers({}, 1)).toBe(1);
    expect(resolveVitestMaxWorkers({}, 2)).toBe(1);
    expect(resolveVitestMaxWorkers({}, 4)).toBe(2);
    expect(resolveVitestMaxWorkers({}, 8)).toBe(4);
    expect(resolveVitestMaxWorkers({}, 18)).toBe(6);
    expect(resolveVitestMaxWorkers({ CI: "false" }, 18)).toBe(6);
    expect(resolveVitestMaxWorkers({ CI: "0" }, 18)).toBe(6);
    expect(resolveVitestMaxWorkers({ CI: "true" }, 18)).toBeUndefined();
    expect(resolveVitestMaxWorkers({ CI: "1" }, 4)).toBeUndefined();
    expect(resolveVitestMaxWorkers({ CI: "true", VITEST_MAX_WORKERS: "3" }, 18)).toBe(3);
    expect(resolveVitestMaxWorkers({ VITEST_MAX_WORKERS: "0x4" }, 18)).toBe(6);
    expect(resolveVitestMaxWorkers({ VITEST_MAX_WORKERS: "0" }, 18)).toBe(6);
  });

  it("resolves Playwright workers for local, CI, single-CPU, and explicit overrides", () => {
    expect(resolvePlaywrightWorkers({}, 1)).toBe(1);
    expect(resolvePlaywrightWorkers({}, 4)).toBe(2);
    expect(resolvePlaywrightWorkers({}, 18)).toBe(4);
    expect(resolvePlaywrightWorkers({ CI: "false" }, 4)).toBe(2);
    expect(resolvePlaywrightWorkers({ CI: "0" }, 4)).toBe(2);
    expect(resolvePlaywrightWorkers({ CI: "true" }, 2)).toBe(2);
    expect(resolvePlaywrightWorkers({ CI: "true" }, 8)).toBe(4);
    expect(resolvePlaywrightWorkers({ CI: "true", PLAYWRIGHT_WORKERS: "2" }, 8)).toBe(2);
    expect(resolvePlaywrightWorkers({ PLAYWRIGHT_WORKERS: "1e2" }, 18)).toBe(4);
  });
});
