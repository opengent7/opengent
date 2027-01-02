#!/usr/bin/env node
// 构建期为 Gateway 静态资产预生成 .br 与 .gz 副本，配合 spa() 零 CPU 直出压缩响应，
// 并支持生成/校验缓存目录的全量 SHA-256 资产清单。
import { createHash } from "node:crypto";
import { lstatSync, readdirSync, readFileSync, realpathSync, statSync, writeFileSync } from "node:fs";
import { readFile, unlink, writeFile } from "node:fs/promises";
import { availableParallelism } from "node:os";
import { extname, join, posix, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { brotliCompress, constants, gzip } from "node:zlib";

export const EXTENSIONS = new Set([".js", ".mjs", ".css", ".svg", ".html", ".wasm", ".json"]);
export const TEXT_EXTENSIONS = new Set([".js", ".mjs", ".css", ".svg", ".html", ".json"]);
export const MIN_BYTES = 1024;
export const DEFAULT_CONCURRENCY = Math.max(1, Math.min(availableParallelism(), 8));
export const MANIFEST_SCHEMA_VERSION = 1;

const gzipAsync = promisify(gzip);
const brotliCompressAsync = promisify(brotliCompress);

export function brotliOptionsForFile(filePath, sizeHint) {
  const ext = extname(filePath).toLowerCase();
  const isText = TEXT_EXTENSIONS.has(ext);
  // 大体量 .wasm（如 25 MB 办公文档引擎）在 Brotli q11 下单核耗时 37-79s，q9 快 22 倍且仍压至 ~28%；
  // 文本静态资产（JS/CSS/HTML/SVG/JSON）保持最高质量 q11 与 TEXT 模式。
  const params = {
    [constants.BROTLI_PARAM_QUALITY]: ext === ".wasm" ? 9 : 11,
    [constants.BROTLI_PARAM_MODE]: isText ? constants.BROTLI_MODE_TEXT : constants.BROTLI_MODE_GENERIC,
  };
  if (Number.isInteger(sizeHint) && sizeHint >= 0) {
    params[constants.BROTLI_PARAM_SIZE_HINT] = sizeHint;
  }
  return { params };
}

async function unlinkIfExists(filePath) {
  try {
    await unlink(filePath);
  } catch (err) {
    if (err && err.code !== "ENOENT") throw err;
  }
}

function scanSupportedFiles(roots, minBytes) {
  const targets = [];
  const skippedSmall = [];
  const walk = (dir) => {
    let entries;
    try {
      entries = readdirSync(dir, { withFileTypes: true });
    } catch {
      return;
    }
    for (const ent of entries) {
      const full = join(dir, ent.name);
      if (ent.isDirectory()) {
        walk(full);
        continue;
      }
      if (!ent.isFile() || !EXTENSIONS.has(extname(ent.name).toLowerCase())) continue;
      const st = statSync(full);
      if (st.size < minBytes) {
        skippedSmall.push(full);
        continue;
      }
      targets.push({ path: full, size: st.size });
    }
  };
  for (const root of roots) {
    walk(root);
  }
  // 优先压缩大文件（LPT 调度），降低 Brotli q11 尾延迟。
  targets.sort((a, b) => b.size - a.size);
  return { targets, skippedSmall };
}

export function collectTargets(roots, minBytes = MIN_BYTES) {
  return scanSupportedFiles(roots, minBytes).targets;
}

async function compressFile(filePath) {
  const raw = await readFile(filePath);
  const [gz, br] = await Promise.all([
    gzipAsync(raw, { level: 9 }),
    brotliCompressAsync(raw, brotliOptionsForFile(filePath, raw.length)),
  ]);
  await Promise.all([
    gz.length < raw.length ? writeFile(`${filePath}.gz`, gz) : unlinkIfExists(`${filePath}.gz`),
    br.length < raw.length ? writeFile(`${filePath}.br`, br) : unlinkIfExists(`${filePath}.br`),
  ]);
}

export async function precompressStatic(roots, options = {}) {
  const minBytes = options.minBytes ?? MIN_BYTES;
  const requestedConcurrency = options.concurrency ?? DEFAULT_CONCURRENCY;
  const { targets, skippedSmall } = scanSupportedFiles(roots, minBytes);

  if (skippedSmall.length > 0) {
    await Promise.all(
      skippedSmall.flatMap((filePath) => [unlinkIfExists(`${filePath}.gz`), unlinkIfExists(`${filePath}.br`)]),
    );
  }
  if (targets.length === 0) return 0;

  const workerCount = Math.max(1, Math.min(requestedConcurrency, targets.length));
  let nextIndex = 0;

  const workers = Array.from({ length: workerCount }, async () => {
    while (true) {
      const idx = nextIndex++;
      if (idx >= targets.length) break;
      await compressFile(targets[idx].path);
    }
  });

  await Promise.all(workers);
  return targets.length;
}

function sha256File(filePath) {
  return createHash("sha256").update(readFileSync(filePath)).digest("hex");
}

function hashDirectoryTree(rootDir) {
  const resolvedRoot = resolve(rootDir);
  const rootStat = lstatSync(resolvedRoot);
  if (rootStat.isSymbolicLink() || !rootStat.isDirectory()) {
    throw new Error(`static asset root must be a real directory: ${resolvedRoot}`);
  }
  const files = Object.create(null);
  const walk = (dir) => {
    const entries = readdirSync(dir);
    entries.sort();
    for (const name of entries) {
      const full = join(dir, name);
      const st = lstatSync(full);
      if (st.isSymbolicLink()) {
        throw new Error(`unexpected symlink in static asset tree: ${relative(resolvedRoot, full)}`);
      }
      if (st.isDirectory()) {
        walk(full);
        continue;
      }
      if (!st.isFile()) {
        throw new Error(`unsupported non-regular file in static asset tree: ${relative(resolvedRoot, full)}`);
      }
      const rel = relative(resolvedRoot, full).split(sep).join(posix.sep);
      files[rel] = sha256File(full);
    }
  };
  walk(resolvedRoot);
  return files;
}

function normalizeIdentity(identity) {
  const out = {};
  for (const key of ["rev", "recipe", "digest", "scriptSha"]) {
    const val = identity?.[key];
    if (typeof val !== "string" || val.length === 0) {
      throw new Error(`missing required manifest identity field: ${key}`);
    }
    out[key] = val;
  }
  return out;
}

export function writeStaticManifest(rootDir, manifestPath, identity) {
  const normIdentity = normalizeIdentity(identity);
  const files = hashDirectoryTree(rootDir);
  if (!Object.hasOwn(files, "index.html") || statSync(join(rootDir, "index.html")).size <= 0) {
    throw new Error(`static asset tree ${rootDir} is missing non-empty index.html`);
  }
  const manifest = {
    schema: MANIFEST_SCHEMA_VERSION,
    identity: normIdentity,
    files,
  };
  writeFileSync(manifestPath, `${JSON.stringify(manifest, null, 2)}\n`, "utf8");
  return manifest;
}

export function verifyStaticManifest(rootDir, manifestPath, expectedIdentity) {
  const want = normalizeIdentity(expectedIdentity);
  let manifest;
  try {
    manifest = JSON.parse(readFileSync(manifestPath, "utf8"), (key, value) => {
      if (key === "files" && value && typeof value === "object" && !Array.isArray(value)) {
        return Object.assign(Object.create(null), value);
      }
      return value;
    });
  } catch (err) {
    return { ok: false, reason: `unreadable manifest ${manifestPath}: ${err.message}` };
  }
  if (!manifest || typeof manifest !== "object" || manifest.schema !== MANIFEST_SCHEMA_VERSION) {
    return { ok: false, reason: `unsupported manifest schema: ${manifest?.schema}` };
  }
  if (!manifest.identity || typeof manifest.identity !== "object") {
    return { ok: false, reason: "manifest missing identity block" };
  }
  for (const key of ["rev", "recipe", "digest", "scriptSha"]) {
    if (!Object.hasOwn(manifest.identity, key) || manifest.identity[key] !== want[key]) {
      return { ok: false, reason: `manifest identity mismatch for ${key}: got ${manifest.identity[key]}, want ${want[key]}` };
    }
  }
  if (!manifest.files || typeof manifest.files !== "object" || Array.isArray(manifest.files)) {
    return { ok: false, reason: "manifest missing files map" };
  }
  const expectedFiles = Object.assign(Object.create(null), manifest.files);
  const expectedKeys = Object.keys(expectedFiles).sort();
  if (!Object.hasOwn(expectedFiles, "index.html")) {
    return { ok: false, reason: "manifest missing index.html entry" };
  }
  for (const rel of expectedKeys) {
    if (!rel || rel.startsWith("/") || rel.split("/").includes("..")) {
      return { ok: false, reason: `unsafe manifest path: ${rel}` };
    }
    if (typeof expectedFiles[rel] !== "string" || !/^[0-9a-f]{64}$/.test(expectedFiles[rel])) {
      return { ok: false, reason: `invalid sha256 entry for ${rel}` };
    }
    if ((rel.endsWith(".br") || rel.endsWith(".gz")) && !Object.hasOwn(expectedFiles, rel.slice(0, -3))) {
      return { ok: false, reason: `orphan compressed sidecar without source file: ${rel}` };
    }
  }
  let actual;
  try {
    actual = hashDirectoryTree(rootDir);
  } catch (err) {
    return { ok: false, reason: err.message };
  }
  const actualKeys = Object.keys(actual).sort();
  if (actualKeys.length !== expectedKeys.length) {
    const missing = expectedKeys.filter((k) => !Object.hasOwn(actual, k));
    const extra = actualKeys.filter((k) => !Object.hasOwn(expectedFiles, k));
    return { ok: false, reason: `file inventory mismatch (missing=${missing.slice(0, 5).join(",") || "none"}, extra=${extra.slice(0, 5).join(",") || "none"})` };
  }
  for (let i = 0; i < expectedKeys.length; i++) {
    const k = expectedKeys[i];
    if (actualKeys[i] !== k) {
      return { ok: false, reason: `file inventory mismatch at ${k} vs ${actualKeys[i]}` };
    }
    if (actual[k] !== expectedFiles[k]) {
      return { ok: false, reason: `sha256 mismatch for ${k}` };
    }
  }
  if (statSync(join(rootDir, "index.html")).size <= 0) {
    return { ok: false, reason: "empty index.html" };
  }
  return { ok: true, fileCount: actualKeys.length };
}

function parseCliArgs(argv) {
  let mode = "compress";
  let manifestPath = "";
  const identity = {};
  const positional = [];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--write-manifest") {
      mode = "write-manifest";
      manifestPath = argv[++i] ?? "";
    } else if (arg === "--verify-manifest") {
      mode = "verify-manifest";
      manifestPath = argv[++i] ?? "";
    } else if (arg === "--rev") {
      identity.rev = argv[++i] ?? "";
    } else if (arg === "--recipe") {
      identity.recipe = argv[++i] ?? "";
    } else if (arg === "--digest") {
      identity.digest = argv[++i] ?? "";
    } else if (arg === "--script-sha") {
      identity.scriptSha = argv[++i] ?? "";
    } else {
      positional.push(arg);
    }
  }
  return { mode, manifestPath, identity, positional };
}

