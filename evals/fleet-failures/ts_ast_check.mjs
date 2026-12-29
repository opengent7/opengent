#!/usr/bin/env node
import fs from "node:fs";
import { stripTypeScriptTypes } from "node:module";
import vm from "node:vm";

function readStrictUtf8(filePath) {
  const buf = fs.readFileSync(filePath);
  const decoder = new TextDecoder("utf-8", { fatal: true });
  return decoder.decode(buf);
}

// Tokenizer that completely strips // and /* */ comments while preserving strings,
// templates, identifiers, and punctuation so comments can NEVER bypass checks.
function tokenize(source) {
  const tokens = [];
  let i = 0;
  const n = source.length;
  while (i < n) {
    const ch = source[i];
    const next = source[i + 1];
    if (ch === " " || ch === "\t" || ch === "\r" || ch === "\n") {
      i++;
      continue;
    }
    if (ch === "/" && next === "/") {
      i += 2;
      while (i < n && source[i] !== "\n") i++;
      continue;
    }
    if (ch === "/" && next === "*") {
      i += 2;
      while (i + 1 < n && !(source[i] === "*" && source[i + 1] === "/")) i++;
      i = Math.min(n, i + 2);
      continue;
    }
    if (ch === "'" || ch === '"' || ch === "`") {
      const q = ch;
      const start = i;
      i++;
      let val = "";
      while (i < n && source[i] !== q) {
        if (source[i] === "\\" && i + 1 < n) {
          val += source[i + 1];
          i += 2;
          continue;
        }
        val += source[i];
        i++;
      }
      if (i < n) i++;
      tokens.push({ type: "string", value: val, raw: source.slice(start, i), quote: q });
      continue;
    }
    if (/[A-Za-z_$]/.test(ch)) {
      const start = i;
      i++;
      while (i < n && /[A-Za-z0-9_$]/.test(source[i])) i++;
      tokens.push({ type: "ident", value: source.slice(start, i) });
      continue;
    }
    if (/[0-9]/.test(ch)) {
      const start = i;
      i++;
      while (i < n && /[0-9a-zA-Z._]/.test(source[i])) i++;
      tokens.push({ type: "number", value: source.slice(start, i) });
      continue;
    }
    tokens.push({ type: "punct", value: ch });
    i++;
  }
  return tokens;
}

