import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const defaultRepoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

export const DYNAMIC_SYSTEM_ACTIONS = Object.freeze([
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
  "clearStaleRuntimeRolloutInstance",
  "reconcileRuntimeRolloutInstance",
  "skipIncompatibleRuntimeRolloutInstance",
  "scheduleRuntimeRolloutInstance",
  "rolloutRestartInstance",
  "refreshTokenReuse",
  "bootstrapSuperAdmin",
  "getRuntimeRollout",
  "listRuntimeRollouts",
  "setDefaultRuntime",
]);

export const TAG_TO_AUDIT_RESOURCE_TYPE = Object.freeze({
  domains: "tenant_domain",
  me: "user",
  capabilities: "capability",
  "lifecycle-policies": "lifecycle_policy",
  "model-gateway-policies": "model_gateway_policy",
  "break-glass": "break_glass",
  "instance-classes": "instance_class",
  egress: "egress_rule",
});

export function tagToAuditResourceType(tag) {
  if (Object.hasOwn(TAG_TO_AUDIT_RESOURCE_TYPE, tag)) {
    return TAG_TO_AUDIT_RESOURCE_TYPE[tag];
  }
  return tag.replace(/s$/, "").replace(/-/g, "_");
}

function stripYamlInlineComment(line) {
  let quote = null;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote === "'") {
      if (ch === "'") {
        if (line[i + 1] === "'") {
          i++;
        } else {
          quote = null;
        }
      }
      continue;
    }
    if (quote === '"') {
      if (ch === "\\") {
        i++;
        continue;
      }
      if (ch === '"') {
        quote = null;
      }
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      continue;
    }
    if (ch === "#" && (i === 0 || line[i - 1] === " " || line[i - 1] === "\t")) {
      return line.slice(0, i);
    }
  }
  return line;
}

function unquoteYamlScalar(raw) {
  const s = raw.trim();
  if (s.length >= 2 && s[0] === "'" && s[s.length - 1] === "'") {
    return s.slice(1, -1).replaceAll("''", "'");
  }
  if (s.length >= 2 && s[0] === '"' && s[s.length - 1] === '"') {
    try {
      return JSON.parse(s);
    } catch {
      return s.slice(1, -1);
    }
  }
  return s;
}

export function parseOpenApiWriteOps(specText) {
  const lines = specText.replace(/\r\n/g, "\n").split("\n");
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
    const rawLine = lines[i] ?? "";
    const line = stripYamlInlineComment(rawLine).trimEnd();
    if (!line.trim()) continue;
    if (/^paths:\s*$/.test(line)) {
      inPaths = true;
      continue;
    }
    if (inPaths && /^[a-zA-Z]/.test(line)) {
      flush();
      break;
    }
    if (!inPaths) continue;
    if (/^  (?:\/[^:]+|["']\/[^"']+["']):\s*$/.test(line)) {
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
    const opMatch = line.match(/^      operationId:\s*(.+)$/);
    if (opMatch?.[1]) {
      curOpId = unquoteYamlScalar(opMatch[1]);
      continue;
    }
    const inlineTags = line.match(/^      tags:\s*\[([^\]]*)\]\s*$/);
    if (inlineTags) {
      curTags = inlineTags[1]
        .split(",")
        .map((s) => unquoteYamlScalar(s))
        .filter(Boolean);
      continue;
    }
    if (/^      tags:\s*$/.test(line)) {
      let j = i + 1;
      while (j < lines.length) {
        const tagLine = stripYamlInlineComment(lines[j] ?? "").trimEnd();
        if (!tagLine.trim()) {
          j++;
          continue;
        }
        if (!/^        -\s+/.test(tagLine)) break;
        const tag = unquoteYamlScalar(tagLine.replace(/^        -\s+/, ""));
        if (tag) curTags.push(tag);
        j++;
      }
      i = j - 1;
    }
  }
  flush();
  return { opIds, tags };
}

const GO_IDENT_START_RE = /^[\p{L}_]$/u;
const GO_IDENT_CONT_RE = /^[\p{L}\p{Nd}_]$/u;

function isAsciiGoIdentStart(code) {
  return (code >= 65 && code <= 90) || (code >= 97 && code <= 122) || code === 95;
}

function isAsciiGoIdentCont(code) {
  return isAsciiGoIdentStart(code) || (code >= 48 && code <= 57);
}

