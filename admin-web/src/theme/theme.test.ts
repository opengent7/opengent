import { describe, expect, it } from "vite-plus/test";

import { applyTheme, DEFAULT_THEME, parseThemePreference, resolveDark } from "~/theme/theme";

describe("parseThemePreference", () => {
  it.each([
    [null, DEFAULT_THEME],
    ["not json", DEFAULT_THEME],
    ['{"mode":"dark","color":"violet"}', { mode: "dark", color: "violet" }],
    ['{"mode":"sepia","color":"pink"}', DEFAULT_THEME],
    ['{"mode":"light"}', { mode: "light", color: "zinc" }],
  ])("%s", (raw, want) => {
    expect(parseThemePreference(raw)).toEqual(want);
  });
});

describe("resolveDark", () => {
  it.each([
    ["light", true, false],
    ["dark", false, true],
    ["system", true, true],
    ["system", false, false],
  ] as const)("%s (prefers dark %s)", (mode, prefersDark, want) => {
    expect(resolveDark(mode, prefersDark)).toBe(want);
  });
});

describe("applyTheme", () => {
  it("sets the dark class and data-theme; zinc clears data-theme", () => {
    const root = document.createElement("html");
    applyTheme(root, { mode: "dark", color: "green" }, false);
    expect(root.classList.contains("dark")).toBe(true);
    expect(root.dataset.theme).toBe("green");
    applyTheme(root, { mode: "system", color: "zinc" }, false);
    expect(root.classList.contains("dark")).toBe(false);
    expect(root.dataset.theme).toBeUndefined();
  });
});
