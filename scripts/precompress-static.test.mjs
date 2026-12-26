import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { randomBytes } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { brotliDecompressSync, gunzipSync } from "node:zlib";

import { EXTENSIONS, MIN_BYTES, precompressStatic } from "./precompress-static.mjs";

const scriptPath = join(dirname(fileURLToPath(import.meta.url)), "precompress-static.mjs");

test("precompressStatic round-trips .gz and .br across supported extensions in parallel", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-precompress-"));
  try {
    const nested = join(work, "assets", "locales");
    mkdirSync(nested, { recursive: true });

    const fixtures = [
      { rel: "index.html", content: `<!doctype html><html><body>${"hello opengent ".repeat(200)}</body></html>` },
      { rel: "assets/app.js", content: `export const msg = "${"console.log(1);".repeat(400)}";\n` },
      { rel: "assets/mod.mjs", content: `export default ${JSON.stringify({ items: Array(250).fill("chunk") })};\n` },
      { rel: "assets/style.css", content: `.box { color: red; }\n`.repeat(200) },
      { rel: "assets/icon.svg", content: `<svg>${'<path d="M0 0h10v10H0z"/>'.repeat(150)}</svg>` },
      { rel: "assets/locales/en.json", content: JSON.stringify(Object.fromEntries(Array.from({ length: 120 }, (_, i) => [`k${i}`, "translated label"]))) },
      { rel: "assets/engine.wasm", content: Buffer.alloc(4096, 0x41) },
    ];

    for (const f of fixtures) {
      writeFileSync(join(work, f.rel), f.content);
    }

    const processed = await precompressStatic([work], { concurrency: 4 });
    assert.equal(processed, fixtures.length);

    for (const f of fixtures) {
      const full = join(work, f.rel);
      const raw = readFileSync(full);
      assert.ok(raw.length >= MIN_BYTES);
      assert.ok(existsSync(`${full}.gz`), `expected ${f.rel}.gz`);
      assert.ok(existsSync(`${full}.br`), `expected ${f.rel}.br`);

      const gz = readFileSync(`${full}.gz`);
      const br = readFileSync(`${full}.br`);
      assert.ok(gz.length < raw.length, `expected ${f.rel}.gz smaller than raw`);
      assert.ok(br.length < raw.length, `expected ${f.rel}.br smaller than raw`);
      assert.deepEqual(gunzipSync(gz), raw, `gzip round-trip mismatch for ${f.rel}`);
      assert.deepEqual(brotliDecompressSync(br), raw, `brotli round-trip mismatch for ${f.rel}`);
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("precompressStatic skips files below MIN_BYTES, unsupported extensions, and incompressible payloads", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-precompress-guards-"));
  try {
    const tinyJs = join(work, "tiny.js");
    writeFileSync(tinyJs, "a".repeat(MIN_BYTES - 1));

    const boundaryJs = join(work, "boundary.js");
    writeFileSync(boundaryJs, "a".repeat(MIN_BYTES));

    const unsupported = join(work, "image.png");
    writeFileSync(unsupported, "a".repeat(4096));

    const mapFile = join(work, "app.js.map");
    writeFileSync(mapFile, "a".repeat(4096));

    const incompressible = join(work, "random.wasm");
    writeFileSync(incompressible, randomBytes(4096));

    const processed = await precompressStatic([work], { concurrency: 4 });
    assert.equal(processed, 2);

    assert.equal(existsSync(`${tinyJs}.gz`), false);
    assert.equal(existsSync(`${tinyJs}.br`), false);

    assert.equal(existsSync(`${boundaryJs}.gz`), true);
    assert.equal(existsSync(`${boundaryJs}.br`), true);

    assert.equal(existsSync(`${unsupported}.gz`), false);
    assert.equal(existsSync(`${unsupported}.br`), false);

    assert.equal(existsSync(`${mapFile}.gz`), false);
    assert.equal(existsSync(`${mapFile}.br`), false);

    assert.equal(existsSync(`${incompressible}.gz`), false);
    assert.equal(existsSync(`${incompressible}.br`), false);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("precompress-static CLI handles multiple roots and missing directories cleanly", () => {
  const work = mkdtempSync(join(tmpdir(), "og-precompress-cli-"));
  try {
    const dirA = join(work, "a");
    const dirB = join(work, "b");
    mkdirSync(dirA, { recursive: true });
    mkdirSync(dirB, { recursive: true });

    for (let i = 0; i < 12; i++) {
      writeFileSync(join(dirA, `chunk-${i}.js`), `export const n = ${i}; // ${"x".repeat(2048 + i * 256)}\n`);
    }
    writeFileSync(join(dirB, "main.css"), `body { margin: 0; }\n`.repeat(150));

    execFileSync(process.execPath, [scriptPath, dirA, join(work, "missing-dir"), dirB], {
      stdio: "pipe",
    });

    for (let i = 0; i < 12; i++) {
      const f = join(dirA, `chunk-${i}.js`);
      const raw = readFileSync(f);
      assert.deepEqual(gunzipSync(readFileSync(`${f}.gz`)), raw);
      assert.deepEqual(brotliDecompressSync(readFileSync(`${f}.br`)), raw);
    }
    const css = join(dirB, "main.css");
    const cssRaw = readFileSync(css);
    assert.deepEqual(gunzipSync(readFileSync(`${css}.gz`)), cssRaw);
    assert.deepEqual(brotliDecompressSync(readFileSync(`${css}.br`)), cssRaw);
    assert.deepEqual(
      [...EXTENSIONS].sort(),
      [".css", ".html", ".js", ".json", ".mjs", ".svg", ".wasm"],
    );
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
