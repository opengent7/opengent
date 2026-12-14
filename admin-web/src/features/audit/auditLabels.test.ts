import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vite-plus/test";

import enAudit from "~/i18n/locales/en-US/audit.json";
import zhAudit from "~/i18n/locales/zh-CN/audit.json";

const SPEC_PATH = path.resolve(import.meta.dirname, "../../../../server/api/openapi.yaml");
const SERVER_INTERNAL_DIR = path.resolve(import.meta.dirname, "../../../../server/internal");

function collectGoAuditLiterals(dir: string): { actions: Set<string>; resourceTypes: Set<string> } {
  const actions = new Set<string>();
  const resourceTypes = new Set<string>();
  const walk = (cur: string) => {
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

function parseOpenApiWriteOps(specText: string): { opIds: string[]; tags: Set<string> } {
  const lines = specText.split("\n");
  let inPaths = false;
  let curMethod = "";
  let curOpId = "";
  let curTags: string[] = [];
  const opIds: string[] = [];
  const tags = new Set<string>();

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

// Mirrors server/internal/http/operations.go auditResourceType tag fallback.
function tagToAuditResourceType(tag: string): string {
  switch (tag) {
    case "domains":
      return "tenant_domain";
    case "me":
      return "user";
    case "capabilities":
      return "capability";
    case "lifecycle-policies":
      return "lifecycle_policy";
    case "model-gateway-policies":
      return "model_gateway_policy";
    case "break-glass":
      return "break_glass";
    case "instance-classes":
      return "instance_class";
    case "egress":
      return "egress_rule";
    default:
      return tag.replace(/s$/, "").replace(/-/g, "_");
  }
}

// System / dynamically built audit actions recorded outside HTTP write operationIds.
const DYNAMIC_SYSTEM_ACTIONS = [
  "agentArtifactFailed",
  "agentArtifactReady",
  "autoPauseRuntimeRollout",
  "completeRuntimeRollout",
  "expireBreakGlassGrant",
  "timeoutBreakGlassGrant",
  "nodeFirewallFailed",
  "nodeFirewallRecovered",
  "oidcLogin",
  "signRelayCertificate",
  "renewRelayCertificate",
  "waitRuntimeRolloutImage",
  "scheduleRuntimeRolloutInstance",
  "rolloutRestartInstance",
  "refreshTokenReuse",
  "bootstrapSuperAdmin",
  "getRuntimeRollout",
  "listRuntimeRollouts",
  "setDefaultRuntime",
] as const;

describe("audit i18n label completeness", () => {
  const { opIds, tags } = parseOpenApiWriteOps(readFileSync(SPEC_PATH, "utf8"));

  it("defines labels for every OpenAPI write operationId in zh-CN and en-US", () => {
    expect(opIds.length).toBeGreaterThan(200);
    const zhActions = zhAudit.actions as Record<string, string>;
    const enActions = enAudit.actions as Record<string, string>;
    const missingZh = opIds.filter((id) => !zhActions[id]);
    const missingEn = opIds.filter((id) => !enActions[id]);
    expect(missingZh).toEqual([]);
    expect(missingEn).toEqual([]);
  });

  it("defines labels for dynamic backend/system audit actions in zh-CN and en-US", () => {
    const zhActions = zhAudit.actions as Record<string, string>;
    const enActions = enAudit.actions as Record<string, string>;
    const missingZh = DYNAMIC_SYSTEM_ACTIONS.filter((id) => !zhActions[id]);
    const missingEn = DYNAMIC_SYSTEM_ACTIONS.filter((id) => !enActions[id]);
    expect(missingZh).toEqual([]);
    expect(missingEn).toEqual([]);
  });

  it("defines labels for every OpenAPI tag-derived audit resource type in zh-CN and en-US", () => {
    const zhTypes = zhAudit.resourceTypes as Record<string, string>;
    const enTypes = enAudit.resourceTypes as Record<string, string>;
    const resourceTypes = [...tags].map(tagToAuditResourceType);
    const missingZh = resourceTypes.filter((rt) => !zhTypes[rt]);
    const missingEn = resourceTypes.filter((rt) => !enTypes[rt]);
    expect(missingZh).toEqual([]);
    expect(missingEn).toEqual([]);
  });

  it("defines labels for every literal audit.Entry Action and ResourceType in server/internal", () => {
    const { actions, resourceTypes } = collectGoAuditLiterals(SERVER_INTERNAL_DIR);
    expect(actions.size).toBeGreaterThan(50);
    expect(resourceTypes.size).toBeGreaterThan(20);
    const zhActions = zhAudit.actions as Record<string, string>;
    const enActions = enAudit.actions as Record<string, string>;
    const zhTypes = zhAudit.resourceTypes as Record<string, string>;
    const enTypes = enAudit.resourceTypes as Record<string, string>;
    expect([...actions].filter((id) => !zhActions[id])).toEqual([]);
    expect([...actions].filter((id) => !enActions[id])).toEqual([]);
    expect([...resourceTypes].filter((rt) => !zhTypes[rt])).toEqual([]);
    expect([...resourceTypes].filter((rt) => !enTypes[rt])).toEqual([]);
  });
});
