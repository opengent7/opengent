import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const defaultRepoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function stripJsComments(source) {
  return source.replace(/"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\/\*[\s\S]*?\*\/|\/\/[^\n]*/g, (m) =>
    m.startsWith("/") ? "" : m,
  );
}

export function parseAuditLabelsTestContract(testSource) {
  const actionsBlockMatch = testSource.match(
    /const\s+DYNAMIC_SYSTEM_ACTIONS\s*=\s*\[([\s\S]*?)\]\s*as\s+const/,
  );
  if (!actionsBlockMatch?.[1]) {
    throw new Error("failed to parse DYNAMIC_SYSTEM_ACTIONS from auditLabels.test.ts");
  }
  const dynamicActions = [];
  for (const m of stripJsComments(actionsBlockMatch[1]).matchAll(/["']([^"']+)["']/g)) {
    if (m[1]) dynamicActions.push(m[1]);
  }
  if (dynamicActions.length === 0) {
    throw new Error("DYNAMIC_SYSTEM_ACTIONS in auditLabels.test.ts is empty");
  }

  const fnMatch = testSource.match(
    /function\s+tagToAuditResourceType\s*\([^)]*\)[^{]*\{([\s\S]*?)\n\}/,
  );
  if (!fnMatch?.[1]) {
    throw new Error("failed to parse tagToAuditResourceType from auditLabels.test.ts");
  }
  const fnBody = stripJsComments(fnMatch[1]);
  if (!/default:\s*return\s+tag\.replace\(\/s\$\/,\s*""\)\.replace\(\/-\/g,\s*"_"\)/.test(fnBody)) {
    throw new Error("tagToAuditResourceType default rule changed in auditLabels.test.ts");
  }
  const tagMap = new Map();
  for (const m of fnBody.matchAll(
    /((?:case\s+["'][^"']+["']\s*:\s*)+)return\s+["']([^"']+)["']/g,
  )) {
    const target = m[2];
    if (!target) continue;
    for (const c of m[1].matchAll(/case\s+["']([^"']+)["']\s*:/g)) {
      if (c[1]) tagMap.set(c[1], target);
    }
  }
  if (tagMap.size === 0) {
    throw new Error("tagToAuditResourceType switch cases not found in auditLabels.test.ts");
  }
  return { dynamicActions, tagMap };
}

export function collectGoAuditLiterals(dir) {
  const actions = new Set();
  const resourceTypes = new Set();
  const walk = (cur) => {
    for (const entry of readdirSync(cur, { withFileTypes: true })) {
      const full = path.join(cur, entry.name);
      if (entry.isDirectory()) {
        walk(full);
      } else if (entry.name.endsWith(".go") && !entry.name.endsWith("_test.go")) {
        const text = readFileSync(full, "utf8");
        for (const match of text.matchAll(/audit\.Entry\{[\s\S]*?\}/g)) {
          const block = match[0];
          const action = block.match(/Action:\s*"([^"]+)"/)?.[1];
          if (action) actions.add(action);
          const resourceType = block.match(/ResourceType:\s*"([^"]+)"/)?.[1];
          if (resourceType) resourceTypes.add(resourceType);
        }
      }
    }
  };
  walk(dir);
  return { actions, resourceTypes };
}

