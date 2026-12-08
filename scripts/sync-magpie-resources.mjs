#!/usr/bin/env node
/**
 * Syncs bundled upstream Magpie resources into OpenGent so OpenGent stays
 * cleanly aligned with Magpie upstream updates in one command:
 *
 *   node scripts/sync-magpie-resources.mjs --from /path/to/magpie
 *
 * Resources synced:
 *   1. internal/catalog/bundled/api.json.gz     -> server/internal/modelgateway/modelmeta/bundled/api.json.gz
 *   2. internal/library/market_servers.json     -> server/internal/capability/magpiemarket/bundled/market_servers.json
 *   3. internal/library/market_skills.json      -> server/internal/capability/magpiemarket/bundled/market_skills.json
 *   4. internal/library/market_claude.json      -> server/internal/capability/magpiemarket/bundled/market_claude.json
 *
 * Also reports provider preset ID diff between Magpie's internal/provider/presets.go
 * and OpenGent's server/internal/domain/model_gateway_presets.go.
 */

import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";

function sha256Hex(buf) {
  return crypto.createHash("sha256").update(buf).digest("hex");
}

const repoRoot = path.resolve(import.meta.dirname, "..");

function parseArgs(argv) {
  let from = "";
  let checkOnly = false;
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--from" && i + 1 < argv.length) {
      from = argv[++i];
    } else if (arg.startsWith("--from=")) {
      from = arg.slice("--from=".length);
    } else if (arg === "--check") {
      checkOnly = true;
    } else if (arg === "-h" || arg === "--help") {
      console.log(
        "Usage: node scripts/sync-magpie-resources.mjs --from <magpie-repo-dir> [--check]",
      );
      process.exit(0);
    }
  }
  if (!from) {
    console.error("Error: --from <magpie-repo-dir> is required.");
    process.exit(1);
  }
  return { from: path.resolve(from), checkOnly };
}

const ASSETS = [
  {
    src: "internal/catalog/bundled/api.json.gz",
    dst: "server/internal/modelgateway/modelmeta/bundled/api.json.gz",
    validate(buf) {
      const json = JSON.parse(zlib.gunzipSync(buf).toString("utf8"));
      const providers = Object.keys(json).length;
      if (providers < 10) throw new Error(`unexpected api.json provider count: ${providers}`);
      return `${providers} providers`;
    },
  },
  {
    src: "internal/library/market_servers.json",
    dst: "server/internal/capability/magpiemarket/bundled/market_servers.json",
    validate(buf) {
      const arr = JSON.parse(buf.toString("utf8"));
      if (!Array.isArray(arr) || arr.length === 0) throw new Error("empty market_servers.json");
      return `${arr.length} MCP servers`;
    },
  },
  {
    src: "internal/library/market_skills.json",
    dst: "server/internal/capability/magpiemarket/bundled/market_skills.json",
    validate(buf) {
      const arr = JSON.parse(buf.toString("utf8"));
      if (!Array.isArray(arr) || arr.length === 0) throw new Error("empty market_skills.json");
      return `${arr.length} skills`;
    },
  },
  {
    src: "internal/library/market_claude.json",
    dst: "server/internal/capability/magpiemarket/bundled/market_claude.json",
    validate(buf) {
      const obj = JSON.parse(buf.toString("utf8"));
      if (!Array.isArray(obj.plugins) || obj.plugins.length === 0) {
        throw new Error("empty market_claude.json");
      }
      return `${obj.plugins.length} plugins`;
    },
  },
];

function readGitCommit(dir) {
  try {
    return execFileSync("git", ["-C", dir, "rev-parse", "--short=12", "HEAD"], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    }).trim();
  } catch {
    return "unknown";
  }
}

function diffPresets(magpieDir) {
  const magpiePresetsPath = path.join(magpieDir, "internal/provider/presets.go");
  const opengentPresetsPath = path.join(repoRoot, "server/internal/domain/model_gateway_presets.go");
  if (!fs.existsSync(magpiePresetsPath) || !fs.existsSync(opengentPresetsPath)) return;

  const magpieText = fs.readFileSync(magpiePresetsPath, "utf8");
  const ogText = fs.readFileSync(opengentPresetsPath, "utf8");

  const magpieIDs = new Set();
  for (const m of magpieText.matchAll(/^\t\{ID:\s*"([^"]+)"/gm)) {
    magpieIDs.add(m[1]);
  }
  const ogIDs = new Set();
  for (const m of ogText.matchAll(/^\t\tID:\s*"([^"]+)"/gm)) {
    ogIDs.add(m[1]);
  }

  const missing = [...magpieIDs].filter((id) => !ogIDs.has(id)).sort();
  const extra = [...ogIDs].filter((id) => !magpieIDs.has(id)).sort();
  console.log(`\nPreset parity report (Magpie=${magpieIDs.size}, OpenGent=${ogIDs.size}):`);
  console.log(`  In Magpie only (${missing.length}): ${missing.join(", ") || "(none)"}`);
  console.log(`  In OpenGent only (${extra.length}): ${extra.join(", ") || "(none)"}`);
}

function main() {
  const { from, checkOnly } = parseArgs(process.argv.slice(2));
  const commit = readGitCommit(from);
  console.log(`Magpie source: ${from} (commit ${commit})`);

  const metaPath = path.join(repoRoot, "server/internal/capability/magpiemarket/bundled/UPSTREAM.json");
  let recordedHashes = new Map();
  if (checkOnly && fs.existsSync(metaPath)) {
    try {
      const prev = JSON.parse(fs.readFileSync(metaPath, "utf8"));
      for (const entry of prev.checksums ?? []) {
        if (entry?.path && entry?.sha256) recordedHashes.set(entry.path, entry.sha256);
      }
    } catch {
      // Ignore malformed UPSTREAM.json and report drift below.
    }
  }

  let drifted = false;
  const checksums = [];
  for (const asset of ASSETS) {
    const srcPath = path.join(from, asset.src);
    const dstPath = path.join(repoRoot, asset.dst);
    if (!fs.existsSync(srcPath)) {
      console.error(`Missing source asset: ${srcPath}`);
      process.exit(1);
    }
    const buf = fs.readFileSync(srcPath);
    const digest = sha256Hex(buf);
    const summary = asset.validate(buf);
    const existing = fs.existsSync(dstPath) ? fs.readFileSync(dstPath) : null;
    const same = existing !== null && Buffer.compare(existing, buf) === 0;
    checksums.push({ path: asset.dst, sha256: digest, bytes: buf.length });
    if (checkOnly) {
      const hashOk = recordedHashes.get(asset.dst) === digest;
      const ok = same && hashOk;
      console.log(`  [${ok ? "OK" : "DRIFT"}] ${asset.dst} (${summary}, sha256:${digest.slice(0, 12)})`);
      if (!ok) drifted = true;
      continue;
    }
    fs.mkdirSync(path.dirname(dstPath), { recursive: true });
    fs.writeFileSync(dstPath, buf);
    console.log(`  [${same ? "UNCHANGED" : "SYNCED"}] ${asset.dst} (${summary}, sha256:${digest.slice(0, 12)})`);
  }

  if (!checkOnly) {
    const meta = {
      upstream_commit: commit,
      synced_at: new Date().toISOString(),
      assets: ASSETS.map((a) => a.dst),
      checksums,
    };
    fs.writeFileSync(metaPath, JSON.stringify(meta, null, 2) + "\n");
  }

  diffPresets(from);

  if (checkOnly && drifted) {
    process.exit(2);
  }
}

main();
