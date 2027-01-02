#!/usr/bin/env node
import { readdirSync, readFileSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

// Measured per-file CPU durations (seconds) from live GitHub Actions run 53125824342 (ubuntu-latest);
// a11y.spec.ts (158.8s) split evenly into light (e2e/a11y.spec.ts) and dark (e2e/a11y-dark.spec.ts),
// and ProviderEditorSheet.test.tsx (41.6s) split into core + draftGuard suites.
export const WEB_E2E_DURATIONS = Object.freeze({
  "e2e/model-gateway.spec.ts": 101.8,
  "e2e/a11y.spec.ts": 79.4,
  "e2e/a11y-dark.spec.ts": 79.4,
  "e2e/design-system.spec.ts": 79.0,
  "e2e/machines-instances.spec.ts": 77.5,
  "e2e/shell.spec.ts": 77.5,
  "e2e/custom-images.spec.ts": 66.4,
  "e2e/resilience.spec.ts": 57.2,
  "e2e/m5-admin.spec.ts": 41.7,
  "e2e/config.spec.ts": 30.0,
  "e2e/usage.spec.ts": 28.9,
  "e2e/platform.spec.ts": 28.4,
  "e2e/capabilities.spec.ts": 28.2,
  "e2e/m5-ui2.spec.ts": 27.6,
  "e2e/governance.spec.ts": 23.7,
  "e2e/model-gateway-switches.spec.ts": 22.9,
  "e2e/users-projects.spec.ts": 21.6,
  "e2e/api-tokens.spec.ts": 20.0,
  "e2e/agent-eval.spec.ts": 17.7,
  "e2e/multi-cloud-admin.spec.ts": 17.3,
  "e2e/sandbox-target-switches.spec.ts": 15.8,
  "e2e/t3-policy-runtimes.spec.ts": 14.4,
  "e2e/model-keys.spec.ts": 12.3,
  "e2e/sandbox-switches.spec.ts": 12.1,
  "e2e/smoke.spec.ts": 11.5,
  "e2e/break-glass.spec.ts": 11.3,
  "e2e/model-gateway-subscriptions.spec.ts": 9.2,
  "e2e/relay-switches.spec.ts": 8.4,
  "e2e/visibility-switches.spec.ts": 6.4,
  "e2e/native-login.spec.ts": 2.5,
});

export const WEB_UNIT_DURATIONS = Object.freeze({
  "src/compilerBailouts.test.ts": 29.1,
  "src/features/model-gateway/components/ProviderEditorSheet.draftGuard.test.tsx": 21.1,
  "src/features/model-gateway/components/ProviderEditorSheet.test.tsx": 20.5,
  "src/features/model-gateway/components/ProviderPresetPicker.test.tsx": 20.4,
  "src/features/model-gateway/components/ExternalConnectorEditor.test.tsx": 13.4,
  "src/features/instances/components/CreateInstanceDialog.test.tsx": 12.7,
  "src/features/model-keys/components/modelKeyForm.test.tsx": 10.1,
  "src/features/machines/components/ConnectTargetWizard.test.tsx": 9.5,
  "src/features/custom-images/components/CustomImagesPage.test.tsx": 9.4,
  "src/features/custom-images/components/CreateCustomImagePage.test.tsx": 8.6,
  "src/features/capabilities/components/McpGatewayProxy.test.tsx": 8.4,
  "src/features/desktop-releases/components/DesktopReleasesSection.test.tsx": 8.3,
  "src/features/capabilities/components/McpDialog.test.tsx": 8.2,
  "src/features/platform/components/AgentCatalogPage.test.tsx": 8.1,
  "src/features/platform/components/RuntimeCliOverridesSection.test.tsx": 7.3,
  "src/features/shell/components/CommandMenu.test.tsx": 7.2,
  "src/features/platform/components/RuntimesPage.test.tsx": 7.1,
  "src/features/agents/components/TenantT3PolicySection.test.tsx": 5.9,
  "src/api/queryClient.test.ts": 5.5,
  "src/features/model-gateway/components/PolicyDialog.test.tsx": 5.5,
  "src/components/SearchPicker.test.tsx": 5.3,
  "src/features/settings/components/AlertChannelsCard.test.tsx": 5.0,
  "src/features/settings/components/SSOCard.test.tsx": 4.8,
  "src/components/LazyPanelBoundary.test.tsx": 4.6,
  "src/features/capabilities/components/SkillDialog.test.tsx": 4.5,
  "src/features/dashboard/components/DashboardPage.test.tsx": 4.4,
  "src/features/projects/components/ProjectMachinesTab.test.tsx": 4.1,
  "src/features/model-gateway/components/RouteGroupHealthPanel.test.tsx": 3.9,
  "src/features/custom-images/components/BuildScanTab.test.tsx": 3.9,
  "src/conventions.test.ts": 3.8,
  "src/features/agents/components/TenantProvidersSection.test.tsx": 3.8,
  "src/features/projects/components/ProjectScopePicker.test.tsx": 3.7,
  "src/features/custom-images/components/RevisionsTab.test.tsx": 3.5,
  "src/features/capabilities/components/VersionsSheet.test.tsx": 3.5,
  "src/features/instances/components/InstanceCapabilitiesCard.test.tsx": 3.4,
  "src/components/DataTable.test.tsx": 3.3,
  "src/features/instances/components/MigrateInstanceDialog.test.tsx": 3.3,
  "src/features/agents/components/AgentsPage.test.tsx": 3.3,
  "src/features/capabilities/components/McpDisabledToolsField.test.tsx": 3.3,
  "src/features/model-gateway/components/ReconciliationCard.test.tsx": 3.3,
  "src/features/agent-eval/components/TrialDetailSheet.test.tsx": 3.3,
});

const DEFAULT_WEIGHTS = Object.freeze({
  unit: 1.3,
  e2e: 15.0,
});

const UNIT_FILE_RE = /^(?:\[[^\]]+\]\s+)?((?:src|scripts)\/\S+\.(?:test|spec)\.[cm]?[jt]sx?)$/;
const E2E_LIST_RE = /\[[^\]]+\]\s+›\s+([^\s:]+\.(?:spec|test)\.[cm]?[jt]sx?):\d+:\d+/;
const E2E_PATH_RE = /^((?:e2e\/)?\S+\.(?:spec|test)\.[cm]?[jt]sx?)$/;