function isMainModule() {
  if (!process.argv[1]) return false;
  try {
    return realpathSync(fileURLToPath(import.meta.url)) === realpathSync(process.argv[1]);
  } catch {
    return resolve(fileURLToPath(import.meta.url)) === resolve(process.argv[1]);
  }
}

if (isMainModule()) {
  const { mode, manifestPath, identity, positional } = parseCliArgs(process.argv.slice(2));
  if (mode === "write-manifest") {
    if (!manifestPath || positional.length !== 1) {
      process.stderr.write("usage: precompress-static.mjs --write-manifest <file> --rev <rev> --recipe <recipe> --digest <digest> --script-sha <sha> <rootDir>\n");
      process.exit(2);
    }
    const manifest = writeStaticManifest(positional[0], manifestPath, identity);
    process.stdout.write(`wrote static manifest (${Object.keys(manifest.files).length} files)\n`);
  } else if (mode === "verify-manifest") {
    if (!manifestPath || positional.length !== 1) {
      process.stderr.write("usage: precompress-static.mjs --verify-manifest <file> --rev <rev> --recipe <recipe> --digest <digest> --script-sha <sha> <rootDir>\n");
      process.exit(2);
    }
    const res = verifyStaticManifest(positional[0], manifestPath, identity);
    if (!res.ok) {
      process.stderr.write(`static manifest verification failed: ${res.reason}\n`);
      process.exit(1);
    }
    process.stdout.write(`verified static manifest (${res.fileCount} files)\n`);
  } else {
    await precompressStatic(positional);
  }
}
