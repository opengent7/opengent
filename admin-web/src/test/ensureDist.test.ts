import { spawn } from "node:child_process";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmdirSync,
  rmSync,
  statSync,
  symlinkSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { afterEach, describe, expect, it } from "vite-plus/test";

import {
  acquireLock,
  collectDistManifest,
  computeDistFingerprint,
  ensureDist,
  resolvePnpmBuildCommand,
} from "../../scripts/ensure-dist.mjs";

const tempDirs: string[] = [];

function createFixtureRepo() {
  const root = mkdtempSync(path.join(tmpdir(), "og-ensure-dist-"));
  tempDirs.push(root);
  const adminWebDir = path.join(root, "admin-web");
  const sdkSrcDir = path.join(root, "sdk/typescript/src");
  mkdirSync(path.join(adminWebDir, "src/routes"), { recursive: true });
  mkdirSync(path.join(adminWebDir, "public"), { recursive: true });
  mkdirSync(path.join(adminWebDir, "e2e"), { recursive: true });
  mkdirSync(sdkSrcDir, { recursive: true });

  writeFileSync(path.join(root, "package.json"), '{"name":"opengent"}\n');
  writeFileSync(path.join(root, "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n");
  writeFileSync(path.join(root, "pnpm-workspace.yaml"), "packages:\n  - admin-web\n");
  writeFileSync(path.join(adminWebDir, "index.html"), "<html></html>\n");
  writeFileSync(path.join(adminWebDir, "package.json"), '{"name":"admin-web"}\n');
  writeFileSync(path.join(adminWebDir, "vite.config.ts"), "export default {};\n");
  writeFileSync(path.join(adminWebDir, "tsconfig.json"), "{}\n");
  writeFileSync(path.join(adminWebDir, "src/main.tsx"), "export const v = 1;\n");
  writeFileSync(path.join(adminWebDir, "src/routeTree.gen.ts"), "export const tree = 1;\n");
  writeFileSync(path.join(adminWebDir, "e2e/smoke.spec.ts"), "export const cls = 'text-sm';\n");
  writeFileSync(path.join(sdkSrcDir, "index.ts"), "export const sdk = 1;\n");
  writeFileSync(path.join(root, "sdk/typescript/package.json"), '{"name":"sdk"}\n');
  writeFileSync(path.join(root, "sdk/typescript/tsconfig.json"), "{}\n");

  return { root, adminWebDir, sdkSrcDir };
}

function fakeBuild(dir: string, tag = "v1") {
  const distDir = path.join(dir, "dist");
  rmSync(distDir, { recursive: true, force: true });
  mkdirSync(path.join(distDir, "assets"), { recursive: true });
  writeFileSync(path.join(distDir, "index.html"), `<html>built-${tag}</html>\n`);
  writeFileSync(path.join(distDir, "assets/chunk-1.js"), `console.log(${JSON.stringify(tag)});\n`);
}

afterEach(() => {
  while (tempDirs.length > 0) {
    const dir = tempDirs.pop();
    if (dir) rmSync(dir, { recursive: true, force: true });
  }
});

describe("ensureDist", () => {
  it("builds once when dist is missing and skips subsequent builds when inputs and dist outputs are unchanged", () => {
    const { adminWebDir } = createFixtureRepo();
    let builds = 0;
    const runBuild = (dir: string) => {
      builds++;
      fakeBuild(dir);
    };

    const first = ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    expect(first.rebuilt).toBe(true);
    expect(first.fingerprint).toBeTruthy();
    expect(builds).toBe(1);

    const second = ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    expect(second.rebuilt).toBe(false);
    expect(second.fingerprint).toBe(first.fingerprint);
    expect(builds).toBe(1);
  });

  it("rejects partial, deleted, truncated, or same-length corrupted dist artifacts", () => {
    const { adminWebDir } = createFixtureRepo();
    let builds = 0;
    const runBuild = (dir: string) => {
      builds++;
      fakeBuild(dir);
    };

    ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    expect(builds).toBe(1);

    rmSync(path.join(adminWebDir, "dist/assets/chunk-1.js"));
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(2);

    writeFileSync(path.join(adminWebDir, "dist/index.html"), "");
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(3);

    const chunkPath = path.join(adminWebDir, "dist/assets/chunk-1.js");
    const origChunk = readFileSync(chunkPath, "utf8");
    writeFileSync(chunkPath, origChunk.replace("v1", "vX"));
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(4);

    writeFileSync(path.join(adminWebDir, "dist/.e2e-build-fingerprint"), "{corrupt json");
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(5);

    symlinkSync(
      path.join(adminWebDir, "dist/index.html"),
      path.join(adminWebDir, "dist/assets/a-link.js"),
    );
    expect(collectDistManifest(path.join(adminWebDir, "dist"))).toBeNull();
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(6);
  });

  it("invalidates on VITEST, VITE_*, .env files, root/sdk configs, e2e Tailwind sources, nested public/dist, and file deletion", () => {
    const { root, adminWebDir, sdkSrcDir } = createFixtureRepo();
    let builds = 0;
    const runBuild = (dir: string) => {
      builds++;
      fakeBuild(dir);
    };

    const base = computeDistFingerprint(adminWebDir, {});
    expect(base).toBeTruthy();
    expect(computeDistFingerprint(adminWebDir, { VITEST: "1" })).not.toBe(base);
    expect(computeDistFingerprint(adminWebDir, { VITE_SOURCEMAP: "false" })).not.toBe(base);

    ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} });
    expect(builds).toBe(1);

    writeFileSync(path.join(adminWebDir, ".env.local"), "VITE_FLAG=1\n");
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(2);

    rmSync(path.join(adminWebDir, ".env.local"));
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(3);

    writeFileSync(path.join(root, "sdk/typescript/tsconfig.json"), '{"strict":true}\n');
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(4);

    writeFileSync(path.join(root, "package.json"), '{"name":"opengent","v":2}\n');
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(5);

    writeFileSync(
      path.join(adminWebDir, "e2e/smoke.spec.ts"),
      "export const cls = 'bg-amber-950';\n",
    );
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(6);

    mkdirSync(path.join(adminWebDir, "public/dist"), { recursive: true });
    writeFileSync(path.join(adminWebDir, "public/dist/logo.svg"), "<svg></svg>\n");
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(7);

    writeFileSync(path.join(sdkSrcDir, "index.ts"), "export const sdk = 2;\n");
    expect(ensureDist({ adminWebDir, env: {}, runBuild, log: () => {} }).rebuilt).toBe(true);
    expect(builds).toBe(8);
  });

  it("handles file symlinks, directory symlinks, redirected symlinks, broken symlinks, and cycles safely", () => {
    const { root, adminWebDir } = createFixtureRepo();
    const externalDir = path.join(root, "ext");
    mkdirSync(externalDir, { recursive: true });
    writeFileSync(path.join(externalDir, "a.txt"), "hello\n");
    writeFileSync(path.join(externalDir, "b.txt"), "hello\n");

    symlinkSync(path.join(externalDir, "a.txt"), path.join(adminWebDir, "public/link.txt"));
    const fpA = computeDistFingerprint(adminWebDir, {});
    expect(fpA).toBeTruthy();

    rmSync(path.join(adminWebDir, "public/link.txt"));
    symlinkSync(path.join(externalDir, "b.txt"), path.join(adminWebDir, "public/link.txt"));
    const fpB = computeDistFingerprint(adminWebDir, {});
    expect(fpB).toBeTruthy();
    expect(fpB).not.toBe(fpA);

    symlinkSync(externalDir, path.join(adminWebDir, "public/ext-dir"));
    const fpDir = computeDistFingerprint(adminWebDir, {});
    expect(fpDir).toBeTruthy();
    expect(fpDir).not.toBe(fpB);

    symlinkSync(path.join(externalDir, "missing.txt"), path.join(adminWebDir, "public/broken.txt"));
    expect(computeDistFingerprint(adminWebDir, {})).toBeNull();
    rmSync(path.join(adminWebDir, "public/broken.txt"));

    symlinkSync(path.join(adminWebDir, "public"), path.join(adminWebDir, "public/loop"));
    expect(computeDistFingerprint(adminWebDir, {})).toBeNull();
  });

  it("rebuilds and refuses stale fingerprint when inputs mutate during a build, and serializes concurrent processes via lock", async () => {
    const { adminWebDir } = createFixtureRepo();
    let builds = 0;
    const mutatingBuild = (dir: string) => {
      builds++;
      fakeBuild(dir, `m${builds}`);
      if (builds === 1) {
        writeFileSync(path.join(dir, "src/main.tsx"), "export const v = 99;\n");
      }
    };
    const res = ensureDist({ adminWebDir, env: {}, runBuild: mutatingBuild, log: () => {} });
    expect(res.rebuilt).toBe(true);
    expect(builds).toBe(2);
    expect(res.fingerprint).toBe(computeDistFingerprint(adminWebDir, {}));

    const alwaysMutating = (dir: string) => {
      builds++;
      fakeBuild(dir, `t${builds}`);
      writeFileSync(path.join(dir, "src/main.tsx"), `export const v = ${builds};\n`);
    };
    writeFileSync(path.join(adminWebDir, "src/main.tsx"), "export const v = 100;\n");
    const uncached = ensureDist({ adminWebDir, env: {}, runBuild: alwaysMutating, log: () => {} });
    expect(uncached.rebuilt).toBe(true);
    expect(uncached.fingerprint).toBeNull();

    const scriptUrl = pathToFileURL(
      path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../scripts/ensure-dist.mjs"),
    ).href;
    const lockDir = path.join(path.dirname(adminWebDir), ".test-lock");
    mkdirSync(lockDir);
    writeFileSync(
      path.join(lockDir, "owner.live-old-owner.json"),
      JSON.stringify({
        pid: process.pid,
        token: "live-old-owner",
        createdAt: Date.now() - 15 * 60 * 1000,
      }),
    );
    expect(() =>
      ensureDist({
        adminWebDir,
        lockDir,
        lockTimeoutMs: 120,
        env: {},
        runBuild: () => {},
        log: () => {},
      }),
    ).toThrow(/timed out waiting for admin-web e2e dist lock/);
    rmSync(lockDir, { recursive: true, force: true });

    mkdirSync(lockDir);
    writeFileSync(
      path.join(lockDir, "owner.dead-token.json"),
      JSON.stringify({ pid: 99999999, token: "dead-token", createdAt: Date.now() - 1000 }),
    );
    const raceHolder: { releaseA: (() => void) | null } = { releaseA: null };
    let injectedRace = false;
    let fakeTime = 1000;
    const realFs = {
      existsSync: (p: string) => existsSync(p),
      mkdirSync: (p: string, o?: Parameters<typeof mkdirSync>[1]) => mkdirSync(p, o),
      readdirSync: (p: string) => {
        const entries = readdirSync(p);
        if (!injectedRace && p === lockDir && entries.includes("owner.dead-token.json")) {
          injectedRace = true;
          raceHolder.releaseA = acquireLock(lockDir, 200);
        }
        return entries;
      },
      readFileSync: (p: string, enc: BufferEncoding) => {
        if (p.endsWith("owner.dead-token.json")) {
          return JSON.stringify({ pid: 99999999, token: "dead-token", createdAt: 1 });
        }
        return readFileSync(p, enc);
      },
      renameSync: (a: string, b: string) => renameSync(a, b),
      rmdirSync: (p: string) => rmdirSync(p),
      rmSync: (p: string, o?: Parameters<typeof rmSync>[1]) => rmSync(p, o),
      statSync: (p: string) => statSync(p),
      unlinkSync: (p: string) => unlinkSync(p),
      writeFileSync: (p: string, d: string, enc: BufferEncoding) => writeFileSync(p, d, enc),
    };
    expect(() =>
      acquireLock(lockDir, 80, {
        fsOps: realFs,
        now: () => fakeTime,
        sleep: (ms: number) => {
          fakeTime += ms;
        },
      }),
    ).toThrow(/timed out waiting for admin-web e2e dist lock/);
    expect(injectedRace).toBe(true);
    expect(existsSync(lockDir)).toBe(true);
    expect(
      readdirSync(lockDir).some((n) => n.startsWith("owner.") && n !== "owner.dead-token.json"),
    ).toBe(true);
    raceHolder.releaseA?.();
    expect(existsSync(lockDir)).toBe(false);

    mkdirSync(lockDir);
    writeFileSync(
      path.join(lockDir, "owner.stuck-dead.json"),
      JSON.stringify({ pid: 99999999, token: "stuck-dead", createdAt: 1 }),
    );
    let eaccesUnlinkAttempts = 0;
    let eaccesTime = 1000;
    expect(() =>
      acquireLock(lockDir, 100, {
        now: () => eaccesTime,
        sleep: (ms: number) => {
          eaccesTime += ms;
        },
        fsOps: {
          existsSync: (p: string) => existsSync(p),
          mkdirSync: (p: string, o?: Parameters<typeof mkdirSync>[1]) => mkdirSync(p, o),
          readdirSync: (p: string) => readdirSync(p),
          readFileSync: (p: string, enc: BufferEncoding) => readFileSync(p, enc),
          renameSync: (a: string, b: string) => renameSync(a, b),
          rmdirSync: (p: string) => rmdirSync(p),
          rmSync: (p: string, o?: Parameters<typeof rmSync>[1]) => rmSync(p, o),
          statSync: (p: string) => statSync(p),
          unlinkSync: () => {
            eaccesUnlinkAttempts++;
            throw Object.assign(new Error("EACCES"), { code: "EACCES" });
          },
          writeFileSync: (p: string, d: string, enc: BufferEncoding) => writeFileSync(p, d, enc),
        },
      }),
    ).toThrow(/timed out waiting for admin-web e2e dist lock/);
    expect(eaccesUnlinkAttempts).toBeLessThanOrEqual(4);
    rmSync(lockDir, { recursive: true, force: true });

    mkdirSync(lockDir);
    writeFileSync(
      path.join(lockDir, "owner.dead-owner.json"),
      JSON.stringify({ pid: 99999999, token: "dead-owner", createdAt: Date.now() - 1000 }),
    );
    const spawnWorker = (env: Record<string, string>) =>
      new Promise<{ code: number | null; stdout: string; stderr: string }>((resolve) => {
        const code = `
          import { mkdirSync, rmSync, writeFileSync } from "node:fs";
          import path from "node:path";
          import { ensureDist } from ${JSON.stringify(scriptUrl)};
          const res = ensureDist({
            adminWebDir: ${JSON.stringify(adminWebDir)},
            lockDir: ${JSON.stringify(lockDir)},
            env: process.env,
            log: () => {},
            runBuild: (dir) => {
              const buf = new Int32Array(new SharedArrayBuffer(4));
              Atomics.wait(buf, 0, 0, Number(process.env.TEST_BUILD_DELAY_MS || "0"));
              const distDir = path.join(dir, "dist");
              rmSync(distDir, { recursive: true, force: true });
              mkdirSync(distDir, { recursive: true });
              writeFileSync(path.join(distDir, "index.html"), "<html>" + process.env.VITE_TAG + "</html>\\n");
            },
          });
          process.stdout.write(JSON.stringify(res));
        `;
        const child = spawn(process.execPath, ["--input-type=module", "-e", code], {
          env: { ...process.env, ...env },
          stdio: ["ignore", "pipe", "pipe"],
        });
        let stdout = "";
        let stderr = "";
        child.stdout.on("data", (d) => {
          stdout += String(d);
        });
        child.stderr.on("data", (d) => {
          stderr += String(d);
        });
        child.on("close", (exitCode) => resolve({ code: exitCode, stdout, stderr }));
      });

    const [w1, w2] = await Promise.all([
      spawnWorker({ VITE_TAG: "A", TEST_BUILD_DELAY_MS: "150" }),
      spawnWorker({ VITE_TAG: "A", TEST_BUILD_DELAY_MS: "150" }),
    ]);
    expect(w1.code).toBe(0);
    expect(w2.code).toBe(0);
    const r1 = JSON.parse(w1.stdout);
    const r2 = JSON.parse(w2.stdout);
    expect([r1.rebuilt, r2.rebuilt].sort()).toEqual([false, true]);
  });

  it("ignores generated routeTree.gen.ts, honors E2E_FORCE_BUILD=1, and resolves Windows pnpm command via cmd.exe", () => {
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

    expect(resolvePnpmBuildCommand("win32")).toEqual({
      cmd: "cmd.exe",
      args: ["/d", "/s", "/c", "pnpm build"],
    });
    expect(resolvePnpmBuildCommand("darwin")).toEqual({
      cmd: "pnpm",
      args: ["build"],
    });
  });
});
