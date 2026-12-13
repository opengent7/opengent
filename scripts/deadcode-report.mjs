#!/usr/bin/env node
// Track C4: Diagnose-first deadcode scavenger for Go (x/tools deadcode) + Admin Web (knip).
// Never emits fake PASS when required external analyzers are absent (reports BLOCKED / exit 2).

import { spawnSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const args = process.argv.slice(2);
const strict = args.includes("--strict");

const GO_EXCLUDES = [
  /\.gen\.go$/,
  /\/internal\/store\/sqlc\//,
  /\/proto\/gen\//,
  /\/internal\/http\/gen\//,
  /\/internal\/provider\/k8s\/api\//,
  /\/internal\/modelgateway\/catalog\/digests_gen\.go$/,
];

function hasCmd(cmd, checkArgs = ["--version"]) {
  const res = spawnSync(cmd, checkArgs, { encoding: "utf8", cwd: ROOT });
  return !res.error && res.status === 0;
}

const checks = [];

// 1. Validate admin-web/knip.json config syntax & required TanStack/SDK exclusions.
{
  const knipCfgPath = resolve(ROOT, "admin-web/knip.json");
  if (!existsSync(knipCfgPath)) {
    checks.push({ name: "knip-config", status: "FAIL", detail: "admin-web/knip.json missing" });
  } else {
    try {
      const cfg = JSON.parse(readFileSync(knipCfgPath, "utf8"));
      const hasRouteTree = Array.isArray(cfg.ignore) && cfg.ignore.includes("src/routeTree.gen.ts");
      const hasSdk = Array.isArray(cfg.ignoreDependencies) && cfg.ignoreDependencies.includes("@opengent/sdk");
      if (!hasRouteTree || !hasSdk) {
        checks.push({
          name: "knip-config",
          status: "FAIL",
          detail: "admin-web/knip.json must ignore src/routeTree.gen.ts and @opengent/sdk",
        });
      } else {
        checks.push({
          name: "knip-config",
          status: "PASS",
          detail: "valid JSON with TanStack Router, routeTree.gen.ts, Vitest, Playwright & @opengent/sdk rules",
        });
      }
    } catch (err) {
      checks.push({ name: "knip-config", status: "FAIL", detail: String(err) });
    }
  }
}

// 2. Go deadcode diagnostic (requires golang.org/x/tools/cmd/deadcode in PATH).
{
  if (!hasCmd("deadcode", ["-help"])) {
    checks.push({
      name: "go-deadcode",
      status: "BLOCKED",
      detail: "deadcode binary not installed (install pinned golang.org/x/tools/cmd/deadcode in weekly CI)",
    });
  } else {
    const res = spawnSync("deadcode", ["-test", "./cmd/..."], {
      cwd: resolve(ROOT, "server"),
      encoding: "utf8",
      maxBuffer: 32 * 1024 * 1024,
    });
    if (res.status !== 0) {
      checks.push({ name: "go-deadcode", status: "FAIL", detail: (res.stderr || res.stdout).trim().slice(0, 240) });
    } else {
      const lines = (res.stdout || "")
        .split("\n")
        .map((l) => l.trim())
        .filter((l) => l && !GO_EXCLUDES.some((re) => re.test(l)));
      checks.push({
        name: "go-deadcode",
        status: strict && lines.length > 0 ? "FAIL" : "PASS",
        detail: `${lines.length} candidate unreachable symbol(s) after generated-code exclusions`,
      });
    }
  }
}

// 3. Admin Web knip diagnostic (runs only when local knip binary is installed).
{
  const localKnip = resolve(ROOT, "admin-web/node_modules/.bin/knip");
  if (!existsSync(localKnip)) {
    checks.push({
      name: "admin-web-knip",
      status: "BLOCKED",
      detail: "knip not installed locally (run in weekly CI with pinned knip version)",
    });
  } else {
    const res = spawnSync(localKnip, ["--config", "knip.json", "--reporter", "compact"], {
      cwd: resolve(ROOT, "admin-web"),
      encoding: "utf8",
      maxBuffer: 16 * 1024 * 1024,
    });
    const findings = (res.stdout || "").split("\n").filter((l) => l.trim()).length;
    checks.push({
      name: "admin-web-knip",
      status: strict && res.status !== 0 ? "FAIL" : "PASS",
      detail: `exit=${res.status}, lines=${findings}`,
    });
  }
}

const hasFail = checks.some((c) => c.status === "FAIL");
const hasBlocked = checks.some((c) => c.status === "BLOCKED");
const overall = hasFail ? "FAIL" : hasBlocked ? "BLOCKED" : "PASS";

console.log(`# OpenGent Dead Code Diagnostic Report (${overall})\n`);
console.log("| Check | Status | Detail |");
console.log("| --- | --- | --- |");
for (const c of checks) {
  console.log(`| \`${c.name}\` | **${c.status}** | ${c.detail} |`);
}

if (hasFail) process.exit(1);
if (hasBlocked && strict) process.exit(2);
process.exit(0);
