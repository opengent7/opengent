import { execFileSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  renameSync,
  rmdirSync,
  rmSync,
  statSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const FINGERPRINT_FILE = ".e2e-build-fingerprint";
const MANIFEST_VERSION = 2;
const LOCK_STALE_MS = 10 * 60 * 1000;
const LOCK_OWNER_GRACE_MS = 5 * 1000;
const LOCK_TIMEOUT_MS = 120 * 1000;
const LOCK_POLL_MS = 50;
const MAX_STABILITY_ATTEMPTS = 2;

const sleepBuffer = new Int32Array(new SharedArrayBuffer(4));
function sleepSync(ms) {
  Atomics.wait(sleepBuffer, 0, 0, ms);
}

function sha256File(filePath) {
  return createHash("sha256").update(readFileSync(filePath)).digest("hex");
}

function collectInputEntries(
  targetPath,
  baseDir,
  entries,
  { excludeRelPaths = new Set(), excludeRootDirs = new Set(), visitedRealDirs = new Set() } = {},
) {
  if (!existsSync(targetPath)) {
    try {
      lstatSync(targetPath);
    } catch {
      return { cacheable: true };
    }
    return { cacheable: false, reason: `broken symlink: ${targetPath}` };
  }

  const rel = path.relative(baseDir, targetPath).split(path.sep).join("/");
  if (excludeRelPaths.has(rel) || excludeRootDirs.has(rel)) {
    return { cacheable: true };
  }

  const lst = lstatSync(targetPath);
  if (lst.isSymbolicLink()) {
    const linkTarget = readlinkSync(targetPath);
    let resolvedStat;
    let realTarget;
    try {
      resolvedStat = statSync(targetPath);
      realTarget = realpathSync(targetPath);
    } catch {
      return { cacheable: false, reason: `unresolvable symlink: ${rel}` };
    }
    entries.push(["symlink", rel, linkTarget]);
    if (resolvedStat.isDirectory()) {
      if (visitedRealDirs.has(realTarget)) {
        return { cacheable: false, reason: `symlink cycle: ${rel}` };
      }
      visitedRealDirs.add(realTarget);
      const sub = collectDirChildren(targetPath, baseDir, entries, {
        excludeRelPaths,
        excludeRootDirs,
        visitedRealDirs,
      });
      visitedRealDirs.delete(realTarget);
      return sub;
    }
    if (resolvedStat.isFile()) {
      entries.push(["file", rel, sha256File(targetPath)]);
      return { cacheable: true };
    }
    return { cacheable: false, reason: `unsupported symlink target: ${rel}` };
  }

  if (lst.isFile()) {
    entries.push(["file", rel, sha256File(targetPath)]);
    return { cacheable: true };
  }

  if (lst.isDirectory()) {
    const realDir = realpathSync(targetPath);
    if (visitedRealDirs.has(realDir)) {
      return { cacheable: false, reason: `directory cycle: ${rel}` };
    }
    visitedRealDirs.add(realDir);
    const sub = collectDirChildren(targetPath, baseDir, entries, {
      excludeRelPaths,
      excludeRootDirs,
      visitedRealDirs,
    });
    visitedRealDirs.delete(realDir);
    return sub;
  }

  return { cacheable: false, reason: `unsupported entry type: ${rel}` };
}

function collectDirChildren(dirPath, baseDir, entries, opts) {
  const names = readdirSync(dirPath).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  for (const name of names) {
    if (name === ".DS_Store") continue;
    const childPath = path.join(dirPath, name);
    const res = collectInputEntries(childPath, baseDir, entries, opts);
    if (!res.cacheable) return res;
  }
  return { cacheable: true };
}

export function computeDistFingerprint(adminWebDir, env = process.env) {
  const resolvedAdmin = path.resolve(adminWebDir);
  const repoRoot = path.resolve(resolvedAdmin, "..");
  const adminRel = path.relative(repoRoot, resolvedAdmin).split(path.sep).join("/");
  const entries = [];

  const excludeRelPaths = new Set([`${adminRel}/src/routeTree.gen.ts`]);
  const excludeRootDirs = new Set([
    `${adminRel}/node_modules`,
    `${adminRel}/dist`,
    `${adminRel}/playwright-report`,
    `${adminRel}/test-results`,
    `${adminRel}/.git`,
    `${adminRel}/.vite`,
  ]);

  const adminRes = collectInputEntries(resolvedAdmin, repoRoot, entries, {
    excludeRelPaths,
    excludeRootDirs,
  });
  if (!adminRes.cacheable) return null;

  const repoInputs = [
    "sdk/typescript/src",
    "sdk/typescript/package.json",
    "sdk/typescript/tsconfig.json",
    "package.json",
    "pnpm-lock.yaml",
    "pnpm-workspace.yaml",
  ];
  for (const rel of repoInputs) {
    const sub = collectInputEntries(path.join(repoRoot, rel), repoRoot, entries, {
      excludeRelPaths,
      excludeRootDirs: new Set(["sdk/typescript/node_modules", "sdk/typescript/dist"]),
    });
    if (!sub.cacheable) return null;
  }

  entries.sort((a, b) => {
    if (a[1] !== b[1]) return a[1] < b[1] ? -1 : 1;
    if (a[0] !== b[0]) return a[0] < b[0] ? -1 : 1;
    return a[2] < b[2] ? -1 : a[2] > b[2] ? 1 : 0;
  });

  const hash = createHash("sha256");
  hash.update(`e2e-dist-v${MANIFEST_VERSION}\n`);

  const envKeys = Object.keys(env)
    .filter(
      (k) =>
        k === "NODE_ENV" || k === "VITEST" || k === "OPENGENT_API_URL" || k.startsWith("VITE_"),
    )
    .sort();
  for (const key of envKeys) {
    hash.update(`${JSON.stringify(["env", key, env[key] ?? ""])}\n`);
  }

  for (const entry of entries) {
    hash.update(`${JSON.stringify(entry)}\n`);
  }

  return hash.digest("hex");
}

function isFingerprintArtifact(rel) {
  return rel === FINGERPRINT_FILE || rel.startsWith(`${FINGERPRINT_FILE}.`);
}

export function collectDistManifest(distDir) {
  if (!existsSync(distDir)) return null;
  const outputs = [];
  const walk = (dir) => {
    const names = readdirSync(dir).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
    for (const name of names) {
      if (name === ".DS_Store") continue;
      const full = path.join(dir, name);
      const rel = path.relative(distDir, full).split(path.sep).join("/");
      if (isFingerprintArtifact(rel)) continue;
      const lst = lstatSync(full);
      if (lst.isDirectory()) {
        if (!walk(full)) return false;
      } else if (lst.isFile()) {
        outputs.push({ rel, sha256: sha256File(full) });
      } else {
        return false;
      }
    }
    return true;
  };
  if (!walk(distDir)) return null;
  outputs.sort((a, b) => (a.rel < b.rel ? -1 : a.rel > b.rel ? 1 : 0));
  return outputs;
}

function manifestsMatch(expectedOutputs, actualOutputs) {
  if (!Array.isArray(expectedOutputs) || !Array.isArray(actualOutputs)) return false;
  if (expectedOutputs.length === 0 || expectedOutputs.length !== actualOutputs.length) return false;
  let hasIndex = false;
  for (let i = 0; i < expectedOutputs.length; i++) {
    const exp = expectedOutputs[i];
    const act = actualOutputs[i];
    if (!exp || !act || exp.rel !== act.rel || exp.sha256 !== act.sha256) return false;
    if (act.rel === "index.html") hasIndex = true;
  }
  return hasIndex;
}

function readRecordedManifest(fingerprintPath) {
  if (!existsSync(fingerprintPath)) return null;
  try {
    const parsed = JSON.parse(readFileSync(fingerprintPath, "utf8"));
    if (
      !parsed ||
      parsed.version !== MANIFEST_VERSION ||
      typeof parsed.inputFingerprint !== "string" ||
      !Array.isArray(parsed.outputs)
    ) {
      return null;
    }
    return parsed;
  } catch {
    return null;
  }
}

function isPidAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try {
    process.kill(pid, 0);
    return true;
  } catch (err) {
    return err?.code === "EPERM";
  }
}

