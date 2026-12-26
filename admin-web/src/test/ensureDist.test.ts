import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, describe, expect, it } from "vite-plus/test";

import { computeDistFingerprint, ensureDist } from "../../scripts/ensure-dist.mjs";

const tempDirs: string[] = [];

function createFixtureRepo() {
  const root = mkdtempSync(path.join(tmpdir(), "og-ensure-dist-"));
  tempDirs.push(root);
  const adminWebDir = path.join(root, "admin-web");
  const sdkSrcDir = path.join(root, "sdk/typescript/src");
  mkdirSync(path.join(adminWebDir, "src/routes"), { recursive: true });
  mkdirSync(path.join(adminWebDir, "public"), { recursive: true });
  mkdirSync(sdkSrcDir, { recursive: true });

  writeFileSync(path.join(adminWebDir, "index.html"), "<html></html>\n");
  writeFileSync(path.join(adminWebDir, "package.json"), '{"name":"admin-web"}\n');
  writeFileSync(path.join(adminWebDir, "vite.config.ts"), "export default {};\n");
  writeFileSync(path.join(adminWebDir, "tsconfig.json"), "{}\n");
  writeFileSync(path.join(adminWebDir, "src/main.tsx"), "export const v = 1;\n");
  writeFileSync(path.join(adminWebDir, "src/routeTree.gen.ts"), "export const tree = 1;\n");
  writeFileSync(path.join(sdkSrcDir, "index.ts"), "export const sdk = 1;\n");
  writeFileSync(path.join(root, "sdk/typescript/package.json"), '{"name":"sdk"}\n');
  writeFileSync(path.join(root, "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n");

  return { root, adminWebDir, sdkSrcDir };
}

function fakeBuild(dir: string) {
  mkdirSync(path.join(dir, "dist"), { recursive: true });
  writeFileSync(path.join(dir, "dist/index.html"), "<html>built</html>\n");
}

afterEach(() => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop();
    if (dir) rmSync(dir, { recursive: true, force: true });
  }
});

describe("ensureDist", () => {
  it("builds once when dist is missing and skips subsequent builds when inputs are unchanged", () => {
    const { adminWebDir } = createFixtureRepo();
    let builds = 0;
    const runBuild = (dir: string) => {
      builds++;
      fakeBuild(dir);
    };

    const first = ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    expect(first.rebuilt).toBe(true);
    expect(builds).toBe(1);

    const second = ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    expect(second.rebuilt).toBe(false);
    expect(second.fingerprint).toBe(first.fingerprint);
    expect(builds).toBe(1);
  });

  it("invalidates when admin-web source, SDK source, or VITE_* env changes", () => {
    const { adminWebDir, sdkSrcDir } = createFixtureRepo();
    let builds = 0;
    const runBuild = (dir: string) => {
      builds++;
      fakeBuild(dir);
    };

    ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    expect(builds).toBe(1);

    writeFileSync(path.join(adminWebDir, "src/main.tsx"), "export const v = 2;\n");
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(2);

    writeFileSync(path.join(sdkSrcDir, "index.ts"), "export const sdk = 2;\n");
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(3);

    expect(
      ensureDist({ adminWebDir, env: { VITE_SOURCEMAP: "false" }, runBuild, log: () => {} })
        .rebuilt,
    ).toBe(true);
    expect(builds).toBe(4);
  });

  it("ignores generated routeTree.gen.ts drift and honors E2E_FORCE_BUILD=1 and missing index.html", () => {
    const { adminWebDir } = createFixtureRepo();
    let builds = 0;
    const runBuild = (dir: string) => {
      builds++;
      fakeBuild(dir);
    };

    const fpBefore = computeDistFingerprint(adminWebDir, {});
    ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    writeFileSync(path.join(adminWebDir, "src/routeTree.gen.ts"), "export const tree = 999;\n");
    expect(computeDistFingerprint(adminWebDir, {})).toBe(fpBefore);
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(false);

    expect(
      ensureDist({ adminWebDir, env: { E2E_FORCE_BUILD: "1" }, runBuild, log: () => {} }).rebuilt,
    ).toBe(true);
    expect(builds).toBe(2);

    rmSync(path.join(adminWebDir, "dist/index.html"));
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(3);
  });
});