export function parseOpenApiWriteOps(specText) {
  const lines = specText.split("\n");
  let inPaths = false;
  let curMethod = "";
  let curOpId = "";
  let curTags = [];
  const opIds = [];
  const tags = new Set();

  const flush = () => {
    if (curMethod && curOpId) {
      if (["post", "put", "patch", "delete"].includes(curMethod)) {
        opIds.push(curOpId);
      }
      for (const tag of curTags) tags.add(tag);
    }
    curOpId = "";
    curTags = [];
  };

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i] ?? "";
    if (/^paths:\s*$/.test(line)) {
      inPaths = true;
      continue;
    }
    if (inPaths && /^[a-zA-Z]/.test(line)) {
      flush();
      break;
    }
    if (!inPaths) continue;
    if (/^  \/[^:]+:\s*$/.test(line)) {
      flush();
      curMethod = "";
      continue;
    }
    const methodMatch = line.match(/^    (get|post|put|patch|delete|head|options):\s*$/);
    if (methodMatch?.[1]) {
      flush();
      curMethod = methodMatch[1];
      continue;
    }
    const opMatch = line.match(/^      operationId:\s*(\S+)/);
    if (opMatch?.[1]) {
      curOpId = opMatch[1];
      continue;
    }
    const inlineTags = line.match(/^      tags:\s*\[([^\]]+)\]/);
    if (inlineTags?.[1]) {
      curTags = inlineTags[1]
        .split(",")
        .map((s) => s.trim().replace(/^["']|["']$/g, ""))
        .filter(Boolean);
      continue;
    }
    if (/^      tags:\s*$/.test(line)) {
      let j = i + 1;
      while (j < lines.length && /^        -\s+/.test(lines[j] ?? "")) {
        const tag = (lines[j] ?? "")
          .replace(/^        -\s+/, "")
          .trim()
          .replace(/^["']|["']$/g, "");
        if (tag) curTags.push(tag);
        j++;
      }
    }
  }
  flush();
  return { opIds, tags };
}

export function checkAuditLabels(
  repoRoot = defaultRepoRoot,
  { minOpIds = 200, minGoActions = 50, minGoResourceTypes = 20 } = {},
) {
  const problems = [];
  const specPath = path.join(repoRoot, "server/api/openapi.yaml");
  const serverInternalDir = path.join(repoRoot, "server/internal");
  const auditTestPath = path.join(repoRoot, "admin-web/src/features/audit/auditLabels.test.ts");
  const enPath = path.join(repoRoot, "admin-web/src/i18n/locales/en-US/audit.json");
  const zhPath = path.join(repoRoot, "admin-web/src/i18n/locales/zh-CN/audit.json");

  const { dynamicActions, tagMap } = parseAuditLabelsTestContract(
    readFileSync(auditTestPath, "utf8"),
  );
  const enAudit = JSON.parse(readFileSync(enPath, "utf8"));
  const zhAudit = JSON.parse(readFileSync(zhPath, "utf8"));
  const enActions = enAudit?.actions ?? {};
  const zhActions = zhAudit?.actions ?? {};
  const enTypes = enAudit?.resourceTypes ?? {};
  const zhTypes = zhAudit?.resourceTypes ?? {};

  const hasLabel = (dict, key) =>
    typeof dict === "object" && dict !== null && Object.hasOwn(dict, key) && Boolean(dict[key]);

  const { opIds, tags } = parseOpenApiWriteOps(readFileSync(specPath, "utf8"));
  if (opIds.length <= minOpIds) {
    problems.push(`expected >${minOpIds} OpenAPI write operationIds, found ${opIds.length}`);
  }
  for (const id of opIds) {
    if (!hasLabel(zhActions, id)) problems.push(`zh-CN/audit.json: missing OpenAPI action ${id}`);
    if (!hasLabel(enActions, id)) problems.push(`en-US/audit.json: missing OpenAPI action ${id}`);
  }

  for (const id of dynamicActions) {
    if (!hasLabel(zhActions, id))
      problems.push(`zh-CN/audit.json: missing dynamic system action ${id}`);
    if (!hasLabel(enActions, id))
      problems.push(`en-US/audit.json: missing dynamic system action ${id}`);
  }

  const tagToResourceType = (tag) => tagMap.get(tag) ?? tag.replace(/s$/, "").replace(/-/g, "_");
  for (const tag of tags) {
    const rt = tagToResourceType(tag);
    if (!hasLabel(zhTypes, rt))
      problems.push(`zh-CN/audit.json: missing tag resourceType ${rt} (tag=${tag})`);
    if (!hasLabel(enTypes, rt))
      problems.push(`en-US/audit.json: missing tag resourceType ${rt} (tag=${tag})`);
  }

  const { actions, resourceTypes } = collectGoAuditLiterals(serverInternalDir);
  if (actions.size <= minGoActions) {
    problems.push(
      `expected >${minGoActions} literal Go audit.Entry actions, found ${actions.size}`,
    );
  }
  if (resourceTypes.size <= minGoResourceTypes) {
    problems.push(
      `expected >${minGoResourceTypes} literal Go audit.Entry resourceTypes, found ${resourceTypes.size}`,
    );
  }
  for (const id of actions) {
    if (!hasLabel(zhActions, id))
      problems.push(`zh-CN/audit.json: missing Go audit.Entry action ${id}`);
    if (!hasLabel(enActions, id))
      problems.push(`en-US/audit.json: missing Go audit.Entry action ${id}`);
  }
  for (const rt of resourceTypes) {
    if (!hasLabel(zhTypes, rt))
      problems.push(`zh-CN/audit.json: missing Go audit.Entry resourceType ${rt}`);
    if (!hasLabel(enTypes, rt))
      problems.push(`en-US/audit.json: missing Go audit.Entry resourceType ${rt}`);
  }

  return {
    ok: problems.length === 0,
    problems,
    counts: {
      openApiWriteOps: opIds.length,
      dynamicActions: dynamicActions.length,
      openApiTags: tags.size,
      goActions: actions.size,
      goResourceTypes: resourceTypes.size,
    },
  };
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    const rootArgIdx = process.argv.indexOf("--root");
    let root = defaultRepoRoot;
    if (rootArgIdx >= 0) {
      if (!process.argv[rootArgIdx + 1]) {
        throw new Error("--root requires a directory path");
      }
      root = path.resolve(process.argv[rootArgIdx + 1]);
    }
    const res = checkAuditLabels(root);
    if (!res.ok) {
      console.error(
        `audit label parity check failed (${res.problems.length} issue(s)):\n  ${res.problems.join("\n  ")}`,
      );
      process.exit(1);
    }
    console.log(
      `audit labels consistent (openapi=${res.counts.openApiWriteOps}, dynamic=${res.counts.dynamicActions}, tags=${res.counts.openApiTags}, goActions=${res.counts.goActions}, goTypes=${res.counts.goResourceTypes})`,
    );
  } catch (err) {
    console.error(`audit label parity check failed: ${err?.message || String(err)}`);
    process.exit(1);
  }
}