function resolveLockDir(adminWebDir) {
  const hash = createHash("sha256").update(path.resolve(adminWebDir)).digest("hex").slice(0, 16);
  const cacheBase = path.join(adminWebDir, "node_modules/.cache");
  if (existsSync(path.join(adminWebDir, "node_modules"))) {
    mkdirSync(cacheBase, { recursive: true });
    return path.join(cacheBase, `e2e-dist-${hash}.lock`);
  }
  return path.join(os.tmpdir(), `og-e2e-dist-${hash}.lock`);
}

const OWNER_FILE_PREFIX = "owner.";
const OWNER_FILE_SUFFIX = ".json";

function parseOwnerFile(filePath, fsOps) {
  try {
    const parsed = JSON.parse(fsOps.readFileSync(filePath, "utf8"));
    if (!parsed || typeof parsed !== "object") return null;
    return parsed;
  } catch {
    return null;
  }
}

export function acquireLock(
  lockDir,
  timeoutMs = LOCK_TIMEOUT_MS,
  { fsOps = defaultLockFsOps, isAlive = isPidAlive, sleep = sleepSync, now = Date.now } = {},
) {
  const token = `${process.pid}-${now()}-${randomUUID()}`;
  const ownerFileName = `${OWNER_FILE_PREFIX}${token}${OWNER_FILE_SUFFIX}`;
  const deadline = now() + timeoutMs;

  const createRelease = () => () => {
    try {
      fsOps.unlinkSync(path.join(lockDir, ownerFileName));
    } catch {
      void 0;
    }
    try {
      fsOps.rmdirSync(lockDir);
    } catch {
      void 0;
    }
  };

  const tryCreateLock = () => {
    fsOps.mkdirSync(path.dirname(lockDir), { recursive: true });
    const stagingDir = `${lockDir}.stage.${token}`;
    fsOps.mkdirSync(stagingDir);
    try {
      fsOps.writeFileSync(
        path.join(stagingDir, ownerFileName),
        JSON.stringify({ pid: process.pid, token, createdAt: now() }),
        "utf8",
      );
      fsOps.renameSync(stagingDir, lockDir);
      return true;
    } catch (err) {
      try {
        fsOps.rmSync(stagingDir, { recursive: true, force: true });
      } catch {
        void 0;
      }
      if (
        (err?.code === "EEXIST" ||
          err?.code === "ENOTEMPTY" ||
          err?.code === "EPERM" ||
          err?.code === "EACCES") &&
        fsOps.existsSync(lockDir)
      ) {
        return false;
      }
      throw err;
    }
  };

  while (true) {
    if (tryCreateLock()) {
      return createRelease();
    }

    let evicted = false;
    let evictionBlockedByError = false;
    try {
      const entries = fsOps.readdirSync(lockDir);
      const ownerEntries = entries.filter(
        (name) => name.startsWith(OWNER_FILE_PREFIX) && name.endsWith(OWNER_FILE_SUFFIX),
      );
      if (entries.length === 0) {
        try {
          fsOps.rmdirSync(lockDir);
          evicted = true;
        } catch (rmErr) {
          if (rmErr?.code === "ENOENT") {
            evicted = true;
          } else if (rmErr?.code !== "ENOTEMPTY") {
            evictionBlockedByError = true;
          }
        }
      } else {
        for (const entryName of ownerEntries) {
          const entryPath = path.join(lockDir, entryName);
          const owner = parseOwnerFile(entryPath, fsOps);
          const ownerPid = Number(owner?.pid);
          let isStale = false;
          if (Number.isInteger(ownerPid) && ownerPid > 0) {
            if (!isAlive(ownerPid)) {
              isStale = true;
            }
          } else if (owner === null) {
            isStale = true;
          } else {
            try {
              const st = fsOps.statSync(entryPath);
              if (now() - st.mtimeMs > LOCK_OWNER_GRACE_MS) {
                isStale = true;
              }
            } catch {
              void 0;
            }
          }
          if (isStale) {
            try {
              fsOps.unlinkSync(entryPath);
              try {
                fsOps.rmdirSync(lockDir);
              } catch {
                void 0;
              }
              evicted = true;
            } catch (unlinkErr) {
              if (unlinkErr?.code !== "ENOENT") {
                evictionBlockedByError = true;
              }
            }
          }
        }
      }
    } catch (inspectErr) {
      if (inspectErr?.code === "ENOENT") {
        evicted = true;
      } else {
        evictionBlockedByError = true;
      }
    }

    if (evicted && !evictionBlockedByError) {
      if (now() < deadline) {
        continue;
      }
      if (tryCreateLock()) {
        return createRelease();
      }
    }

    const remaining = deadline - now();
    if (remaining <= 0) {
      throw new Error(`timed out waiting for admin-web e2e dist lock: ${lockDir}`);
    }
    sleep(Math.min(LOCK_POLL_MS, remaining));
  }
}