export function normalizePosixPath(p) {
  return p.replace(/\\/g, "/").replace(/^\.\//, "");
}

export function parseFileList(raw, mode) {
  if (mode !== "unit" && mode !== "e2e") {
    throw new Error(`unsupported mode: ${mode} (expected "unit" or "e2e")`);
  }
  const seen = new Set();
  for (const line of String(raw ?? "").split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    if (mode === "unit") {
      const m = UNIT_FILE_RE.exec(trimmed);
      if (m) {
        seen.add(normalizePosixPath(m[1]));
      }
      continue;
    }
    const listMatch = E2E_LIST_RE.exec(trimmed);
    if (listMatch) {
      const norm = normalizePosixPath(listMatch[1]);
      seen.add(norm.startsWith("e2e/") ? norm : `e2e/${norm}`);
      continue;
    }
    const pathMatch = E2E_PATH_RE.exec(trimmed);
    if (pathMatch) {
      const norm = normalizePosixPath(pathMatch[1]);
      seen.add(norm.startsWith("e2e/") ? norm : `e2e/${norm}`);
    }
  }
  return [...seen].sort();
}

export function discoverFiles(rootDir, mode) {
  if (mode !== "unit" && mode !== "e2e") {
    throw new Error(`unsupported mode: ${mode} (expected "unit" or "e2e")`);
  }
  const baseSubdir = mode === "unit" ? "src" : "e2e";
  const startDir = join(rootDir, baseSubdir);
  const files = [];
  const matcher = mode === "unit" ? /\.test\.tsx?$/ : /\.spec\.ts$/;

  function walk(dir) {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const full = join(dir, entry.name);
      if (entry.isDirectory()) {
        walk(full);
      } else if (entry.isFile() && matcher.test(entry.name)) {
        files.push(normalizePosixPath(relative(rootDir, full)));
      }
    }
  }

  walk(startDir);
  return files.sort();
}

export function escapePlaywrightFileRegex(filePath) {
  const norm = normalizePosixPath(filePath);
  const escaped = norm.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return `(?:^|/)${escaped}$`;
}

function groupSubstringCollisions(sortedFiles) {
  const n = sortedFiles.length;
  const parent = Array.from({ length: n }, (_, i) => i);
  const find = (x) => {
    while (parent[x] !== x) {
      parent[x] = parent[parent[x]];
      x = parent[x];
    }
    return x;
  };
  const unite = (a, b) => {
    const ra = find(a);
    const rb = find(b);
    if (ra !== rb) {
      if (ra < rb) parent[rb] = ra;
      else parent[ra] = rb;
    }
  };

  for (let i = 0; i < n; i++) {
    for (let j = i + 1; j < n; j++) {
      if (sortedFiles[j].includes(sortedFiles[i]) || sortedFiles[i].includes(sortedFiles[j])) {
        unite(i, j);
      }
    }
  }

  const groups = new Map();
  for (let i = 0; i < n; i++) {
    const root = find(i);
    if (!groups.has(root)) groups.set(root, []);
    groups.get(root).push(sortedFiles[i]);
  }
  return [...groups.values()];
}

