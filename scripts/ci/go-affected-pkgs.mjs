#!/usr/bin/env node
// Compute Go packages affected by a git diff (reverse dependency closure).
// Fails closed by printing "ALL" whenever global/toolchain/CI files change,
// git diff fails, or a changed server/ file cannot be mapped safely.
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

const args = process.argv.slice(2);
let base = "";
let mode = "race";
let pkgGraphPath = "";
let repoRoot = path.resolve(path.dirname(new URL(import.meta.url).pathname), "../..");
let changedFilesFile = "";

for (let i = 0; i < args.length; i++) {
  const a = args[i];
  if (a === "--base" && i + 1 < args.length) {
    base = args[++i];
  } else if (a === "--mode" && i + 1 < args.length) {
    mode = args[++i];
  } else if (a === "--pkg-graph" && i + 1 < args.length) {
    pkgGraphPath = args[++i];
  } else if (a === "--repo" && i + 1 < args.length) {
    repoRoot = path.resolve(args[++i]);
  } else if (a === "--changed-files-file" && i + 1 < args.length) {
    changedFilesFile = args[++i];
  } else {
    console.error(`unknown argument: ${a}`);
    process.exit(2);
  }
}

if (!["race", "lint", "test"].includes(mode)) {
  console.error(`invalid --mode: ${mode}`);
  process.exit(2);
}
if (!pkgGraphPath) {
  console.error("missing --pkg-graph <path>");
  process.exit(2);
}

const serverRoot = path.resolve(repoRoot, "server");

function parsePkgGraph(filePath) {
  const raw = fs.readFileSync(filePath, "utf8");
  const pkgByImport = new Map();
  const importByDir = new Map();
  const reverseDeps = new Map();

  for (const line of raw.split(/\r?\n/)) {
    if (!line.trim()) continue;
    const cols = line.split("\t");
    if (cols.length < 2) continue;
    const importPath = cols[0].trim();
    const dir = path.resolve(cols[1].trim());
    const imports = [];
    for (const idx of [2, 3, 4]) {
      const col = (cols[idx] || "").trim();
      if (!col) continue;
      for (const imp of col.split(",")) {
        const trimmed = imp.trim();
        if (trimmed) imports.push(trimmed);
      }
    }
    pkgByImport.set(importPath, { importPath, dir, imports });
    importByDir.set(dir, importPath);
  }

  for (const { importPath, imports } of pkgByImport.values()) {
    for (const dep of imports) {
      if (!pkgByImport.has(dep)) continue;
      let set = reverseDeps.get(dep);
      if (!set) {
        set = new Set();
        reverseDeps.set(dep, set);
      }
      set.add(importPath);
    }
  }

  return { pkgByImport, importByDir, reverseDeps };
}

function getChangedFiles() {
  if (changedFilesFile) {
    const raw = fs.readFileSync(changedFilesFile, "utf8");
    return raw
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
  }
  if (!base) {
    return null;
  }
  const runDiff = (range) =>
    execFileSync("git", ["diff", "--name-only", range], {
      cwd: repoRoot,
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    });
  try {
    const out = runDiff(`${base}...HEAD`);
    return out
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean);
  } catch {
    try {
      const out = runDiff(`${base}..HEAD`);
      return out
        .split(/\r?\n/)
        .map((s) => s.trim())
        .filter(Boolean);
    } catch {
      return null;
    }
  }
}

function isGlobalFullTrigger(relPath) {
  if (
    relPath === "Makefile" ||
    relPath === ".github/workflows/ci.yml" ||
    relPath === "server/go.mod" ||
    relPath === "server/go.sum" ||
    relPath === "sdk/go/go.mod" ||
    relPath === "sdk/go/go.sum" ||
    relPath === "server/api/openapi.yaml" ||
    relPath.startsWith("scripts/ci/") ||
    relPath.startsWith("runtime/bin/") ||
    relPath.startsWith("server/proto/")
  ) {
    return true;
  }
  if (mode === "lint" && relPath === "server/.golangci.yml") {
    return true;
  }
  return false;
}

const { pkgByImport, importByDir, reverseDeps } = parsePkgGraph(pkgGraphPath);
if (pkgByImport.size === 0) {
  console.error("empty package graph");
  process.exit(1);
}

const changedFiles = getChangedFiles();
if (changedFiles === null) {
  console.log("ALL");
  process.exit(0);
}

const directPkgs = new Set();
let sdkChanged = false;

for (const rawRel of changedFiles) {
  const rel = rawRel.replaceAll("\\", "/").replace(/^\.\//, "");
  if (isGlobalFullTrigger(rel)) {
    console.log("ALL");
    process.exit(0);
  }
  if (rel.startsWith("sdk/go/")) {
    sdkChanged = true;
    continue;
  }
  if (!rel.startsWith("server/")) {
    continue;
  }
  if (rel.endsWith(".md")) {
    continue;
  }

  const absFile = path.resolve(repoRoot, rel);
  const immediateDir = path.dirname(absFile);

  if (rel.endsWith(".go")) {
    const pkg = importByDir.get(immediateDir);
    if (!pkg) {
      // Deleted package or unindexed Go file: fail closed.
      console.log("ALL");
      process.exit(0);
    }
    directPkgs.add(pkg);
    continue;
  }

  // Non-Go asset under server/ (e.g., SQL migration, embedded locale, testdata):
  // map to the nearest enclosing Go package inside server/; fail closed if none.
  let cur = immediateDir;
  let mapped = "";
  while (cur.startsWith(serverRoot)) {
    const candidate = importByDir.get(cur);
    if (candidate) {
      mapped = candidate;
      break;
    }
    if (cur === serverRoot) break;
    const parent = path.dirname(cur);
    if (parent === cur) break;
    cur = parent;
  }
  if (!mapped) {
    console.log("ALL");
    process.exit(0);
  }
  directPkgs.add(mapped);
}

const affected = new Set(directPkgs);
if (mode === "lint") {
  // Include 1-hop direct importers because exported API/type changes in A
  // can introduce lint issues in direct callers B.
  for (const pkg of directPkgs) {
    const callers = reverseDeps.get(pkg);
    if (!callers) continue;
    for (const c of callers) {
      affected.add(c);
    }
  }
} else {
  // Full transitive reverse-dependency closure for race and test modes.
  const queue = [...directPkgs];
  while (queue.length > 0) {
    const cur = queue.shift();
    const callers = reverseDeps.get(cur);
    if (!callers) continue;
    for (const c of callers) {
      if (!affected.has(c)) {
        affected.add(c);
        queue.push(c);
      }
    }
  }
}

const sorted = [...affected].sort();
for (const imp of sorted) {
  if (mode === "lint") {
    const meta = pkgByImport.get(imp);
    const relDir = path.relative(serverRoot, meta.dir).replaceAll("\\", "/");
    console.log(relDir === "" ? "." : `./${relDir}`);
  } else {
    console.log(imp);
  }
}
if (sdkChanged) {
  console.log("SDK");
}