const defaultLockFsOps = {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmdirSync,
  rmSync,
  statSync,
  unlinkSync,
  writeFileSync,
};

export function resolvePnpmBuildCommand(platform = process.platform) {
  if (platform === "win32") {
    return { cmd: "cmd.exe", args: ["/d", "/s", "/c", "pnpm build"] };
  }
  return { cmd: "pnpm", args: ["build"] };
}

function defaultRunBuild(adminWebDir, env) {
  const { cmd, args } = resolvePnpmBuildCommand(process.platform);
  execFileSync(cmd, args, {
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
  lockDir,
  lockTimeoutMs = LOCK_TIMEOUT_MS,
} = {}) {
  const resolvedDir = path.resolve(adminWebDir);
  const distDir = path.join(resolvedDir, "dist");
  const indexHtml = path.join(distDir, "index.html");
  const fingerprintPath = path.join(distDir, FINGERPRINT_FILE);
  const forceBuild = env.E2E_FORCE_BUILD === "1";

  const releaseLock = acquireLock(lockDir ?? resolveLockDir(resolvedDir), lockTimeoutMs);
  try {
    for (let attempt = 1; attempt <= MAX_STABILITY_ATTEMPTS; attempt++) {
      const before = computeDistFingerprint(resolvedDir, env);
      if (!forceBuild && before !== null && existsSync(indexHtml)) {
        const recorded = readRecordedManifest(fingerprintPath);
        if (recorded && recorded.inputFingerprint === before) {
          const actualOutputs = collectDistManifest(distDir);
          if (manifestsMatch(recorded.outputs, actualOutputs)) {
            log(
              "[e2e] dist/ matches input fingerprint; skipping build (set E2E_FORCE_BUILD=1 to rebuild)",
            );
            return { rebuilt: false, fingerprint: before };
          }
        }
      }

      runBuild(resolvedDir, env);

      if (!existsSync(indexHtml)) {
        throw new Error(`admin-web build completed without producing ${indexHtml}`);
      }

      const after = computeDistFingerprint(resolvedDir, env);
      if (before === null || after === null || before !== after) {
        rmSync(fingerprintPath, { force: true });
        if (attempt < MAX_STABILITY_ATTEMPTS && after !== null) {
          continue;
        }
        return { rebuilt: true, fingerprint: null };
      }

      const outputs = collectDistManifest(distDir);
      if (!outputs || !outputs.some((o) => o.rel === "index.html")) {
        rmSync(fingerprintPath, { force: true });
        return { rebuilt: true, fingerprint: null };
      }

      const payload = JSON.stringify({
        version: MANIFEST_VERSION,
        inputFingerprint: after,
        outputs,
      });
      const tmpPath = path.join(distDir, `${FINGERPRINT_FILE}.${process.pid}.tmp`);
      writeFileSync(tmpPath, `${payload}\n`, "utf8");
      renameSync(tmpPath, fingerprintPath);
      return { rebuilt: true, fingerprint: after };
    }
    return { rebuilt: true, fingerprint: null };
  } finally {
    releaseLock();
  }
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const adminWebDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
  ensureDist({ adminWebDir });
}