function decodeGoInterpretedString(src, start) {
  let out = "";
  let i = start + 1;
  while (i < src.length) {
    const ch = src[i];
    if (ch === '"') {
      return { value: out, next: i + 1, ok: true };
    }
    if (ch === "\n") {
      return { value: "", next: i, ok: false };
    }
    if (ch === "\\") {
      i++;
      if (i >= src.length) return { value: "", next: i, ok: false };
      const esc = src[i];
      switch (esc) {
        case "a":
          out += "\x07";
          i++;
          break;
        case "b":
          out += "\b";
          i++;
          break;
        case "f":
          out += "\f";
          i++;
          break;
        case "n":
          out += "\n";
          i++;
          break;
        case "r":
          out += "\r";
          i++;
          break;
        case "t":
          out += "\t";
          i++;
          break;
        case "v":
          out += "\v";
          i++;
          break;
        case "\\":
          out += "\\";
          i++;
          break;
        case '"':
          out += '"';
          i++;
          break;
        case "x":
          if (i + 2 < src.length && /^[0-9a-fA-F]{2}$/.test(src.slice(i + 1, i + 3))) {
            out += String.fromCodePoint(Number.parseInt(src.slice(i + 1, i + 3), 16));
            i += 3;
          } else {
            return { value: "", next: i, ok: false };
          }
          break;
        case "u":
          if (i + 4 < src.length && /^[0-9a-fA-F]{4}$/.test(src.slice(i + 1, i + 5))) {
            out += String.fromCodePoint(Number.parseInt(src.slice(i + 1, i + 5), 16));
            i += 5;
          } else {
            return { value: "", next: i, ok: false };
          }
          break;
        case "U":
          if (i + 8 < src.length && /^[0-9a-fA-F]{8}$/.test(src.slice(i + 1, i + 9))) {
            const cp = Number.parseInt(src.slice(i + 1, i + 9), 16);
            if (cp > 0x10ffff) return { value: "", next: i, ok: false };
            out += String.fromCodePoint(cp);
            i += 9;
          } else {
            return { value: "", next: i, ok: false };
          }
          break;
        default:
          if (/^[0-7]{3}$/.test(src.slice(i, i + 3))) {
            const val = Number.parseInt(src.slice(i, i + 3), 8);
            if (val > 255) return { value: "", next: i, ok: false };
            out += String.fromCodePoint(val);
            i += 3;
          } else {
            out += esc;
            i++;
          }
          break;
      }
      continue;
    }
    out += ch;
    i++;
  }
  return { value: "", next: src.length, ok: false };
}

function tokenizeGoSource(src) {
  const tokens = [];
  const n = src.length;
  let i = src.startsWith("\ufeff") ? 1 : 0;

  while (i < n) {
    const ch = src[i];
    if (ch === " " || ch === "\t" || ch === "\r" || ch === "\n") {
      i++;
      continue;
    }
    if (ch === "/" && src[i + 1] === "/") {
      i += 2;
      while (i < n && src[i] !== "\n") i++;
      continue;
    }
    if (ch === "/" && src[i + 1] === "*") {
      const end = src.indexOf("*/", i + 2);
      if (end < 0) break;
      i = end + 2;
      continue;
    }
    if (ch === "`") {
      const end = src.indexOf("`", i + 1);
      if (end < 0) break;
      tokens.push({ type: "string", value: src.slice(i + 1, end).replace(/\r/g, "") });
      i = end + 1;
      continue;
    }
    if (ch === '"') {
      const decoded = decodeGoInterpretedString(src, i);
      if (!decoded.ok) {
        i = decoded.next + 1;
        continue;
      }
      tokens.push({ type: "string", value: decoded.value });
      i = decoded.next;
      continue;
    }
    if (ch === "'") {
      i++;
      while (i < n && src[i] !== "'" && src[i] !== "\n") {
        if (src[i] === "\\") i += 2;
        else i++;
      }
      if (i < n && src[i] === "'") i++;
      tokens.push({ type: "other", value: "'" });
      continue;
    }
    if (
      ch === "{" ||
      ch === "}" ||
      ch === "." ||
      ch === ":" ||
      ch === "," ||
      ch === "(" ||
      ch === ")"
    ) {
      tokens.push({ type: "punct", value: ch });
      i++;
      continue;
    }
    const code = src.charCodeAt(i);
    if (code < 128) {
      if (isAsciiGoIdentStart(code)) {
        const start = i;
        i++;
        while (i < n) {
          const nextCode = src.charCodeAt(i);
          if (nextCode < 128) {
            if (!isAsciiGoIdentCont(nextCode)) break;
            i++;
          } else {
            const nextCp = src.codePointAt(i);
            const nextStr = String.fromCodePoint(nextCp);
            if (!GO_IDENT_CONT_RE.test(nextStr)) break;
            i += nextStr.length;
          }
        }
        tokens.push({ type: "ident", value: src.slice(start, i) });
        continue;
      }
      tokens.push({ type: "other", value: ch });
      i++;
      continue;
    }
    const cp = src.codePointAt(i);
    const charStr = String.fromCodePoint(cp);
    if (GO_IDENT_START_RE.test(charStr)) {
      const start = i;
      i += charStr.length;
      while (i < n) {
        const nextCode = src.charCodeAt(i);
        if (nextCode < 128) {
          if (!isAsciiGoIdentCont(nextCode)) break;
          i++;
        } else {
          const nextCp = src.codePointAt(i);
          const nextStr = String.fromCodePoint(nextCp);
          if (!GO_IDENT_CONT_RE.test(nextStr)) break;
          i += nextStr.length;
        }
      }
      tokens.push({ type: "ident", value: src.slice(start, i) });
      continue;
    }
    tokens.push({ type: "other", value: charStr });
    i += charStr.length;
  }
  return tokens;
}

