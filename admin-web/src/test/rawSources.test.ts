import { mkdtempSync, mkdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

import { afterEach, describe, expect, it } from "vite-plus/test";

import { readJsonSources, readRawSources } from "~/test/rawSources";

const tempDirs: string[] = [];

function makeTempTree(): string {
  const dir = mkdtempSync(join(tmpdir(), "og-raw-sources-"));
  tempDirs.push(dir);
  mkdirSync(join(dir, "sub", "nested"), { recursive: true });
  mkdirSync(join(dir, "sub", ".cache"), { recursive: true });
  mkdirSync(join(dir, "sub", "node_modules", "pkg"), { recursive: true });
  mkdirSync(join(dir, "external"), { recursive: true });
  writeFileSync(join(dir, "sub", "a.ts"), "export const a = 1;\n", "utf8");
  writeFileSync(join(dir, "sub", "a.test.ts"), "export {};\n", "utf8");
  writeFileSync(join(dir, "sub", ".hidden.ts"), "export const hidden = 1;\n", "utf8");
  writeFileSync(join(dir, "sub", ".cache", "generated.ts"), "export const gen = 1;\n", "utf8");
  writeFileSync(join(dir, "sub", "nested", "b.tsx"), "export const B = () => null;\n", "utf8");
  writeFileSync(join(dir, "sub", "node_modules", "pkg", "ignored.ts"), "export {};\n", "utf8");
  writeFileSync(join(dir, "sub", "data.json"), JSON.stringify({ ok: true }), "utf8");
  writeFileSync(join(dir, "external", "linked.ts"), "export const linked = 1;\n", "utf8");
  return dir;
}

afterEach(() => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop();
    if (dir) rmSync(dir, { recursive: true, force: true });
  }
});

describe("rawSources test helpers", () => {
  it("reads matching raw files with sorted POSIX keys, excludes hidden entries and node_modules, and applies exclude", () => {
    const dir = makeTempTree();
    const callerUrl = pathToFileURL(join(dir, "sub", "caller.test.ts")).href;
    const files = readRawSources(callerUrl, {
      extensions: [".ts", ".tsx"],
      exclude: (rel) => /\.test\.tsx?$/.test(rel),
    });

    expect(Object.keys(files)).toEqual(["./a.ts", "./nested/b.tsx"]);
    expect(files["./a.ts"]).toBe("export const a = 1;\n");
    expect(files["./nested/b.tsx"]).toBe("export const B = () => null;\n");
  });

  it("follows symlinked files, sibling directory aliases, and nested directories while preventing ancestor cycles and ignoring dangling links", () => {
    const dir = makeTempTree();
    const subDir = join(dir, "sub");
    symlinkSync(join(dir, "external", "linked.ts"), join(subDir, "symFile.ts"));
    symlinkSync(join(dir, "external"), join(subDir, "symDirA"));
    symlinkSync(join(dir, "external"), join(subDir, "symDirB"));
    symlinkSync(subDir, join(subDir, "nested", "loop"));
    symlinkSync(join(dir, "does-not-exist.ts"), join(subDir, "dangling.ts"));

    const callerUrl = pathToFileURL(join(subDir, "caller.test.ts")).href;
    const files = readRawSources(callerUrl, {
      extensions: [".ts", ".tsx"],
      exclude: (rel) => /\.test\.tsx?$/.test(rel),
    });

    expect(Object.keys(files)).toEqual([
      "./a.ts",
      "./nested/b.tsx",
      "./symDirA/linked.ts",
      "./symDirB/linked.ts",
      "./symFile.ts",
    ]);
    expect(files["./symFile.ts"]).toBe("export const linked = 1;\n");
    expect(files["./symDirA/linked.ts"]).toBe("export const linked = 1;\n");
    expect(files["./symDirB/linked.ts"]).toBe("export const linked = 1;\n");

    const localesDir = join(dir, "locales-alias");
    mkdirSync(join(localesDir, "en-US"), { recursive: true });
    writeFileSync(
      join(localesDir, "en-US", "common.json"),
      JSON.stringify({ title: "Hi" }),
      "utf8",
    );
    symlinkSync(join(localesDir, "en-US"), join(localesDir, "en-GB"));
    const localeCallerUrl = pathToFileURL(join(dir, "caller.test.ts")).href;
    const parsed = readJsonSources<{ title: string }>(localeCallerUrl, "./locales-alias", {
      exclude: (rel) => !/^\.\/locales-alias\/[^/]+\/[^/]+\.json$/.test(rel),
    });
    expect(Object.keys(parsed)).toEqual([
      "./locales-alias/en-GB/common.json",
      "./locales-alias/en-US/common.json",
    ]);
  });

  it("supports parent-relative dir prefixes and depth-filtered JSON parsing before parse", () => {
    const dir = makeTempTree();
    const localesDir = join(dir, "locales");
    mkdirSync(join(localesDir, "en-US", "nested"), { recursive: true });
    writeFileSync(join(localesDir, "manifest.json"), "{invalid json", "utf8");
    writeFileSync(
      join(localesDir, "en-US", "common.json"),
      JSON.stringify({ title: "Hi" }),
      "utf8",
    );
    writeFileSync(join(localesDir, "en-US", "nested", "extra.json"), "{invalid json", "utf8");

    const callerUrl = pathToFileURL(join(dir, "caller.test.ts")).href;
    const parsed = readJsonSources<{ title: string }>(callerUrl, "./locales", {
      exclude: (rel) => !/^\.\/locales\/[^/]+\/[^/]+\.json$/.test(rel),
    });
    expect(parsed).toEqual({ "./locales/en-US/common.json": { title: "Hi" } });

    const nestedCallerUrl = pathToFileURL(join(dir, "sub", "nested", "caller.test.ts")).href;
    const parentRaw = readRawSources(nestedCallerUrl, {
      dir: "..",
      extensions: [".ts"],
      exclude: (rel) => rel.endsWith(".test.ts"),
    });
    expect(Object.keys(parentRaw)).toEqual(["../a.ts"]);
  });
});
