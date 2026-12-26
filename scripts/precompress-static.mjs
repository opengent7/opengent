#!/usr/bin/env node
// 构建期为 Gateway 静态资产预生成 .br 与 .gz 副本，配合 spa() 零 CPU 直出压缩响应。
import { readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { extname, join } from "node:path";
import { brotliCompressSync, constants, gzipSync } from "node:zlib";

const EXTENSIONS = new Set([".js", ".mjs", ".css", ".svg", ".html", ".wasm", ".json"]);
const MIN_BYTES = 1024;
const roots = process.argv.slice(2);

function walk(dir) {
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
    if (st.size < MIN_BYTES) continue;
    const raw = readFileSync(full);
    const gz = gzipSync(raw, { level: 9 });
    if (gz.length < raw.length) {
      writeFileSync(`${full}.gz`, gz);
    }
    const br = brotliCompressSync(raw, {
      params: { [constants.BROTLI_PARAM_QUALITY]: 11 },
    });
    if (br.length < raw.length) {
      writeFileSync(`${full}.br`, br);
    }
  }
}

for (const root of roots) {
  walk(root);
}