export function collectGoAuditLiteralsFromSource(source) {
  const actions = new Set();
  const resourceTypes = new Set();
  if (!source.includes("audit") || !source.includes("Entry")) {
    return { actions, resourceTypes };
  }
  const tokens = tokenizeGoSource(source);
  for (let i = 0; i + 3 < tokens.length; i++) {
    const prev = i > 0 ? tokens[i - 1] : null;
    if (prev?.type === "punct" && prev.value === ".") {
      continue;
    }
    if (
      tokens[i].type === "ident" &&
      tokens[i].value === "audit" &&
      tokens[i + 1].type === "punct" &&
      tokens[i + 1].value === "." &&
      tokens[i + 2].type === "ident" &&
      tokens[i + 2].value === "Entry" &&
      tokens[i + 3].type === "punct" &&
      tokens[i + 3].value === "{"
    ) {
      const openBraceIdx = i + 3;
      let depth = 1;
      let j = openBraceIdx + 1;
      while (j < tokens.length && depth > 0) {
        const tok = tokens[j];
        if (tok.type === "punct" && tok.value === "{") {
          depth++;
          j++;
          continue;
        }
        if (tok.type === "punct" && tok.value === "}") {
          depth--;
          j++;
          continue;
        }
        if (
          depth === 1 &&
          tok.type === "ident" &&
          (tok.value === "Action" || tok.value === "ResourceType") &&
          j + 2 < tokens.length &&
          tokens[j + 1].type === "punct" &&
          tokens[j + 1].value === ":" &&
          tokens[j + 2].type === "string"
        ) {
          const val = tokens[j + 2].value;
          if (val) {
            if (tok.value === "Action") actions.add(val);
            else resourceTypes.add(val);
          }
          j += 3;
          continue;
        }
        j++;
      }
      i = openBraceIdx;
    }
  }
  return { actions, resourceTypes };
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
        const found = collectGoAuditLiteralsFromSource(readFileSync(full, "utf8"));
        for (const a of found.actions) actions.add(a);
        for (const rt of found.resourceTypes) resourceTypes.add(rt);
      }
    }
  };
  walk(dir);
  return { actions, resourceTypes };
}

export function checkAuditLabels(
  repoRoot = defaultRepoRoot,
  { minOpIds = 200, minGoActions = 50, minGoResourceTypes = 20 } = {},
) {
  const problems = [];
  const specPath = path.join(repoRoot, "server/api/openapi.yaml");
  const serverInternalDir = path.join(repoRoot, "server/internal");
  const enPath = path.join(repoRoot, "admin-web/src/i18n/locales/en-US/audit.json");
  const zhPath = path.join(repoRoot, "admin-web/src/i18n/locales/zh-CN/audit.json");

  const enAudit = JSON.parse(readFileSync(enPath, "utf8"));
  const zhAudit = JSON.parse(readFileSync(zhPath, "utf8"));
  const enActions = enAudit?.actions ?? {};
  const zhActions = zhAudit?.actions ?? {};
  const enTypes = enAudit?.resourceTypes ?? {};
  const zhTypes = zhAudit?.resourceTypes ?? {};

  const hasLabel = (dict, key) =>
    typeof dict === "object" &&
    dict !== null &&
    Object.hasOwn(dict, key) &&
    typeof dict[key] === "string" &&
    dict[key].trim() !== "";

  const { opIds, tags } = parseOpenApiWriteOps(readFileSync(specPath, "utf8"));
  if (opIds.length <= minOpIds) {
    problems.push(`expected >${minOpIds} OpenAPI write operationIds, found ${opIds.length}`);
  }
  for (const id of opIds) {
    if (!hasLabel(zhActions, id)) problems.push(`zh-CN/audit.json: missing OpenAPI action ${id}`);
    if (!hasLabel(enActions, id)) problems.push(`en-US/audit.json: missing OpenAPI action ${id}`);
  }

  for (const id of DYNAMIC_SYSTEM_ACTIONS) {
    if (!hasLabel(zhActions, id))
      problems.push(`zh-CN/audit.json: missing dynamic system action ${id}`);
    if (!hasLabel(enActions, id))
      problems.push(`en-US/audit.json: missing dynamic system action ${id}`);
  }

  for (const tag of tags) {
    const rt = tagToAuditResourceType(tag);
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
      dynamicActions: DYNAMIC_SYSTEM_ACTIONS.length,
      openApiTags: tags.size,
      goActions: actions.size,
      goResourceTypes: resourceTypes.size,
    },
  };
}
