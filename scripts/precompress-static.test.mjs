import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { randomBytes } from "node:crypto";
import { chmodSync, copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { brotliDecompressSync, constants, gunzipSync } from "node:zlib";

import {
  EXTENSIONS,
  MIN_BYTES,
  brotliOptionsForFile,
  precompressStatic,
  verifyStaticManifest,
  writeStaticManifest,
} from "./precompress-static.mjs";

const repoRoot = join(dirname(fileURLToPath(import.meta.url)), "..");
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

test("brotliOptionsForFile uses q9 GENERIC for wasm and q11 TEXT for text assets", () => {
  const wasmOpts = brotliOptionsForFile("/opt/opengent/web/assets/docx_edit_bg.wasm", 1024);
  assert.equal(wasmOpts.params[constants.BROTLI_PARAM_QUALITY], 9);
  assert.equal(wasmOpts.params[constants.BROTLI_PARAM_MODE], constants.BROTLI_MODE_GENERIC);
  assert.equal(wasmOpts.params[constants.BROTLI_PARAM_SIZE_HINT], 1024);

  for (const name of ["app.js", "mod.mjs", "style.css", "icon.svg", "index.html", "data.json"]) {
    const textOpts = brotliOptionsForFile(`/opt/opengent/web/${name}`, 4096);
    assert.equal(textOpts.params[constants.BROTLI_PARAM_QUALITY], 11);
    assert.equal(textOpts.params[constants.BROTLI_PARAM_MODE], constants.BROTLI_MODE_TEXT);
    assert.equal(textOpts.params[constants.BROTLI_PARAM_SIZE_HINT], 4096);
  }
});

test("precompressStatic removes stale .gz and .br sidecars when replacements become incompressible or below MIN_BYTES", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-precompress-stale-"));
  try {
    const wasmFile = join(work, "mod.wasm");
    const jsFile = join(work, "chunk.js");
    writeFileSync(wasmFile, Buffer.alloc(4096, 0x42));
    writeFileSync(jsFile, `export const x = "${"a".repeat(2048)}";\n`);

    await precompressStatic([work], { concurrency: 2 });
    assert.equal(existsSync(`${wasmFile}.gz`), true);
    assert.equal(existsSync(`${wasmFile}.br`), true);
    assert.equal(existsSync(`${jsFile}.gz`), true);
    assert.equal(existsSync(`${jsFile}.br`), true);

    writeFileSync(wasmFile, randomBytes(4096));
    writeFileSync(jsFile, "export const x = 1;\n");

    await precompressStatic([work], { concurrency: 2 });
    assert.equal(existsSync(`${wasmFile}.gz`), false, "stale .gz must be removed when replacement is incompressible");
    assert.equal(existsSync(`${wasmFile}.br`), false, "stale .br must be removed when replacement is incompressible");
    assert.equal(existsSync(`${jsFile}.gz`), false, "stale .gz must be removed when replacement falls below MIN_BYTES");
    assert.equal(existsSync(`${jsFile}.br`), false, "stale .br must be removed when replacement falls below MIN_BYTES");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("writeStaticManifest and verifyStaticManifest catch missing chunks, modified sidecars, extra files, symlinks, and identity mismatches", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-precompress-manifest-"));
  try {
    const filesDir = join(work, "files");
    const assetsDir = join(filesDir, "assets");
    mkdirSync(assetsDir, { recursive: true });
    writeFileSync(join(filesDir, "index.html"), `<!doctype html><html><body>${"hello ".repeat(300)}</body></html>`);
    writeFileSync(join(assetsDir, "app.js"), `export const v = "${"chunk ".repeat(400)}";\n`);
    await precompressStatic([filesDir], { concurrency: 2 });

    const manifestPath = join(work, "manifest.json");
    const identity = {
      rev: "d82fb4176c",
      recipe: "a".repeat(64),
      digest: "b".repeat(64),
      scriptSha: "c".repeat(64),
    };

    const written = writeStaticManifest(filesDir, manifestPath, identity);
    assert.ok(Object.keys(written.files).includes("index.html"));
    assert.ok(Object.keys(written.files).includes("assets/app.js.br"));

    const okRes = verifyStaticManifest(filesDir, manifestPath, identity);
    assert.equal(okRes.ok, true);
    assert.equal(okRes.fileCount, Object.keys(written.files).length);

    const cliOk = spawnSync(
      process.execPath,
      [
        scriptPath,
        "--verify-manifest",
        manifestPath,
        "--rev",
        identity.rev,
        "--recipe",
        identity.recipe,
        "--digest",
        identity.digest,
        "--script-sha",
        identity.scriptSha,
        filesDir,
      ],
      { encoding: "utf8" },
    );
    assert.equal(cliOk.status, 0, cliOk.stderr);

    for (const field of ["rev", "recipe", "digest", "scriptSha"]) {
      const mismatched = { ...identity, [field]: "f".repeat(field === "rev" ? 10 : 64) };
      const r = verifyStaticManifest(filesDir, manifestPath, mismatched);
      assert.equal(r.ok, false, `expected failure on mismatched ${field}`);
    }

    const origBr = readFileSync(join(assetsDir, "app.js.br"));
    writeFileSync(join(assetsDir, "app.js.br"), Buffer.concat([origBr, Buffer.from([0x00])]));
    assert.equal(verifyStaticManifest(filesDir, manifestPath, identity).ok, false, "modified .br sidecar must fail");
    writeFileSync(join(assetsDir, "app.js.br"), origBr);

    const extraPath = join(assetsDir, "injected.js");
    writeFileSync(extraPath, "alert(1);");
    assert.equal(verifyStaticManifest(filesDir, manifestPath, identity).ok, false, "extra file must fail");
    rmSync(extraPath);

    const linkPath = join(assetsDir, "escape.js");
    symlinkSync("/etc/hosts", linkPath);
    assert.equal(verifyStaticManifest(filesDir, manifestPath, identity).ok, false, "symlink must fail");
    rmSync(linkPath);

    const origApp = readFileSync(join(assetsDir, "app.js"));
    rmSync(join(assetsDir, "app.js"));
    assert.equal(verifyStaticManifest(filesDir, manifestPath, identity).ok, false, "missing chunk must fail");
    writeFileSync(join(assetsDir, "app.js"), origApp);

    const origManifest = readFileSync(manifestPath, "utf8");
    const parsed = JSON.parse(origManifest);
    delete parsed.files["assets/app.js"];
    writeFileSync(manifestPath, JSON.stringify(parsed));
    assert.equal(verifyStaticManifest(filesDir, manifestPath, identity).ok, false, "orphan .br sidecar must fail");

    // Prototype-key boundary cases: unlisted __proto__, orphan constructor.br / toString.gz, and symlinked rootDir.
    writeFileSync(manifestPath, origManifest);
    const protoFile = join(filesDir, "__proto__");
    writeFileSync(protoFile, "evil");
    assert.equal(
      verifyStaticManifest(filesDir, manifestPath, identity).ok,
      false,
      "unlisted root __proto__ file must fail verification",
    );
    rmSync(protoFile);

    const ctorPath = join(filesDir, "constructor.br");
    writeFileSync(ctorPath, "orphan-br");
    const ctorSha = execFileSync("node", ["-e", 'const c=require("node:crypto"),f=require("node:fs");process.stdout.write(c.createHash("sha256").update(f.readFileSync(process.argv[1])).digest("hex"))', ctorPath], { encoding: "utf8" });
    const ctorManifest = JSON.parse(origManifest);
    ctorManifest.files["constructor.br"] = ctorSha;
    writeFileSync(manifestPath, JSON.stringify(ctorManifest));
    const ctorRes = verifyStaticManifest(filesDir, manifestPath, identity);
    assert.equal(ctorRes.ok, false, "orphan constructor.br must fail (Object.prototype.constructor must not satisfy source check)");
    assert.match(ctorRes.reason, /orphan compressed sidecar/);
    rmSync(ctorPath);

    const toStringPath = join(filesDir, "toString.gz");
    writeFileSync(toStringPath, "orphan-gz");
    const toStringSha = execFileSync("node", ["-e", 'const c=require("node:crypto"),f=require("node:fs");process.stdout.write(c.createHash("sha256").update(f.readFileSync(process.argv[1])).digest("hex"))', toStringPath], { encoding: "utf8" });
    const toStringManifest = JSON.parse(origManifest);
    toStringManifest.files["toString.gz"] = toStringSha;
    writeFileSync(manifestPath, JSON.stringify(toStringManifest));
    const toStringRes = verifyStaticManifest(filesDir, manifestPath, identity);
    assert.equal(toStringRes.ok, false, "orphan toString.gz must fail (Object.prototype.toString must not satisfy source check)");
    assert.match(toStringRes.reason, /orphan compressed sidecar/);
    rmSync(toStringPath);

    writeFileSync(manifestPath, "{not-json");
    assert.equal(verifyStaticManifest(filesDir, manifestPath, identity).ok, false, "corrupt manifest JSON must fail");
    writeFileSync(manifestPath, origManifest);

    const rootLink = join(work, "files-link");
    symlinkSync(filesDir, rootLink);
    assert.equal(
      verifyStaticManifest(rootLink, manifestPath, identity).ok,
      false,
      "symlinked rootDir must fail verification",
    );
    rmSync(rootLink);

    assert.equal(verifyStaticManifest(filesDir, manifestPath, identity).ok, true);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("fetch-t3-runtime.sh pins pulls to T3_DIGEST across tag overwrites and requires digest match on local reuse", () => {
  const work = mkdtempSync(join(tmpdir(), "og-fetch-t3-digest-"));
  try {
    const fakeRepo = join(work, "repo");
    mkdirSync(join(fakeRepo, "scripts"), { recursive: true });
    mkdirSync(join(fakeRepo, "runtime", "t3"), { recursive: true });
    copyFileSync(join(repoRoot, "scripts", "fetch-t3-runtime.sh"), join(fakeRepo, "scripts", "fetch-t3-runtime.sh"));
    copyFileSync(join(repoRoot, "scripts", "t3-version.sh"), join(fakeRepo, "scripts", "t3-version.sh"));
    chmodSync(join(fakeRepo, "scripts", "fetch-t3-runtime.sh"), 0o755);
    writeFileSync(join(fakeRepo, "runtime", "t3", "build.Dockerfile"), "FROM scratch\n");

    const rev = "d82fb4176c";
    const ver = `0.1.18-og-${rev}`;
    const digestA = "1".repeat(64);
    const digestB = "2".repeat(64);

    const recipeOut = execFileSync("bash", ["-c", ". scripts/t3-version.sh && t3_recipe_sha"], {
      cwd: fakeRepo,
      encoding: "utf8",
    }).trim();

    const makeArchiveSet = (dir, marker) => {
      mkdirSync(dir, { recursive: true });
      const cliStage = join(dir, "cli-src");
      mkdirSync(join(cliStage, `t3-${ver}`, "client"), { recursive: true });
      writeFileSync(join(cliStage, `t3-${ver}`, "t3"), `#!/bin/sh\necho ${marker}\n`, { mode: 0o755 });
      writeFileSync(join(cliStage, `t3-${ver}`, "client", "index.html"), `<html>${marker}</html>`, { mode: 0o644 });
      execFileSync("tar", ["-czf", join(dir, `t3-${ver}-linux-x64.tar.gz`), "-C", cliStage, `t3-${ver}`]);
      execFileSync("tar", ["-czf", join(dir, `t3-${ver}-linux-arm64.tar.gz`), "-C", cliStage, `t3-${ver}`]);
      const webStage = join(dir, "web-src");
      mkdirSync(webStage, { recursive: true });
      writeFileSync(join(webStage, "index.html"), `<html>web-${marker}</html>`, { mode: 0o644 });
      execFileSync("tar", ["-czf", join(dir, `t3-web-opengent-${ver}.tar.gz`), "-C", webStage, "index.html"]);
      rmSync(cliStage, { recursive: true, force: true });
      rmSync(webStage, { recursive: true, force: true });
    };

    const artADir = join(work, "artifact-A");
    const artBDir = join(work, "artifact-B");
    makeArchiveSet(artADir, "ARTIFACT_A");
    makeArchiveSet(artBDir, "ARTIFACT_B");
    writeFileSync(join(artADir, ".t3code-digest"), `${"9".repeat(64)}\n`);

    const dockerLog = join(work, "docker.log");
    const fakeBin = join(work, "bin");
    mkdirSync(fakeBin, { recursive: true });
    const fakeDocker = join(fakeBin, "docker");
    writeFileSync(
      fakeDocker,
      `#!/usr/bin/env bash
set -euo pipefail
echo "$*" >> ${JSON.stringify(dockerLog)}
case "$1" in
  pull)
    exit 0
    ;;
  image)
    ref="$5"
    if [[ "$ref" == *"@sha256:${digestA}" ]]; then
      printf '{"Id":"sha256:%s","RepoDigests":["registry.test/t3code@sha256:%s"],"Config":{"Labels":{"org.opengent.t3code.commit":"%s","org.opengent.t3code.recipe":"%s"}}}\n' "${"a".repeat(64)}" "${digestA}" "${rev}${"0".repeat(30)}" "${recipeOut}"
    else
      printf '{"Id":"sha256:%s","RepoDigests":["registry.test/t3code@sha256:%s"],"Config":{"Labels":{"org.opengent.t3code.commit":"%s","org.opengent.t3code.recipe":"%s"}}}\n' "${"b".repeat(64)}" "${digestB}" "${rev}${"0".repeat(30)}" "${recipeOut}"
    fi
    ;;
  create)
    if [ "$2" = "sha256:${"a".repeat(64)}" ]; then
      echo "cid-A"
    else
      echo "cid-B"
    fi
    ;;
  cp)
    src="$2"
    dst="$3"
    if [[ "$src" == cid-A:* ]]; then
      cp -R ${JSON.stringify(artADir)}/. "$dst"
    else
      cp -R ${JSON.stringify(artBDir)}/. "$dst"
    fi
    ;;
  rm)
    exit 0
    ;;
  *)
    exit 1
    ;;
esac
`,
      { mode: 0o755 },
    );

    const runFetch = (extraEnv = {}) =>
      spawnSync("bash", ["scripts/fetch-t3-runtime.sh"], {
        cwd: fakeRepo,
        env: {
          ...process.env,
          PATH: `${fakeBin}:${process.env.PATH}`,
          T3_ARTIFACT_REPO: "registry.test/t3code",
          T3_REV: rev,
          ...extraEnv,
        },
        encoding: "utf8",
      });

    // 1) Malformed T3_DIGEST fails closed.
    const bad = runFetch({ T3_DIGEST: "not-a-digest" });
    assert.notEqual(bad.status, 0, "malformed T3_DIGEST must fail closed");

    // 2) Tag :rev now points to B, but T3_DIGEST=digestA pins pull to @sha256:<digestA> and strips forged .t3code-digest.
    const first = runFetch({ T3_DIGEST: digestA });
    assert.equal(first.status, 0, first.stderr);
    const pulled = readFileSync(dockerLog, "utf8");
    assert.match(pulled, new RegExp(`pull -q registry\\.test/t3code@sha256:${digestA}`));
    assert.doesNotMatch(pulled, new RegExp(`pull -q registry\\.test/t3code:${rev}`));
    assert.equal(readFileSync(join(fakeRepo, "runtime/.build/t3-archive/.t3code-digest"), "utf8").trim(), digestA);
    const webA = execFileSync("tar", ["-xOzf", join(fakeRepo, `runtime/.build/t3-archive/t3-web-opengent-${ver}.tar.gz`), "index.html"], {
      encoding: "utf8",
    });
    assert.equal(webA, "<html>web-ARTIFACT_A</html>");

    // 3) Repeat fetch with same T3_DIGEST=digestA reuses local archive without calling docker pull.
    writeFileSync(dockerLog, "");
    const reuse = runFetch({ T3_DIGEST: digestA });
    assert.equal(reuse.status, 0, reuse.stderr);
    assert.equal(readFileSync(dockerLog, "utf8").trim(), "", "matching T3_DIGEST must reuse local archive without docker pull");

    // 4) Fetch with new T3_DIGEST=digestB refuses to reuse digestA cache and fetches B.
    const updated = runFetch({ T3_DIGEST: digestB });
    assert.equal(updated.status, 0, updated.stderr);
    assert.match(readFileSync(dockerLog, "utf8"), new RegExp(`pull -q registry\\.test/t3code@sha256:${digestB}`));
    assert.equal(readFileSync(join(fakeRepo, "runtime/.build/t3-archive/.t3code-digest"), "utf8").trim(), digestB);
    const webB = execFileSync("tar", ["-xOzf", join(fakeRepo, `runtime/.build/t3-archive/t3-web-opengent-${ver}.tar.gz`), "index.html"], {
      encoding: "utf8",
    });
    assert.equal(webB, "<html>web-ARTIFACT_B</html>");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