export function assignShards(files, total, weights, defaultWeight, { groupSubstrings = false } = {}) {
  if (!Number.isInteger(total) || total < 1) {
    throw new Error(`total shards must be a positive integer, got ${total}`);
  }
  const uniqueFiles = [...new Set(files.map(normalizePosixPath))].sort();
  const rawGroups = groupSubstrings ? groupSubstringCollisions(uniqueFiles) : uniqueFiles.map((f) => [f]);

  const items = rawGroups.map((groupFiles) => {
    let weight = 0;
    for (const f of groupFiles) {
      const known = Object.prototype.hasOwnProperty.call(weights, f) ? weights[f] : defaultWeight;
      weight += Number.isFinite(known) && known > 0 ? known : defaultWeight;
    }
    return {
      key: groupFiles[0],
      files: groupFiles,
      weight,
    };
  });

  items.sort((a, b) => b.weight - a.weight || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));

  const buckets = Array.from({ length: total }, (_, idx) => ({
    index: idx,
    load: 0,
    files: [],
  }));

  for (const item of items) {
    let best = buckets[0];
    for (let i = 1; i < buckets.length; i++) {
      const cand = buckets[i];
      if (
        cand.load < best.load ||
        (cand.load === best.load && cand.files.length < best.files.length) ||
        (cand.load === best.load && cand.files.length === best.files.length && cand.index < best.index)
      ) {
        best = cand;
      }
    }
    best.files.push(...item.files);
    best.load += item.weight;
  }

  for (const bucket of buckets) {
    bucket.files.sort();
  }
  return buckets;
}

function parseArgs(argv) {
  const opts = {
    mode: "",
    shard: 0,
    total: 0,
    root: "admin-web",
    stdin: false,
    filesFrom: "",
    format: "path",
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    switch (arg) {
      case "--mode":
        opts.mode = argv[++i] ?? "";
        break;
      case "--shard":
        opts.shard = Number(argv[++i]);
        break;
      case "--total":
        opts.total = Number(argv[++i]);
        break;
      case "--root":
        opts.root = argv[++i] ?? "";
        break;
      case "--files-from":
        opts.filesFrom = argv[++i] ?? "";
        break;
      case "--format":
        opts.format = argv[++i] ?? "";
        break;
      case "--stdin":
        opts.stdin = true;
        break;
      default:
        throw new Error(`unknown argument: ${arg}`);
    }
  }
  if (opts.mode !== "unit" && opts.mode !== "e2e") {
    throw new Error(`--mode must be "unit" or "e2e", got ${JSON.stringify(opts.mode)}`);
  }
  if (!Number.isInteger(opts.total) || opts.total < 1) {
    throw new Error(`--total must be a positive integer, got ${opts.total}`);
  }
  if (!Number.isInteger(opts.shard) || opts.shard < 1 || opts.shard > opts.total) {
    throw new Error(`--shard must be in 1..${opts.total}, got ${opts.shard}`);
  }
  if (opts.format !== "path" && opts.format !== "playwright-regex") {
    throw new Error(`--format must be "path" or "playwright-regex", got ${JSON.stringify(opts.format)}`);
  }
  return opts;
}

function main() {
  const opts = parseArgs(process.argv.slice(2));
  let files;
  if (opts.stdin) {
    files = parseFileList(readFileSync(0, "utf8"), opts.mode);
  } else if (opts.filesFrom) {
    files = parseFileList(readFileSync(opts.filesFrom, "utf8"), opts.mode);
  } else {
    files = discoverFiles(resolve(opts.root), opts.mode);
  }

  if (files.length === 0) {
    throw new Error(`no ${opts.mode} test files discovered; refusing to pass an empty suite`);
  }

  const weights = opts.mode === "unit" ? WEB_UNIT_DURATIONS : WEB_E2E_DURATIONS;
  const defaultWeight = DEFAULT_WEIGHTS[opts.mode];
  const buckets = assignShards(files, opts.total, weights, defaultWeight, {
    groupSubstrings: opts.mode === "unit",
  });
  const selected = buckets[opts.shard - 1];
  const loads = buckets.map((b) => b.load);
  const minLoad = Math.min(...loads);
  const maxLoad = Math.max(...loads);
  process.stderr.write(
    `web-shard: mode=${opts.mode} shard=${opts.shard}/${opts.total} files=${selected.files.length}/${files.length} ` +
      `est=${selected.load.toFixed(1)}s (min=${minLoad.toFixed(1)}s max=${maxLoad.toFixed(1)}s)\n`,
  );

  for (const f of selected.files) {
    const out = opts.format === "playwright-regex" ? escapePlaywrightFileRegex(f) : f;
    process.stdout.write(`${out}\n`);
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main();
  } catch (err) {
    process.stderr.write(`web-shard error: ${err instanceof Error ? err.message : String(err)}\n`);
    process.exit(1);
  }
}
