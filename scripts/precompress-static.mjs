#!/usr/bin/env node
// 构建期为 Gateway 静态资产预生成 .br 与 .gz 副本，配合 spa() 零 CPU 直出压缩响应。
import { readdirSync, realpathSync, statSync } from "node:fs";
import { readFile, writeFile } from "node:fs/promises";
import { availableParallelism } from "node:os";
import { extname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { brotliCompress, constants, gzip } from "node:zlib";

export const EXTENSIONS = new Set([".js", ".mjs", ".css", ".svg", ".html", ".wasm", ".json"]);
export const MIN_BYTES = 1024;
export const DEFAULT_CONCURRENCY = Math.max(1, Math.min(availableParallelism(), 8));

if (!process.env.UV_THREADPOOL_SIZE) {
  process.env.UV_THREADPOOL_SIZE = String(Math.max(4, DEFAULT_CONCURRENCY));
}

const gzipAsync = promisify(gzip);
const brotliCompressAsync = promisify(brotliCompress);

export function collectTargets(roots, minBytes = MIN_BYTES) {
  const targets = [];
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
      if (st.size < minBytes) continue;
      targets.push({ path: full, size: st.size });
    }
  };
  for (const root of roots) {
    walk(root);
  }
  // 优先压缩大文件（LPT 调度），降低 Brotli q11 尾延迟。
  targets.sort((a, b) => b.size - a.size);
  return targets;
}

async function compressFile(filePath) {
  const raw = await readFile(filePath);
  const [gz, br] = await Promise.all([
    gzipAsync(raw, { level: 9 }),
    brotliCompressAsync(raw, {
      params: { [constants.BROTLI_PARAM_QUALITY]: 11 },
    }),
  ]);
  const writes = [];
  if (gz.length < raw.length) {
    writes.push(writeFile(`${filePath}.gz`, gz));
  }
  if (br.length < raw.length) {
    writes.push(writeFile(`${filePath}.br`, br));
  }
  if (writes.length > 0) {
    await Promise.all(writes);
  }
}

export async function precompressStatic(roots, options = {}) {
  const minBytes = options.minBytes ?? MIN_BYTES;
  const requestedConcurrency = options.concurrency ?? DEFAULT_CONCURRENCY;
  const targets = collectTargets(roots, minBytes);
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

function isMainModule() {
  if (!process.argv[1]) return false;
  try {
    return realpathSync(fileURLToPath(import.meta.url)) === realpathSync(process.argv[1]);
  } catch {
    return resolve(fileURLToPath(import.meta.url)) === resolve(process.argv[1]);
  }
}

if (isMainModule()) {
  await precompressStatic(process.argv.slice(2));
}