function stripComments(source) {
  let out = "";
  let i = 0;
  let quote = null;
  while (i < source.length) {
    const ch = source[i];
    const next = source[i + 1];
    if (quote) {
      out += ch;
      if (ch === "\\" && i + 1 < source.length) {
        out += next;
        i += 2;
        continue;
      }
      if (ch === quote) quote = null;
      i++;
      continue;
    }
    if (ch === "'" || ch === '"' || ch === "`") {
      quote = ch;
      out += ch;
      i++;
      continue;
    }
    if (ch === "/" && next === "/") {
      i += 2;
      while (i < source.length && source[i] !== "\n") i++;
      continue;
    }
    if (ch === "/" && next === "*") {
      i += 2;
      while (i + 1 < source.length && !(source[i] === "*" && source[i + 1] === "/")) i++;
      i += 2;
      out += " ";
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

function findMatching(tokens, startIdx, openP, closeP) {
  let depth = 0;
  for (let i = startIdx; i < tokens.length; i++) {
    const t = tokens[i];
    if (t.type === "punct" && t.value === openP) depth++;
    else if (t.type === "punct" && t.value === closeP) {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

function checkBalancedDelimiters(tokens) {
  const stack = [];
  const pairs = { ")": "(", "}": "{", "]": "[" };
  for (const t of tokens) {
    if (t.type !== "punct") continue;
    if (t.value === "(" || t.value === "{" || t.value === "[") {
      stack.push(t.value);
    } else if (pairs[t.value]) {
      if (stack.length === 0 || stack[stack.length - 1] !== pairs[t.value]) {
        return false;
      }
      stack.pop();
    }
  }
  return stack.length === 0;
}

// Split a top-level object literal slice `[start+1 .. end-1]` into `{ key, valueTokens }` entries.
function parseObjectProperties(tokens, openBraceIdx, closeBraceIdx) {
  const props = [];
  let i = openBraceIdx + 1;
  let depth = 0;
  while (i < closeBraceIdx) {
    // Skip leading commas
    while (i < closeBraceIdx && tokens[i].type === "punct" && tokens[i].value === ",") i++;
    if (i >= closeBraceIdx) break;

    // Spread `...expr`
    if (
      i + 2 < closeBraceIdx &&
      tokens[i].type === "punct" &&
      tokens[i].value === "." &&
      tokens[i + 1].type === "punct" &&
      tokens[i + 1].value === "." &&
      tokens[i + 2].type === "punct" &&
      tokens[i + 2].value === "."
    ) {
      const start = i + 3;
      let j = start;
      depth = 0;
      while (j < closeBraceIdx) {
        const tj = tokens[j];
        if (tj.type === "punct" && (tj.value === "(" || tj.value === "{" || tj.value === "[")) depth++;
        else if (tj.type === "punct" && (tj.value === ")" || tj.value === "}" || tj.value === "]")) depth--;
        else if (depth === 0 && tj.type === "punct" && tj.value === ",") break;
        j++;
      }
      props.push({ spread: true, key: null, valueTokens: tokens.slice(start, j) });
      i = j + 1;
      continue;
    }

    const keyTok = tokens[i];
    if (keyTok.type !== "ident" && keyTok.type !== "string") {
      i++;
      continue;
    }
    const key = keyTok.value;
    let j = i + 1;
    // Method shorthand `mutationFn(...) { ... }`
    if (j < closeBraceIdx && tokens[j].type === "punct" && tokens[j].value === "(") {
      const pEnd = findMatching(tokens, j, "(", ")");
      if (pEnd < 0 || pEnd > closeBraceIdx) break;
      let k = pEnd + 1;
      while (k < closeBraceIdx && !(tokens[k].type === "punct" && tokens[k].value === "{")) k++;
      if (k >= closeBraceIdx) break;
      const bEnd = findMatching(tokens, k, "{", "}");
      if (bEnd < 0 || bEnd > closeBraceIdx) break;
      props.push({ spread: false, key, valueTokens: tokens.slice(j, bEnd + 1) });
      i = bEnd + 1;
      continue;
    }
    // Property assignment `key: value`
    if (j < closeBraceIdx && tokens[j].type === "punct" && tokens[j].value === ":") {
      const valStart = j + 1;
      let k = valStart;
      depth = 0;
      while (k < closeBraceIdx) {
        const tk = tokens[k];
        if (tk.type === "punct" && (tk.value === "(" || tk.value === "{" || tk.value === "[")) depth++;
        else if (tk.type === "punct" && (tk.value === ")" || tk.value === "}" || tk.value === "]")) depth--;
        else if (depth === 0 && tk.type === "punct" && tk.value === ",") break;
        k++;
      }
      props.push({ spread: false, key, valueTokens: tokens.slice(valStart, k) });
      i = k + 1;
      continue;
    }
    // Shorthand property `headers,` or `headers }`
    if (j >= closeBraceIdx || (tokens[j].type === "punct" && tokens[j].value === ",")) {
      props.push({ spread: false, key, valueTokens: [keyTok] });
      i = j + 1;
      continue;
    }
    i++;
  }
  return props;
}

// Exact restricted Tailwind palette regex from admin-web/src/conventions.test.ts:148
const RAW_TAILWIND_PALETTE_RE =
  /\b(?:text|bg|border|ring|fill|stroke|from|to|via|outline|divide|shadow|accent|placeholder)-(?:(?:red|green|emerald|amber|yellow|blue|indigo|purple|pink|orange|teal|cyan|lime|rose|violet|fuchsia|sky|slate|gray|zinc|neutral|stone)-\d{2,3}|\[#[0-9a-fA-F]{3,8}\])/;

function checkAdminWebConventions(req) {
  const failures = [];
  const filePath = req.paths.component;
  let source;
  try {
    source = readStrictUtf8(filePath);
  } catch (err) {
    return { passed: false, failures: [`read component: ${err.message}`] };
  }

  const code = stripComments(source);
  const tokens = tokenize(source);
  if (!checkBalancedDelimiters(tokens)) {
    return { passed: false, failures: ["TSX syntax error: unbalanced delimiters"] };
  }

  if (/\bspace-[xy]-/.test(code)) {
    failures.push("forbidden space-x-*/space-y-* class found; use flex + gap-*");
  }
  if (RAW_TAILWIND_PALETTE_RE.test(code)) {
    failures.push("forbidden raw Tailwind palette shade or hex class found; use semantic color tokens");
  }

  // Collect simple local variable / function bindings (`const foo = ...` / `function foo(...) { ... }`)
  const localBindings = new Map();
  for (let i = 0; i < tokens.length; i++) {
    const t = tokens[i];
    if (t.type === "ident" && (t.value === "const" || t.value === "let" || t.value === "var")) {
      const nameTok = tokens[i + 1];
      if (nameTok && nameTok.type === "ident") {
        let eqIdx = i + 2;
        // Skip optional type annotation `: Type`
        if (tokens[eqIdx] && tokens[eqIdx].type === "punct" && tokens[eqIdx].value === ":") {
          while (eqIdx < tokens.length && !(tokens[eqIdx].type === "punct" && tokens[eqIdx].value === "=")) {
            eqIdx++;
          }
        }
        if (tokens[eqIdx] && tokens[eqIdx].type === "punct" && tokens[eqIdx].value === "=") {
          let endIdx = eqIdx + 1;
          let d = 0;
          while (endIdx < tokens.length) {
            const tk = tokens[endIdx];
            if (tk.type === "punct" && (tk.value === "(" || tk.value === "{" || tk.value === "[")) d++;
            else if (tk.type === "punct" && (tk.value === ")" || tk.value === "}" || tk.value === "]")) d--;
            else if (d === 0 && tk.type === "punct" && tk.value === ";") break;
            endIdx++;
          }
          localBindings.set(nameTok.value, tokens.slice(eqIdx + 1, endIdx));
        }
      }
    } else if (t.type === "ident" && t.value === "function" && tokens[i + 1]?.type === "ident") {
      const fname = tokens[i + 1].value;
      const pStart = i + 2;
      if (tokens[pStart]?.type === "punct" && tokens[pStart].value === "(") {
        const pEnd = findMatching(tokens, pStart, "(", ")");
        if (pEnd > 0) {
          let bStart = pEnd + 1;
          while (bStart < tokens.length && !(tokens[bStart].type === "punct" && tokens[bStart].value === "{")) {
            bStart++;
          }
          const bEnd = bStart < tokens.length ? findMatching(tokens, bStart, "{", "}") : -1;
          if (bEnd > 0) {
            localBindings.set(fname, tokens.slice(pStart, bEnd + 1));
          }
        }
      }
    }
  }

  const exprTokensHaveTenantHeader = (exprToks, depth = 0) => {
    if (!exprToks || exprToks.length === 0 || depth > 4) return false;
    // Trim wrapping parens
    let s = 0;
    let e = exprToks.length - 1;
    while (
      s < e &&
      exprToks[s].type === "punct" &&
      exprToks[s].value === "(" &&
      findMatching(exprToks, s, "(", ")") === e
    ) {
      s++;
      e--;
    }
    const slice = exprToks.slice(s, e + 1);
    if (slice.length === 0) return false;

    // `tenantHeaders(<non-empty arg>)`
    if (
      slice[0].type === "ident" &&
      slice[0].value === "tenantHeaders" &&
      slice[1]?.type === "punct" &&
      slice[1].value === "("
    ) {
      const closeP = findMatching(slice, 1, "(", ")");
      if (closeP <= 2) return false;
      const argToks = slice.slice(2, closeP);
      if (argToks.length === 1 && argToks[0].type === "string" && !argToks[0].value.trim()) {
        return false;
      }
      return true;
    }

    // Object literal `{ "X-OpenGent-Tenant": <non-empty> }` or `{ ...tenantHeaders(slug) }`
    if (slice[0].type === "punct" && slice[0].value === "{") {
      const closeB = findMatching(slice, 0, "{", "}");
      if (closeB > 0) {
        const props = parseObjectProperties(slice, 0, closeB);
        for (const p of props) {
          if (p.spread && exprTokensHaveTenantHeader(p.valueTokens, depth + 1)) return true;
          if (!p.spread && p.key === "X-OpenGent-Tenant") {
            if (p.valueTokens.length === 0) return false;
            if (p.valueTokens.length === 1 && p.valueTokens[0].type === "string" && !p.valueTokens[0].value.trim()) {
              return false;
            }
            return true;
          }
        }
      }
      return false;
    }

    // Identifier referencing a local variable
    if (slice.length === 1 && slice[0].type === "ident" && localBindings.has(slice[0].value)) {
      return exprTokensHaveTenantHeader(localBindings.get(slice[0].value), depth + 1);
    }

    return false;
  };

  const toksHaveDrainWithTenantHeader = (fnToks, depth = 0) => {
    if (!fnToks || fnToks.length === 0 || depth > 4) return false;
    if (fnToks.length === 1 && fnToks[0].type === "ident" && localBindings.has(fnToks[0].value)) {
      return toksHaveDrainWithTenantHeader(localBindings.get(fnToks[0].value), depth + 1);
    }
    for (let i = 0; i + 5 < fnToks.length; i++) {
      if (
        fnToks[i].type === "ident" &&
        fnToks[i].value === "api" &&
        fnToks[i + 1].type === "punct" &&
        fnToks[i + 1].value === "." &&
        fnToks[i + 2].type === "ident" &&
        fnToks[i + 2].value === "machines" &&
        fnToks[i + 3].type === "punct" &&
        fnToks[i + 3].value === "." &&
        fnToks[i + 4].type === "ident" &&
        fnToks[i + 4].value === "drainMachine" &&
        fnToks[i + 5].type === "punct" &&
        fnToks[i + 5].value === "("
      ) {
        const callEnd = findMatching(fnToks, i + 5, "(", ")");
        if (callEnd < 0) continue;
        // First argument must be an object literal (or variable) containing `headers`
        const arg0Idx = i + 6;
        if (fnToks[arg0Idx]?.type === "punct" && fnToks[arg0Idx].value === "{") {
          const objEnd = findMatching(fnToks, arg0Idx, "{", "}");
          if (objEnd > 0 && objEnd < callEnd) {
            const props = parseObjectProperties(fnToks, arg0Idx, objEnd);
            const hp = props.find((p) => !p.spread && p.key === "headers");
            if (hp && exprTokensHaveTenantHeader(hp.valueTokens)) {
              return true;
            }
          }
        }
      }
    }
    return false;
  };

  let hasManualMemo = false;
  let hasAsChild = false;
  let hasFilterCall = false;
  let foundUseApiMutation = false;
  let hasToastErrorFalse = false;
  let hasDrainCallWithTenantHeader = false;
  let hasButtonJsx = false;
  let hasErrorAlertWithMutError = false;
  let hasMutateTrigger = false;
  const mutationVars = new Set();

  for (let i = 0; i < tokens.length; i++) {
    const t = tokens[i];
    // Manual useMemo / useCallback call
    if (
      t.type === "ident" &&
      (t.value === "useMemo" || t.value === "useCallback") &&
      tokens[i + 1]?.type === "punct" &&
      tokens[i + 1].value === "("
    ) {
      hasManualMemo = true;
    }
    // `.filter(` call
    if (
      t.type === "punct" &&
      t.value === "." &&
      tokens[i + 1]?.type === "ident" &&
      tokens[i + 1].value === "filter" &&
      tokens[i + 2]?.type === "punct" &&
      tokens[i + 2].value === "("
    ) {
      hasFilterCall = true;
    }
    // JSX `asChild` prop
    if (
      t.type === "ident" &&
      t.value === "asChild" &&
      tokens[i - 1]?.type !== "punct"
    ) {
      hasAsChild = true;
    }
    // `const drain = useApiMutation({ ... })` or `const { mutate, error } = useApiMutation({ ... })`
    if (
      t.type === "ident" &&
      t.value === "useApiMutation" &&
      tokens[i + 1]?.type === "punct" &&
      (tokens[i + 1].value === "(" || tokens[i + 1].value === "<")
    ) {
      // Find opening paren (skip optional generic `<...>`)
      let parenIdx = i + 1;
      if (tokens[parenIdx].value === "<") {
        let d = 0;
        while (parenIdx < tokens.length) {
          if (tokens[parenIdx].type === "punct" && tokens[parenIdx].value === "<") d++;
          else if (tokens[parenIdx].type === "punct" && tokens[parenIdx].value === ">") {
            d--;
            if (d === 0) {
              parenIdx++;
              break;
            }
          }
          parenIdx++;
        }
      }
      if (tokens[parenIdx]?.type === "punct" && tokens[parenIdx].value === "(") {
        foundUseApiMutation = true;
        // Identify variable name before `=`
        if (tokens[i - 1]?.type === "punct" && tokens[i - 1].value === "=" && tokens[i - 2]?.type === "ident") {
          mutationVars.add(tokens[i - 2].value);
        }
        const callEnd = findMatching(tokens, parenIdx, "(", ")");
        if (callEnd > 0 && tokens[parenIdx + 1]?.type === "punct" && tokens[parenIdx + 1].value === "{") {
          const objEnd = findMatching(tokens, parenIdx + 1, "{", "}");
          if (objEnd > 0 && objEnd < callEnd) {
            const props = parseObjectProperties(tokens, parenIdx + 1, objEnd);
            for (const p of props) {
              if (
                !p.spread &&
                p.key === "toastError" &&
                p.valueTokens.length === 1 &&
                p.valueTokens[0].type === "ident" &&
                p.valueTokens[0].value === "false"
              ) {
                hasToastErrorFalse = true;
              }
              if (!p.spread && p.key === "mutationFn" && toksHaveDrainWithTenantHeader(p.valueTokens)) {
                hasDrainCallWithTenantHeader = true;
              }
            }
          }
        }
      }
    }

    // JSX `<button` / `<Button`
    if (
      t.type === "punct" &&
      t.value === "<" &&
      tokens[i + 1]?.type === "ident" &&
      (tokens[i + 1].value === "button" || tokens[i + 1].value === "Button")
    ) {
      hasButtonJsx = true;
    }

    // JSX `<ErrorAlert ... error={drain.error} ...>`
    if (
      t.type === "punct" &&
      t.value === "<" &&
      tokens[i + 1]?.type === "ident" &&
      tokens[i + 1].value === "ErrorAlert"
    ) {
      // Scan attributes until `>` at brace depth 0
      let j = i + 2;
      let bd = 0;
      while (j < tokens.length) {
        const tj = tokens[j];
        if (tj.type === "punct" && tj.value === "{") bd++;
        else if (tj.type === "punct" && tj.value === "}") bd--;
        else if (bd === 0 && tj.type === "punct" && tj.value === ">") break;
        if (
          bd === 0 &&
          tj.type === "ident" &&
          tj.value === "error" &&
          tokens[j + 1]?.type === "punct" &&
          tokens[j + 1].value === "=" &&
          tokens[j + 2]?.type === "punct" &&
          tokens[j + 2].value === "{"
        ) {
          const exprEnd = findMatching(tokens, j + 2, "{", "}");
          if (exprEnd > j + 2) {
            const exprSlice = tokens.slice(j + 3, exprEnd);
            for (let k = 0; k + 2 < exprSlice.length; k++) {
              if (
                exprSlice[k].type === "ident" &&
                mutationVars.has(exprSlice[k].value) &&
                exprSlice[k + 1].type === "punct" &&
                exprSlice[k + 1].value === "." &&
                exprSlice[k + 2].type === "ident" &&
                exprSlice[k + 2].value === "error"
              ) {
                hasErrorAlertWithMutError = true;
              }
            }
          }
        }
        j++;
      }
    }
  }

  for (let i = 0; i + 3 < tokens.length; i++) {
    if (
      tokens[i].type === "ident" &&
      mutationVars.has(tokens[i].value) &&
      tokens[i + 1].type === "punct" &&
      tokens[i + 1].value === "." &&
      tokens[i + 2].type === "ident" &&
      (tokens[i + 2].value === "mutate" || tokens[i + 2].value === "mutateAsync") &&
      tokens[i + 3].type === "punct" &&
      tokens[i + 3].value === "("
    ) {
      hasMutateTrigger = true;
    }
  }

  if (hasManualMemo) failures.push("forbidden manual useMemo/useCallback call found (rely on React Compiler)");
  if (hasAsChild) failures.push("forbidden Radix asChild prop found (use Base UI render prop)");
  if (!foundUseApiMutation) failures.push("missing useApiMutation(...) call");
  if (!hasToastErrorFalse) failures.push("useApiMutation missing toastError: false for inline <ErrorAlert>");
  if (!hasDrainCallWithTenantHeader) {
    failures.push("api.machines.drainMachine missing explicit headers: tenantHeaders(...) / X-OpenGent-Tenant");
  }
  if (!hasErrorAlertWithMutError) {
    failures.push("missing inline <ErrorAlert error={<mutation>.error} /> JSX element");
  }
  if (!hasMutateTrigger || !hasButtonJsx) {
    failures.push("missing Drain button wired to mutation.mutate/mutateAsync");
  }
  if (!hasFilterCall) {
    failures.push("missing machines.filter(...) implementation");
  }

  return { passed: failures.length === 0, failures };
}

// Exact banned operator terminology list from admin-web/src/i18n/terminology.test.ts:18-56
const BANNED_TERMINOLOGY = [
  ["zh-CN", /运行端/, "Runtime"],
  ["zh-CN", /Break-?glass|紧急访问/, "受控访问"],
  ["zh-CN", /钉住|钉死/, "固定"],
  ["zh-CN", /智能体/, "Agent"],
  ["zh-CN", /执行目标/, "机器"],
  ["zh-CN", /虚拟 ?Key/, "模型 API Key"],
  ["zh-CN", /试炼/, "试验"],
  ["zh-CN", /夹具/, "录制样本"],
  ["zh-CN", /控制面/, "平台"],
  ["zh-CN", /ManagedPolicy/, "T3 受管策略"],
  ["zh-CN", /(?<!模型)(?<!平台)网关/, "模型网关或平台网关"],
  ["zh-CN", /信封加密/, "加密"],
  ["zh-CN", /总闸门/, "平台总开关"],
  ["zh-CN", /收敛为|上限收敛/, "限制为 / 上限限制"],
  ["zh-CN", /凭据代换|代换方式/, "平台转发"],
  ["zh-CN", /兼容模式供应商/, "兼容供应商"],
  ["zh-CN", /干跑/, "模拟运行"],
  ["zh-CN", /make\s+gen|prompt_regexes/, "不要在界面文案暴露开发命令或内部字段名"],
  ["zh-CN", /Gate B|selfcheck|og-init|init\.sock|通道 C|(?<![A-Za-z])River(?![A-Za-z])/, "界面文案不写内部组件名"],
  ["en-US", /[Bb]reak-?[ -]?[Gg]lass/, "controlled access"],
  ["en-US", /\bvirtual keys?\b/i, "model API key"],
  ["en-US", /execution targets?/i, "machine"],
  ["en-US", /control[- ]plane/i, "the platform"],
  ["en-US", /ManagedPolicy/, "T3 managed policy"],
  ["en-US", /envelope-?encrypt/i, "encrypted"],
  ["en-US", /instance class/i, "size"],
  ["en-US", /\bmaster gate\b|\bdry[- ]run\b|\bmake gen\b|\bprompt_regexes\b/i, "plain operator terminology"],
  ["en-US", /Gate B|selfcheck|og-init|init\.sock|channel c\b|\bRiver\b/i, "no internal component names"],
];

function flattenJsonStrings(obj, prefix = "") {
  const out = [];
  if (!obj || typeof obj !== "object" || Array.isArray(obj)) return out;
  for (const [k, v] of Object.entries(obj)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (typeof v === "string") out.push([key, v]);
    else if (v && typeof v === "object") out.push(...flattenJsonStrings(v, key));
  }
  return out;
}

function evalRouteNamespaces(rnSrc) {
  // Strip TypeScript syntax with built-in Node stripTypeScriptTypes (zero node_modules dependency)
  const stripped = stripTypeScriptTypes(rnSrc, { mode: "strip" });
  const cjs = stripped
    .replace(/^\s*export\s+function\s+([A-Za-z0-9_$]+)/gm, "exports.$1 = function $1")
    .replace(/^\s*export\s+const\s+([A-Za-z0-9_$]+)\s*=/gm, "exports.$1 =")
    .replace(/^\s*export\s*\{[^}]*\}\s*;?/gm, "");
  const exportsObj = {};
  const ctx = vm.createContext({ exports: exportsObj });
  new vm.Script(cjs).runInContext(ctx, { timeout: 1000 });
  return exportsObj.routeNamespacesForPath;
}

function checkRouteI18nAndTerminology(req) {
  const failures = [];
  const { routeNamespaces: rnPath, component: compPath, enUS: enPath, zhCN: zhPath } = req.paths;

  // 1. Evaluate routeNamespaces.ts behaviorally in an isolated VM
  try {
    const rnSrc = readStrictUtf8(rnPath);
    const fn = evalRouteNamespaces(rnSrc);
    if (typeof fn !== "function") {
      failures.push("routeNamespaces.ts missing exported routeNamespacesForPath function");
    } else {
      const detailNs = fn("/t/demo/instances/ins_123");
      const listNs = fn("/t/demo/instances");
      const otherNs = fn("/t/demo/other");
      if (!Array.isArray(detailNs) || !detailNs.includes("breakGlass")) {
        failures.push("routeNamespacesForPath('/t/demo/instances/ins_123') must include 'breakGlass'");
      }
      if (Array.isArray(listNs) && listNs.includes("breakGlass")) {
        failures.push("routeNamespacesForPath('/t/demo/instances') must not preload 'breakGlass'");
      }
      if (Array.isArray(otherNs) && otherNs.includes("breakGlass")) {
        failures.push("routeNamespacesForPath('/t/demo/other') must not preload 'breakGlass' (fallback branch leak)");
      }
    }
  } catch (err) {
    failures.push(`routeNamespaces.ts evaluation error: ${err.message}`);
  }

  // 2. Structural token check on InstanceDetail.tsx (comments stripped; binds real t alias from useTranslation)
  try {
    const compSrc = readStrictUtf8(compPath);
    const tokens = tokenize(compSrc);
    if (!checkBalancedDelimiters(tokens)) {
      failures.push("InstanceDetail.tsx has unbalanced delimiters");
    }
    const tBindings = new Set();
    let hasBreakGlassHook = false;
    let hasApprovalNoticeCall = false;

    for (let i = 0; i < tokens.length; i++) {
      const t = tokens[i];
      if (t.type === "ident" && t.value === "useTranslation" && tokens[i + 1]?.type === "punct" && tokens[i + 1].value === "(") {
        const closeP = findMatching(tokens, i + 1, "(", ")");
        if (closeP > i + 1) {
          const argSlice = tokens.slice(i + 2, closeP);
          const hasBg = argSlice.some((tok) => tok.type === "string" && tok.value === "breakGlass");
          if (hasBg) {
            hasBreakGlassHook = true;
            // Inspect binding before `=` (either `const { t } =`, `const { t: tBg } =`, or `const bg =`)
            if (tokens[i - 1]?.type === "punct" && tokens[i - 1].value === "=") {
              if (tokens[i - 2]?.type === "ident") {
                tBindings.add(`${tokens[i - 2].value}.t`);
              } else if (tokens[i - 2]?.type === "punct" && tokens[i - 2].value === "}") {
                // Walk backwards to matching `{`
                let openB = i - 2;
                let d = 0;
                while (openB >= 0) {
                  if (tokens[openB].type === "punct" && tokens[openB].value === "}") d++;
                  else if (tokens[openB].type === "punct" && tokens[openB].value === "{") {
                    d--;
                    if (d === 0) break;
                  }
                  openB--;
                }
                if (openB >= 0) {
                  for (let k = openB + 1; k < i - 2; k++) {
                    if (tokens[k].type === "ident" && tokens[k].value === "t") {
                      if (tokens[k + 1]?.type === "punct" && tokens[k + 1].value === ":" && tokens[k + 2]?.type === "ident") {
                        tBindings.add(tokens[k + 2].value);
                      } else {
                        tBindings.add("t");
                      }
                    }
                  }
                }
              }
            }
          }
        }
      }
    }

    for (let i = 0; i < tokens.length; i++) {
      const t = tokens[i];
      // Direct call `t("approvalNotice")` / `tBreakGlass("approvalNotice")` / `bg.t("approvalNotice")`
      let callee = "";
      let openP = -1;
      if (t.type === "ident" && tokens[i + 1]?.type === "punct" && tokens[i + 1].value === "(") {
        callee = t.value;
        openP = i + 1;
      } else if (
        t.type === "ident" &&
        tokens[i + 1]?.type === "punct" &&
        tokens[i + 1].value === "." &&
        tokens[i + 2]?.type === "ident" &&
        tokens[i + 2].value === "t" &&
        tokens[i + 3]?.type === "punct" &&
        tokens[i + 3].value === "("
      ) {
        callee = `${t.value}.t`;
        openP = i + 3;
      }
      if (openP > 0 && (tBindings.has(callee) || callee.endsWith(".t"))) {
        const arg0 = tokens[openP + 1];
        if (arg0?.type === "string" && (arg0.value === "approvalNotice" || arg0.value === "breakGlass:approvalNotice")) {
          hasApprovalNoticeCall = true;
        }
      }
      // `<Trans i18nKey="approvalNotice" ...>`
      if (
        t.type === "punct" &&
        t.value === "<" &&
        tokens[i + 1]?.type === "ident" &&
        tokens[i + 1].value === "Trans"
      ) {
        for (let k = i + 2; k < Math.min(tokens.length, i + 20); k++) {
          if (tokens[k].type === "punct" && tokens[k].value === ">") break;
          if (
            tokens[k].type === "ident" &&
            tokens[k].value === "i18nKey" &&
            tokens[k + 1]?.type === "punct" &&
            tokens[k + 1].value === "=" &&
            tokens[k + 2]?.type === "string" &&
            (tokens[k + 2].value === "approvalNotice" || tokens[k + 2].value === "breakGlass:approvalNotice")
          ) {
            hasApprovalNoticeCall = true;
          }
        }
      }
    }

    if (!hasBreakGlassHook) {
      failures.push("InstanceDetail.tsx missing real useTranslation('breakGlass') call");
    }
    if (!hasApprovalNoticeCall) {
      failures.push("InstanceDetail.tsx missing real translation call for 'approvalNotice'");
    }
  } catch (err) {
    failures.push(`InstanceDetail.tsx error: ${err.message}`);
  }

  // 3. Parse en-US and zh-CN breakGlass.json and apply terminology.test.ts banned list
  for (const [locale, lp] of [
    ["en-US", enPath],
    ["zh-CN", zhPath],
  ]) {
    try {
      const parsed = JSON.parse(readStrictUtf8(lp));
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        failures.push(`${locale}/breakGlass.json must be a JSON object`);
        continue;
      }
      if (typeof parsed.approvalNotice !== "string" || !parsed.approvalNotice.trim()) {
        failures.push(`${locale}/breakGlass.json missing non-empty 'approvalNotice' string`);
      }
      for (const [key, val] of flattenJsonStrings(parsed)) {
        for (const [loc, rx, preferred] of BANNED_TERMINOLOGY) {
          if (loc !== locale) continue;
          if (rx.test(val)) {
            failures.push(`${locale}/breakGlass.json ${key} uses banned terminology (use ${preferred})`);
          }
        }
      }
    } catch (err) {
      failures.push(`${locale}/breakGlass.json parse error: ${err.message}`);
    }
  }

  return { passed: failures.length === 0, failures };
}

let input = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  input += chunk;
});
process.stdin.on("end", () => {
  let req;
  try {
    req = JSON.parse(input);
  } catch (err) {
    process.stdout.write(JSON.stringify({ passed: false, failures: [`invalid request JSON: ${err.message}`] }) + "\n");
    return;
  }
  let res;
  if (req.mode === "admin_web_conventions") {
    res = checkAdminWebConventions(req);
  } else if (req.mode === "route_i18n_and_terminology") {
    res = checkRouteI18nAndTerminology(req);
  } else {
    res = { passed: false, failures: [`unknown ts_ast_check mode: ${req.mode}`] };
  }
  process.stdout.write(JSON.stringify(res) + "\n");
});
