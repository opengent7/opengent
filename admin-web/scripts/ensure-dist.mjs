import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  existsSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const FINGERPRINT_FILE = ".e2e-build-fingerprint";
const SKIP_DIR_NAMES = new Set([
  "node_modules",
  "dist",
  ".git",
  "playwright-report",
  "test-results",
]);

function collectFiles(rootDir, baseDir, out, { excludeRelPaths = new Set() } = {}) {
  if (!existsSync(rootDir)) return;
  const st = statSync(rootDir);
  if (st.isFile()) {
    const rel = path.relative(baseDir, rootDir).split(path.sep).join("/");
    if (!excludeRelPaths.has(rel)) out.push({ abs: rootDir, rel });
    return;
  }
  if (!st.isDirectory()) return;
  const entries = readdirSync(rootDir, { withFileTypes: true }).sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0,
  );
  for (const entry of entries) {
    if (entry.name === ".DS_Store") continue;
    const full = path.join(rootDir, entry.name);
    if (entry.isDirectory()) {
      if (SKIP_DIR_NAMES.has(entry.name)) continue;
      collectFiles(full, baseDir, out, { excludeRelPaths });
    } else if (entry.isFile() || entry.isSymbolicLink()) {
      const rel = path.relative(baseDir, full).split(path.sep).join("/");
      if (!excludeRelPaths.has(rel)) out.push({ abs: full, rel });
    }
  }
}

export function computeDistFingerprint(adminWebDir, env = process.env) {
  const repoRoot = path.resolve(adminWebDir, "..");
  const files = [];
  const excludeRelPaths = new Set(["admin-web/src/routeTree.gen.ts"]);

  const adminInputs = [
    "src",
    "public",
    "index.html",
    "package.json",
    "vite.config.ts",
    "tsconfig.json",
  ];
  for (const rel of adminInputs) {
    collectFiles(path.join(adminWebDir, rel), repoRoot, files, { excludeRelPaths });
  }

  const repoInputs = [
    "sdk/typescript/src",
    "sdk/typescript/package.json",
    "pnpm-lock.yaml",
    "pnpm-workspace.yaml",
  ];
  for (const rel of repoInputs) {
    collectFiles(path.join(repoRoot, rel), repoRoot, files, { excludeRelPaths });
  }

  files.sort((a, b) => (a.rel < b.rel ? -1 : a.rel > b.rel ? 1 : 0));

  const hash = createHash("sha256");
  hash.update("e2e-dist-v1\0");

  const envKeys = Object.keys(env)
    .filter((k) => k === "NODE_ENV" || k === "OPENGENT_API_URL" || k.startsWith("VITE_"))
    .sort();
  for (const key of envKeys) {
    hash.update(`env:${key}=${env[key] ?? ""}\0`);
  }

  for (const item of files) {
    hash.update(`file:${item.rel}\0`);
    hash.update(readFileSync(item.abs));
    hash.update("\0");
  }

  return hash.digest("hex");
}

function defaultRunBuild(adminWebDir, env) {
  const pnpmCmd = process.platform === "win32" ? "pnpm.cmd" : "pnpm";
  execFileSync(pnpmCmd, ["build"], {
    cwd: adminWebDir,
    env,
    stdio: "inherit",
  });
}

export function ensureDist({
  adminWebDir,
  env = process.env,
  runBuild = defaultRunBuild,
  log = (msg) => console.log(msg),
} = {}) {
  const resolvedDir = path.resolve(adminWebDir);
  const distDir = path.join(resolvedDir, "dist");
  const indexHtml = path.join(distDir, "index.html");
  const fingerprintPath = path.join(distDir, FINGERPRINT_FILE);
  const forceBuild = env.E2E_FORCE_BUILD === "1";

  const expected = computeDistFingerprint(resolvedDir, env);
  if (!forceBuild && existsSync(indexHtml) && existsSync(fingerprintPath)) {
    const recorded = readFileSync(fingerprintPath, "utf8").trim();
    if (recorded === expected) {
      log(
        "[e2e] dist/ matches input fingerprint; skipping build (set E2E_FORCE_BUILD=1 to rebuild)",
      );
      return { rebuilt: false, fingerprint: expected };
    }
  }

  runBuild(resolvedDir, env);

  if (!existsSync(indexHtml)) {
    throw new Error(`admin-web build completed without producing ${indexHtml}`);
  }
  const tmpPath = path.join(distDir, `${FINGERPRINT_FILE}.${process.pid}.tmp`);
  writeFileSync(tmpPath, `${expected}\n`, "utf8");
  renameSync(tmpPath, fingerprintPath);
  return { rebuilt: true, fingerprint: expected };
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const adminWebDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
  ensureDist({ adminWebDir });
}
