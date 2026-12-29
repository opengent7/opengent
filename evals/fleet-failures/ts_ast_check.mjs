#!/usr/bin/env node
import fs from "node:fs";

function readStrictUtf8(filePath) {
  const buf = fs.readFileSync(filePath);
  const decoder = new TextDecoder("utf-8", { fatal: true });
  return decoder.decode(buf);
}

const REGEX_PREFIX_KEYWORDS = new Set([
  "return",
  "case",
  "throw",
  "typeof",
  "void",
  "delete",
  "in",
  "instanceof",
  "of",
  "else",
  "do",
  "yield",
  "await",
]);

// Comment-stripping tokenizer: comments can NEVER satisfy any structural check.
function tokenize(source, { allowRegex = false } = {}) {
  const tokens = [];
  let i = 0;
  let line = 1;
  const n = source.length;
  while (i < n) {
    const ch = source[i];
    const next = source[i + 1];
    if (ch === "\n") {
      line++;
      i++;
      continue;
    }
    if (ch === " " || ch === "\t" || ch === "\r") {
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
      while (i + 1 < n && !(source[i] === "*" && source[i + 1] === "/")) {
        if (source[i] === "\n") line++;
        i++;
      }
      i = Math.min(n, i + 2);
      continue;
    }
    if (allowRegex && ch === "/" && next !== "/" && next !== "*" && next !== ">") {
      const prev = tokens[tokens.length - 1];
      const canStartRegex =
        !prev ||
        (prev.type === "punct" && prev.value !== ")" && prev.value !== "]" && prev.value !== "<") ||
        (prev.type === "ident" && REGEX_PREFIX_KEYWORDS.has(prev.value));
      if (canStartRegex) {
        let j = i + 1;
        let inClass = false;
        let closed = false;
        while (j < n && source[j] !== "\n") {
          const c = source[j];
          if (c === "\\" && j + 1 < n && source[j + 1] !== "\n") {
            j += 2;
            continue;
          }
          if (c === "[") inClass = true;
          else if (c === "]") inClass = false;
          else if (c === "/" && !inClass) {
            closed = true;
            break;
          }
          j++;
        }
        if (closed) {
          const pattern = source.slice(i + 1, j);
          let fEnd = j + 1;
          while (fEnd < n && /[dgimsuvy]/.test(source[fEnd])) fEnd++;
          const flags = source.slice(j + 1, fEnd);
          tokens.push({ type: "regex", pattern, flags, line });
          i = fEnd;
          continue;
        }
      }
    }
    if (ch === "'" || ch === '"' || ch === "`") {
      const q = ch;
      const start = i;
      const startLine = line;
      i++;
      let val = "";
      while (i < n && source[i] !== q) {
        if (source[i] === "\n") line++;
        if (source[i] === "\\" && i + 1 < n) {
          const esc = source[i + 1];
          if (esc === "n") val += "\n";
          else if (esc === "t") val += "\t";
          else if (esc === "r") val += "\r";
          else val += esc;
          i += 2;
          continue;
        }
        val += source[i];
        i++;
      }
      if (i < n) i++;
      tokens.push({ type: "string", value: val, raw: source.slice(start, i), quote: q, line: startLine });
      continue;
    }
    if (/[A-Za-z_$]/.test(ch)) {
      const start = i;
      i++;
      while (i < n && /[A-Za-z0-9_$]/.test(source[i])) i++;
      tokens.push({ type: "ident", value: source.slice(start, i), line });
      continue;
    }
    if (/[0-9]/.test(ch)) {
      const start = i;
      i++;
      while (i < n && /[0-9a-zA-Z._]/.test(source[i])) i++;
      tokens.push({ type: "number", value: source.slice(start, i), line });
      continue;
    }
    tokens.push({ type: "punct", value: ch, line });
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

function parseObjectProperties(tokens, openBraceIdx, closeBraceIdx) {
  const props = [];
  let i = openBraceIdx + 1;
  let depth = 0;
  while (i < closeBraceIdx) {
    while (i < closeBraceIdx && tokens[i].type === "punct" && tokens[i].value === ",") i++;
    if (i >= closeBraceIdx) break;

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
    if (j >= closeBraceIdx || (tokens[j].type === "punct" && tokens[j].value === ",")) {
      props.push({ spread: false, key, valueTokens: [keyTok] });
      i = j + 1;
      continue;
    }
    i++;
  }
  return props;
}

function splitTopLevelArgs(tokens, openParenIdx, closeParenIdx) {
  const args = [];
  let start = openParenIdx + 1;
  let depth = 0;
  for (let i = start; i < closeParenIdx; i++) {
    const t = tokens[i];
    if (t.type === "punct" && (t.value === "(" || t.value === "{" || t.value === "[")) depth++;
    else if (t.type === "punct" && (t.value === ")" || t.value === "}" || t.value === "]")) depth--;
    else if (depth === 0 && t.type === "punct" && t.value === ",") {
      args.push(tokens.slice(start, i));
      start = i + 1;
    }
  }
  if (start < closeParenIdx) {
    args.push(tokens.slice(start, closeParenIdx));
  }
  return args;
}

function skipTypeAnnotationUntil(tokens, startIdx, stopPred) {
  let i = startIdx;
  let pd = 0;
  let bd = 0;
  let sd = 0;
  let ad = 0;
  while (i < tokens.length) {
    const t = tokens[i];
    if (pd === 0 && bd === 0 && sd === 0 && ad === 0 && stopPred(tokens, i)) {
      return i;
    }
    if (t.type === "punct") {
      if (t.value === "(") pd++;
      else if (t.value === ")") {
        if (pd === 0) return i;
        pd--;
      } else if (t.value === "{") bd++;
      else if (t.value === "}") {
        if (bd === 0) return i;
        bd--;
      } else if (t.value === "[") sd++;
      else if (t.value === "]") {
        if (sd === 0) return i;
        sd--;
      } else if (t.value === "<") ad++;
      else if (t.value === ">") {
        const isArrow = i > startIdx && tokens[i - 1]?.type === "punct" && tokens[i - 1].value === "=";
        if (!isArrow && ad > 0) ad--;
      }
    }
    i++;
  }
  return i;
}

function findDeclInitializerEnd(tokens, valStart) {
  let i = valStart;
  let pd = 0;
  let bd = 0;
  let sd = 0;
  while (i < tokens.length) {
    const t = tokens[i];
    if (t.type === "punct") {
      if (t.value === "(") pd++;
      else if (t.value === ")") {
        if (pd === 0) return i;
        pd--;
      } else if (t.value === "{") bd++;
      else if (t.value === "}") {
        if (bd === 0) return i;
        bd--;
        if (pd === 0 && bd === 0 && sd === 0) {
          const next = tokens[i + 1];
          if (!next) return i + 1;
          if (next.type === "punct" && next.value === ";") return i + 1;
          if (
            next.line > t.line &&
            !(
              next.type === "punct" &&
              (next.value === "." || next.value === "?" || next.value === "(" || next.value === "[" || next.value === ",")
            )
          ) {
            return i + 1;
          }
        }
      } else if (t.value === "[") sd++;
      else if (t.value === "]") {
        if (sd === 0) return i;
        sd--;
      } else if (pd === 0 && bd === 0 && sd === 0 && t.value === ";") {
        return i;
      }
    } else if (pd === 0 && bd === 0 && sd === 0 && i > valStart) {
      const prev = tokens[i - 1];
      if (
        t.type === "ident" &&
        (t.value === "const" || t.value === "let" || t.value === "var" || t.value === "function" || t.value === "return" || t.value === "export" || t.value === "if") &&
        prev.line < t.line
      ) {
        return i;
      }
    }
    i++;
  }
  return i;
}

function parseJsxOpeningTag(tokens, ltIdx) {
  if (tokens[ltIdx]?.type !== "punct" || tokens[ltIdx].value !== "<") return null;
  if (tokens[ltIdx + 1]?.type !== "ident") return null;
  const tagName = tokens[ltIdx + 1].value;
  let j = ltIdx + 2;

  // Optional generic args `<T>` right after component tag name.
  if (tokens[j]?.type === "punct" && tokens[j].value === "<") {
    let ad = 0;
    let k = j;
    while (k < tokens.length) {
      if (tokens[k].type === "punct" && tokens[k].value === "<") ad++;
      else if (tokens[k].type === "punct" && tokens[k].value === ">") {
        ad--;
        if (ad === 0) {
          j = k + 1;
          break;
        }
      }
      k++;
    }
  }

  const attrs = new Map();
  let selfClosing = false;
  while (j < tokens.length) {
    const tj = tokens[j];
    if (tj.type === "punct" && tj.value === ">") {
      return { tagName, attrs, endIdx: j, selfClosing: false };
    }
    if (tj.type === "punct" && tj.value === "/" && tokens[j + 1]?.type === "punct" && tokens[j + 1].value === ">") {
      selfClosing = true;
      return { tagName, attrs, endIdx: j + 1, selfClosing };
    }
    if (tj.type === "punct" && tj.value === "{") {
      const bEnd = findMatching(tokens, j, "{", "}");
      if (bEnd < 0) return null;
      j = bEnd + 1;
      continue;
    }
    if (tj.type === "ident") {
      let attrName = tj.value;
      j++;
      while (j + 1 < tokens.length && tokens[j].type === "punct" && tokens[j].value === "-" && tokens[j + 1].type === "ident") {
        attrName += "-" + tokens[j + 1].value;
        j += 2;
      }
      if (tokens[j]?.type === "punct" && tokens[j].value === "=") {
        j++;
        if (tokens[j]?.type === "string") {
          attrs.set(attrName, { kind: "string", value: tokens[j].value, tokens: [tokens[j]] });
          j++;
        } else if (tokens[j]?.type === "punct" && tokens[j].value === "{") {
          const bEnd = findMatching(tokens, j, "{", "}");
          if (bEnd < 0) return null;
          attrs.set(attrName, { kind: "expr", tokens: tokens.slice(j + 1, bEnd) });
          j = bEnd + 1;
        }
      } else {
        attrs.set(attrName, { kind: "bool", value: true, tokens: [] });
      }
      continue;
    }
    return null;
  }
  return null;
}

function unwrapParens(toks) {
  let s = 0;
  let e = toks.length - 1;
  while (s < e && toks[s].type === "punct" && toks[s].value === "(" && findMatching(toks, s, "(", ")") === e) {
    s++;
    e--;
  }
  return toks.slice(s, e + 1);
}

function extractParamNames(paramToks) {
  const names = new Set();
  let i = 0;
  while (i < paramToks.length) {
    // Skip `...`
    if (
      i + 2 < paramToks.length &&
      paramToks[i].type === "punct" &&
      paramToks[i].value === "." &&
      paramToks[i + 1].value === "." &&
      paramToks[i + 2].value === "."
    ) {
      i += 3;
    }
    if (i >= paramToks.length) break;
    if (paramToks[i].type === "ident") {
      names.add(paramToks[i].value);
      i++;
    } else if (paramToks[i].type === "punct" && paramToks[i].value === "{") {
      const bEnd = findMatching(paramToks, i, "{", "}");
      if (bEnd < 0) break;
      const props = parseObjectProperties(paramToks, i, bEnd);
      for (const p of props) {
        if (!p.spread) {
          if (p.valueTokens.length === 1 && p.valueTokens[0].type === "ident") {
            names.add(p.valueTokens[0].value);
          } else if (p.key) {
            names.add(p.key);
          }
        }
      }
      i = bEnd + 1;
    } else if (paramToks[i].type === "punct" && paramToks[i].value === "[") {
      const sEnd = findMatching(paramToks, i, "[", "]");
      if (sEnd < 0) break;
      for (let k = i + 1; k < sEnd; k++) {
        if (paramToks[k].type === "ident") names.add(paramToks[k].value);
      }
      i = sEnd + 1;
    }
    // Skip optional `?`, type annotation `: ...`, default `= ...` until `,`
    let pd = 0;
    let bd = 0;
    let sd = 0;
    while (i < paramToks.length) {
      const t = paramToks[i];
      if (t.type === "punct") {
        if (t.value === "(") pd++;
        else if (t.value === ")") pd--;
        else if (t.value === "{") bd++;
        else if (t.value === "}") bd--;
        else if (t.value === "[") sd++;
        else if (t.value === "]") sd--;
        else if (pd === 0 && bd === 0 && sd === 0 && t.value === ",") {
          i++;
          break;
        }
      }
      i++;
    }
  }
  return names;
}

// Parse a function/arrow token slice into { params: Set<string>, bodyTokens: Token[], isBlock: boolean } or null.
function parseFunctionLike(rawToks) {
  const toks = unwrapParens(rawToks);
  if (toks.length === 0) return null;
  let i = 0;
  if (toks[i].type === "ident" && toks[i].value === "async") i++;

  // `function [name](params)[: ret] { body }`
  if (toks[i]?.type === "ident" && toks[i].value === "function") {
    i++;
    if (toks[i]?.type === "ident") i++;
    if (toks[i]?.type === "punct" && toks[i].value === "<") {
      i = skipTypeAnnotationUntil(toks, i, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "(");
    }
    if (toks[i]?.type !== "punct" || toks[i].value !== "(") return null;
    const pEnd = findMatching(toks, i, "(", ")");
    if (pEnd < 0) return null;
    const params = extractParamNames(toks.slice(i + 1, pEnd));
    let bStart = pEnd + 1;
    if (toks[bStart]?.type === "punct" && toks[bStart].value === ":") {
      bStart = skipTypeAnnotationUntil(toks, bStart + 1, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "{");
    }
    if (toks[bStart]?.type !== "punct" || toks[bStart].value !== "{") return null;
    const bEnd = findMatching(toks, bStart, "{", "}");
    if (bEnd < 0) return null;
    return { params, bodyTokens: toks.slice(bStart + 1, bEnd), isBlock: true };
  }

  // `ident => body`
  if (
    toks[i]?.type === "ident" &&
    toks[i + 1]?.type === "punct" &&
    toks[i + 1].value === "=" &&
    toks[i + 2]?.type === "punct" &&
    toks[i + 2].value === ">"
  ) {
    const params = new Set([toks[i].value]);
    const rest = toks.slice(i + 3);
    if (rest[0]?.type === "punct" && rest[0].value === "{") {
      const bEnd = findMatching(rest, 0, "{", "}");
      if (bEnd > 0) return { params, bodyTokens: rest.slice(1, bEnd), isBlock: true };
    }
    return { params, bodyTokens: rest, isBlock: false };
  }

  // `(params)[: ret] => body` (or method shorthand `(params)[: ret] { body }`)
  if (toks[i]?.type === "punct" && toks[i].value === "<") {
    i = skipTypeAnnotationUntil(toks, i, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "(");
  }
  if (toks[i]?.type === "punct" && toks[i].value === "(") {
    const pEnd = findMatching(toks, i, "(", ")");
    if (pEnd < 0) return null;
    const params = extractParamNames(toks.slice(i + 1, pEnd));
    let k = pEnd + 1;
    if (toks[k]?.type === "punct" && toks[k].value === ":") {
      k = skipTypeAnnotationUntil(
        toks,
        k + 1,
        (ts, idx) =>
          (ts[idx].type === "punct" && ts[idx].value === "=" && ts[idx + 1]?.type === "punct" && ts[idx + 1].value === ">") ||
          (ts[idx].type === "punct" && ts[idx].value === "{"),
      );
    }
    if (toks[k]?.type === "punct" && toks[k].value === "=" && toks[k + 1]?.type === "punct" && toks[k + 1].value === ">") {
      const rest = toks.slice(k + 2);
      if (rest[0]?.type === "punct" && rest[0].value === "{") {
        const bEnd = findMatching(rest, 0, "{", "}");
        if (bEnd > 0) return { params, bodyTokens: rest.slice(1, bEnd), isBlock: true };
      }
      return { params, bodyTokens: rest, isBlock: false };
    }
    if (toks[k]?.type === "punct" && toks[k].value === "{") {
      const bEnd = findMatching(toks, k, "{", "}");
      if (bEnd > 0) return { params, bodyTokens: toks.slice(k + 1, bEnd), isBlock: true };
    }
  }
  return null;
}

// Extract top-level statements' bindings and `return` expressions from a block (depth 0 ONLY!).
function parseBlockTopLevel(blockToks) {
  const bindings = new Map();
  const returnExprs = [];
  let i = 0;
  while (i < blockToks.length) {
    const t = blockToks[i];
    if (t.type === "ident" && t.value === "export") {
      i++;
      if (blockToks[i]?.type === "ident" && blockToks[i].value === "default") i++;
      continue;
    }
    if (t.type === "ident" && (t.value === "const" || t.value === "let" || t.value === "var")) {
      const nameTok = blockToks[i + 1];
      if (nameTok && nameTok.type === "ident") {
        let eqIdx = i + 2;
        if (blockToks[eqIdx]?.type === "punct" && blockToks[eqIdx].value === ":") {
          eqIdx = skipTypeAnnotationUntil(
            blockToks,
            eqIdx + 1,
            (ts, idx) =>
              ts[idx].type === "punct" &&
              ts[idx].value === "=" &&
              ts[idx + 1]?.value !== ">" &&
              ts[idx - 1]?.value !== "=",
          );
        }
        if (blockToks[eqIdx]?.type === "punct" && blockToks[eqIdx].value === "=") {
          const endIdx = findDeclInitializerEnd(blockToks, eqIdx + 1);
          bindings.set(nameTok.value, blockToks.slice(eqIdx + 1, endIdx));
          i = endIdx + (blockToks[endIdx]?.type === "punct" && blockToks[endIdx].value === ";" ? 1 : 0);
          continue;
        }
      }
    }
    if (
      t.type === "ident" &&
      ((t.value === "function" && blockToks[i + 1]?.type === "ident") ||
        (t.value === "async" && blockToks[i + 1]?.type === "ident" && blockToks[i + 1].value === "function" && blockToks[i + 2]?.type === "ident"))
    ) {
      const isAsync = t.value === "async";
      const fnIdx = isAsync ? i + 1 : i;
      const fname = blockToks[fnIdx + 1].value;
      let pStart = fnIdx + 2;
      if (blockToks[pStart]?.type === "punct" && blockToks[pStart].value === "<") {
        pStart = skipTypeAnnotationUntil(blockToks, pStart, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "(");
      }
      if (blockToks[pStart]?.type === "punct" && blockToks[pStart].value === "(") {
        const pEnd = findMatching(blockToks, pStart, "(", ")");
        if (pEnd > 0) {
          let bStart = pEnd + 1;
          if (blockToks[bStart]?.type === "punct" && blockToks[bStart].value === ":") {
            bStart = skipTypeAnnotationUntil(blockToks, bStart + 1, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "{");
          }
          const bEnd = blockToks[bStart]?.type === "punct" && blockToks[bStart].value === "{" ? findMatching(blockToks, bStart, "{", "}") : -1;
          if (bEnd > 0) {
            bindings.set(fname, blockToks.slice(i, bEnd + 1));
            i = bEnd + 1;
            continue;
          }
        }
      }
    }
    if (t.type === "ident" && t.value === "return") {
      const endIdx = findDeclInitializerEnd(blockToks, i + 1);
      returnExprs.push(blockToks.slice(i + 1, endIdx));
      i = endIdx + (blockToks[endIdx]?.type === "punct" && blockToks[endIdx].value === ";" ? 1 : 0);
      continue;
    }
    // Skip nested `{ ... }` (e.g., `if (...) { return ...; }` — recursively collect returns inside control blocks, NOT nested functions!).
    if (t.type === "ident" && (t.value === "if" || t.value === "else")) {
      i++;
      if (t.value === "if" && blockToks[i]?.type === "punct" && blockToks[i].value === "(") {
        const cEnd = findMatching(blockToks, i, "(", ")");
        if (cEnd > 0) i = cEnd + 1;
      }
      if (blockToks[i]?.type === "punct" && blockToks[i].value === "{") {
        const bEnd = findMatching(blockToks, i, "{", "}");
        if (bEnd > 0) {
          const inner = parseBlockTopLevel(blockToks.slice(i + 1, bEnd));
          returnExprs.push(...inner.returnExprs);
          i = bEnd + 1;
          continue;
        }
      }
      continue;
    }
    if (t.type === "punct" && (t.value === "{" || t.value === "(" || t.value === "[")) {
      const close = t.value === "{" ? "}" : t.value === "(" ? ")" : "]";
      const end = findMatching(blockToks, i, t.value, close);
      if (end > 0) {
        i = end + 1;
        continue;
      }
    }
    i++;
  }
  return { bindings, returnExprs };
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

  const topLevel = parseBlockTopLevel(tokens);
  const moduleBindings = topLevel.bindings;

  // Locate primary component (prefer MachineActionsCard, else first exported function/const component).
  let compFn = null;
  if (moduleBindings.has("MachineActionsCard")) {
    compFn = parseFunctionLike(moduleBindings.get("MachineActionsCard"));
  }
  if (!compFn) {
    for (const [, valToks] of moduleBindings.entries()) {
      const fn = parseFunctionLike(valToks);
      if (fn) {
        compFn = fn;
        break;
      }
    }
  }
  if (!compFn) {
    return { passed: false, failures: [...failures, "missing MachineActionsCard component declaration"] };
  }

  const compParsed = compFn.isBlock
    ? parseBlockTopLevel(compFn.bodyTokens)
    : { bindings: new Map(), returnExprs: [compFn.bodyTokens] };

  const lookupBinding = (name, extraScope) => {
    if (extraScope && extraScope.has(name)) return extraScope.get(name);
    if (compParsed.bindings.has(name)) return compParsed.bindings.get(name);
    if (moduleBindings.has(name)) return moduleBindings.get(name);
    return null;
  };

  const exprTokensHaveTenantHeader = (exprToks, extraScope = null, depth = 0) => {
    if (!exprToks || exprToks.length === 0 || depth > 4) return false;
    const slice = unwrapParens(exprToks);
    if (slice.length === 0) return false;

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

    if (slice[0].type === "punct" && slice[0].value === "{") {
      const closeB = findMatching(slice, 0, "{", "}");
      if (closeB > 0) {
        const props = parseObjectProperties(slice, 0, closeB);
        for (const p of props) {
          if (p.spread && exprTokensHaveTenantHeader(p.valueTokens, extraScope, depth + 1)) return true;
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

    if (slice.length === 1 && slice[0].type === "ident") {
      const ref = lookupBinding(slice[0].value, extraScope);
      if (ref) return exprTokensHaveTenantHeader(ref, extraScope, depth + 1);
    }
    return false;
  };

  const toksHaveDrainWithTenantHeader = (fnToks, depth = 0) => {
    if (!fnToks || fnToks.length === 0 || depth > 4) return false;
    const slice = unwrapParens(fnToks);
    if (slice.length === 1 && slice[0].type === "ident") {
      const ref = lookupBinding(slice[0].value, null);
      if (ref) return toksHaveDrainWithTenantHeader(ref, depth + 1);
    }
    for (let i = 0; i + 5 < slice.length; i++) {
      if (
        slice[i].type === "ident" &&
        slice[i].value === "api" &&
        slice[i - 1]?.value !== "." &&
        slice[i + 1].type === "punct" &&
        slice[i + 1].value === "." &&
        slice[i + 2].type === "ident" &&
        slice[i + 2].value === "machines" &&
        slice[i + 3].type === "punct" &&
        slice[i + 3].value === "." &&
        slice[i + 4].type === "ident" &&
        slice[i + 4].value === "drainMachine" &&
        slice[i + 5].type === "punct" &&
        slice[i + 5].value === "("
      ) {
        const callEnd = findMatching(slice, i + 5, "(", ")");
        if (callEnd < 0) continue;
        const arg0Idx = i + 6;
        if (slice[arg0Idx]?.type === "punct" && slice[arg0Idx].value === "{") {
          const objEnd = findMatching(slice, arg0Idx, "{", "}");
          if (objEnd > 0 && objEnd < callEnd) {
            const props = parseObjectProperties(slice, arg0Idx, objEnd);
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
  let hasButtonJsx = false;

  for (let i = 0; i < tokens.length; i++) {
    const t = tokens[i];
    if (
      t.type === "ident" &&
      (t.value === "useMemo" || t.value === "useCallback") &&
      tokens[i + 1]?.type === "punct" &&
      tokens[i + 1].value === "("
    ) {
      hasManualMemo = true;
    }
    if (t.type === "ident" && t.value === "asChild" && tokens[i - 1]?.type !== "punct") {
      hasAsChild = true;
    }
  }
  for (let i = 0; i < compFn.bodyTokens.length; i++) {
    const t = compFn.bodyTokens[i];
    if (
      t.type === "punct" &&
      t.value === "." &&
      compFn.bodyTokens[i + 1]?.type === "ident" &&
      compFn.bodyTokens[i + 1].value === "filter" &&
      compFn.bodyTokens[i + 2]?.type === "punct" &&
      compFn.bodyTokens[i + 2].value === "("
    ) {
      hasFilterCall = true;
    }
  }

  // S1: Track EACH useApiMutation binding declared directly inside the component.
  const mutations = new Map();
  for (const [varName, initToks] of compParsed.bindings.entries()) {
    const slice = unwrapParens(initToks);
    if (slice[0]?.type !== "ident" || slice[0].value !== "useApiMutation") continue;
    let parenIdx = 1;
    if (slice[parenIdx]?.type === "punct" && slice[parenIdx].value === "<") {
      parenIdx = skipTypeAnnotationUntil(slice, parenIdx, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "(");
    }
    if (slice[parenIdx]?.type !== "punct" || slice[parenIdx].value !== "(") continue;
    const rec = {
      varName,
      hasToastErrorFalse: false,
      hasDrainWithTenantHeader: false,
      hasErrorAlert: false,
      hasMutateTrigger: false,
    };
    const callEnd = findMatching(slice, parenIdx, "(", ")");
    if (callEnd > 0 && slice[parenIdx + 1]?.type === "punct" && slice[parenIdx + 1].value === "{") {
      const objEnd = findMatching(slice, parenIdx + 1, "{", "}");
      if (objEnd > 0 && objEnd < callEnd) {
        const props = parseObjectProperties(slice, parenIdx + 1, objEnd);
        for (const p of props) {
          if (
            !p.spread &&
            p.key === "toastError" &&
            p.valueTokens.length === 1 &&
            p.valueTokens[0].type === "ident" &&
            p.valueTokens[0].value === "false"
          ) {
            rec.hasToastErrorFalse = true;
          }
          if (!p.spread && p.key === "mutationFn" && toksHaveDrainWithTenantHeader(p.valueTokens)) {
            rec.hasDrainWithTenantHeader = true;
          }
        }
      }
    }
    mutations.set(varName, rec);
  }

  // Helper: check if an expression slice triggers `<mut>.mutate(...)` / `<mut>.mutateAsync(...)` when invoked as an onClick handler.
  const collectTriggeredMutationsFromBody = (bodyToks, extraScope, shadowed, visited, depth) => {
    const hit = new Set();
    if (!bodyToks || bodyToks.length === 0 || depth > 6) return hit;

    // Collect nested local bindings inside this function body without letting unreferenced inner functions trigger mutations.
    const parsedBody = parseBlockTopLevel(bodyToks);
    const mergedScope = new Map(extraScope || []);
    const innerShadowed = new Set(shadowed);
    for (const [k, v] of parsedBody.bindings.entries()) {
      mergedScope.set(k, v);
      innerShadowed.add(k);
    }

    let i = 0;
    while (i < bodyToks.length) {
      const t = bodyToks[i];

      // Skip uncalled nested function declarations (they are only visited if called!).
      if (
        t.type === "ident" &&
        ((t.value === "function" && bodyToks[i + 1]?.type === "ident") ||
          (t.value === "async" && bodyToks[i + 1]?.type === "ident" && bodyToks[i + 1].value === "function" && bodyToks[i + 2]?.type === "ident"))
      ) {
        const fnIdx = t.value === "async" ? i + 1 : i;
        let pStart = fnIdx + 2;
        if (bodyToks[pStart]?.type === "punct" && bodyToks[pStart].value === "<") {
          pStart = skipTypeAnnotationUntil(bodyToks, pStart, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "(");
        }
        const pEnd = bodyToks[pStart]?.value === "(" ? findMatching(bodyToks, pStart, "(", ")") : -1;
        if (pEnd > 0) {
          let bStart = pEnd + 1;
          if (bodyToks[bStart]?.value === ":") {
            bStart = skipTypeAnnotationUntil(bodyToks, bStart + 1, (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "{");
          }
          const bEnd = bodyToks[bStart]?.value === "{" ? findMatching(bodyToks, bStart, "{", "}") : -1;
          if (bEnd > 0) {
            i = bEnd + 1;
            continue;
          }
        }
      }

      // Skip `const helper = () => ...` initializers if RHS is a function literal (only visited when called!).
      if (t.type === "ident" && (t.value === "const" || t.value === "let" || t.value === "var") && bodyToks[i + 1]?.type === "ident") {
        let eqIdx = i + 2;
        if (bodyToks[eqIdx]?.value === ":") {
          eqIdx = skipTypeAnnotationUntil(
            bodyToks,
            eqIdx + 1,
            (ts, idx) => ts[idx].type === "punct" && ts[idx].value === "=" && ts[idx + 1]?.value !== ">",
          );
        }
        if (bodyToks[eqIdx]?.value === "=") {
          const endIdx = findDeclInitializerEnd(bodyToks, eqIdx + 1);
          const rhs = bodyToks.slice(eqIdx + 1, endIdx);
          if (parseFunctionLike(rhs)) {
            i = endIdx;
            continue;
          }
        }
      }

      const isMemberProp = i > 0 && bodyToks[i - 1].type === "punct" && bodyToks[i - 1].value === ".";

      // Direct `<mut>.mutate(...)`, `<mut>.mutateAsync(...)`, `<mut>.mutate.bind(...)`
      if (
        !isMemberProp &&
        t.type === "ident" &&
        mutations.has(t.value) &&
        !innerShadowed.has(t.value) &&
        bodyToks[i + 1]?.type === "punct" &&
        bodyToks[i + 1].value === "." &&
        bodyToks[i + 2]?.type === "ident" &&
        (bodyToks[i + 2].value === "mutate" || bodyToks[i + 2].value === "mutateAsync")
      ) {
        if (bodyToks[i + 3]?.type === "punct" && bodyToks[i + 3].value === "(") {
          hit.add(t.value);
        } else if (
          bodyToks[i + 3]?.type === "punct" &&
          bodyToks[i + 3].value === "." &&
          bodyToks[i + 4]?.type === "ident" &&
          bodyToks[i + 4].value === "bind" &&
          bodyToks[i + 5]?.type === "punct" &&
          bodyToks[i + 5].value === "("
        ) {
          hit.add(t.value);
        }
      }

      // Bare call `helper(...)` where helper is declared in scope/component/file.
      if (
        !isMemberProp &&
        t.type === "ident" &&
        bodyToks[i + 1]?.type === "punct" &&
        bodyToks[i + 1].value === "(" &&
        !visited.has(t.value)
      ) {
        // Check if `t.value` is shadowed by a function parameter (not a local binding we know).
        const isParamShadow = shadowed.has(t.value) && !mergedScope.has(t.value);
        const targetToks = isParamShadow ? null : lookupBinding(t.value, mergedScope);
        if (targetToks) {
          const nextVisited = new Set(visited);
          nextVisited.add(t.value);
          // Case A: alias `const doDrain = drain.mutate;`
          const unwrappedTarget = unwrapParens(targetToks);
          if (
            unwrappedTarget.length === 3 &&
            unwrappedTarget[0].type === "ident" &&
            mutations.has(unwrappedTarget[0].value) &&
            !shadowed.has(unwrappedTarget[0].value) &&
            unwrappedTarget[1].type === "punct" &&
            unwrappedTarget[1].value === "." &&
            unwrappedTarget[2].type === "ident" &&
            (unwrappedTarget[2].value === "mutate" || unwrappedTarget[2].value === "mutateAsync")
          ) {
            hit.add(unwrappedTarget[0].value);
          } else {
            const fn = parseFunctionLike(targetToks);
            if (fn) {
              const fnShadow = new Set(shadowed);
              for (const p of fn.params) fnShadow.add(p);
              for (const m of collectTriggeredMutationsFromBody(fn.bodyTokens, extraScope, fnShadow, nextVisited, depth + 1)) {
                hit.add(m);
              }
            }
          }
        }
      }
      i++;
    }
    return hit;
  };

  // Analyze an `onClick={exprToks}` handler expression on a rendered `<button>` / `<Button>`.
  const collectTriggeredMutationsFromHandler = (exprToks, extraScope, shadowed, visited = new Set(), depth = 0) => {
    const hit = new Set();
    if (!exprToks || exprToks.length === 0 || depth > 6) return hit;
    const slice = unwrapParens(exprToks);
    if (slice.length === 0) return hit;

    // 1. Inline arrow or function expression: `onClick={() => drain.mutate(m.id)}` / `onClick={function() { ... }}`
    const fn = parseFunctionLike(slice);
    if (fn) {
      const fnShadow = new Set(shadowed);
      for (const p of fn.params) fnShadow.add(p);
      return collectTriggeredMutationsFromBody(fn.bodyTokens, extraScope, fnShadow, visited, depth + 1);
    }

    // 2. Named callback identifier: `onClick={handleDrain}`
    if (slice.length === 1 && slice[0].type === "ident") {
      const name = slice[0].value;
      if (visited.has(name)) return hit;
      const isParamShadow = shadowed.has(name) && !(extraScope && extraScope.has(name));
      const targetToks = isParamShadow ? null : lookupBinding(name, extraScope);
      if (targetToks) {
        const nextVisited = new Set(visited);
        nextVisited.add(name);
        return collectTriggeredMutationsFromHandler(targetToks, extraScope, shadowed, nextVisited, depth + 1);
      }
      return hit;
    }

    // 3. Direct `<mut>.mutate.bind(...)` or `<mut>.mutateAsync.bind(...)`
    if (
      slice[0].type === "ident" &&
      mutations.has(slice[0].value) &&
      !shadowed.has(slice[0].value) &&
      slice[1]?.type === "punct" &&
      slice[1].value === "." &&
      slice[2]?.type === "ident" &&
      (slice[2].value === "mutate" || slice[2].value === "mutateAsync") &&
      slice[3]?.type === "punct" &&
      slice[3].value === "." &&
      slice[4]?.type === "ident" &&
      slice[4].value === "bind" &&
      slice[5]?.type === "punct" &&
      slice[5].value === "("
    ) {
      hit.add(slice[0].value);
      return hit;
    }

    // 4. Handler factory call: `onClick={makeDrainHandler(m.id)}` where `makeDrainHandler` returns an arrow/function calling `<mut>.mutate(...)`
    if (slice[0].type === "ident" && slice[1]?.type === "punct" && slice[1].value === "(") {
      const pEnd = findMatching(slice, 1, "(", ")");
      if (pEnd === slice.length - 1) {
        const fname = slice[0].value;
        if (!visited.has(fname)) {
          const targetToks = lookupBinding(fname, extraScope);
          const factoryFn = targetToks ? parseFunctionLike(targetToks) : null;
          if (factoryFn) {
            const nextVisited = new Set(visited);
            nextVisited.add(fname);
            const factoryShadow = new Set(shadowed);
            for (const p of factoryFn.params) factoryShadow.add(p);
            const retExprs = factoryFn.isBlock ? parseBlockTopLevel(factoryFn.bodyTokens).returnExprs : [factoryFn.bodyTokens];
            for (const re of retExprs) {
              for (const m of collectTriggeredMutationsFromHandler(re, extraScope, factoryShadow, nextVisited, depth + 1)) {
                hit.add(m);
              }
            }
          }
        }
      }
    }

    return hit;
  };

  // Walk ONLY rendered JSX returned from MachineActionsCard (plus rendered local JSX bindings & subcomponents).
  const walkRenderedJsx = (jsxToks, extraScope, shadowed, visitedRefs = new Set(), depth = 0) => {
    if (!jsxToks || jsxToks.length === 0 || depth > 6) return;
    let i = 0;
    while (i < jsxToks.length) {
      const t = jsxToks[i];

      // Handle `.map((m) => ...)` / `.flatMap((m) => ...)` inline callbacks inside returned JSX.
      if (
        t.type === "punct" &&
        t.value === "." &&
        jsxToks[i + 1]?.type === "ident" &&
        (jsxToks[i + 1].value === "map" || jsxToks[i + 1].value === "flatMap") &&
        jsxToks[i + 2]?.type === "punct" &&
        jsxToks[i + 2].value === "("
      ) {
        const callEnd = findMatching(jsxToks, i + 2, "(", ")");
        if (callEnd > i + 2) {
          const args = splitTopLevelArgs(jsxToks, i + 2, callEnd);
          const cbFn = args[0] ? parseFunctionLike(args[0]) : null;
          if (cbFn) {
            const cbShadow = new Set(shadowed);
            for (const p of cbFn.params) cbShadow.add(p);
            if (cbFn.isBlock) {
              const cbParsed = parseBlockTopLevel(cbFn.bodyTokens);
              const cbScope = new Map(extraScope || []);
              for (const [k, v] of cbParsed.bindings.entries()) {
                cbScope.set(k, v);
              }
              for (const re of cbParsed.returnExprs) {
                walkRenderedJsx(re, cbScope, cbShadow, visitedRefs, depth + 1);
              }
            } else {
              walkRenderedJsx(cbFn.bodyTokens, extraScope, cbShadow, visitedRefs, depth + 1);
            }
          }
          i = callEnd + 1;
          continue;
        }
      }

      // Interpolated JSX expression `{rows}` where `rows` is a local binding containing JSX.
      if (t.type === "punct" && t.value === "{") {
        const bEnd = findMatching(jsxToks, i, "{", "}");
        if (bEnd > i) {
          const inner = unwrapParens(jsxToks.slice(i + 1, bEnd));
          if (inner.length === 1 && inner[0].type === "ident" && !visitedRefs.has(inner[0].value)) {
            const ref = lookupBinding(inner[0].value, extraScope);
            if (ref && !parseFunctionLike(ref)) {
              const nextVisited = new Set(visitedRefs);
              nextVisited.add(inner[0].value);
              walkRenderedJsx(ref, extraScope, shadowed, nextVisited, depth + 1);
            }
          }
        }
      }

      // Parse JSX opening tag `<Tag ...>`
      if (t.type === "punct" && t.value === "<" && jsxToks[i + 1]?.type === "ident") {
        const tag = parseJsxOpeningTag(jsxToks, i);
        if (tag) {
          if (tag.tagName === "ErrorAlert") {
            const errAttr = tag.attrs.get("error");
            if (errAttr && errAttr.kind === "expr") {
              const es = errAttr.tokens;
              for (let k = 0; k + 2 < es.length; k++) {
                const isMember = k > 0 && es[k - 1].type === "punct" && es[k - 1].value === ".";
                if (
                  !isMember &&
                  es[k].type === "ident" &&
                  mutations.has(es[k].value) &&
                  !shadowed.has(es[k].value) &&
                  es[k + 1].type === "punct" &&
                  es[k + 1].value === "." &&
                  es[k + 2].type === "ident" &&
                  es[k + 2].value === "error"
                ) {
                  mutations.get(es[k].value).hasErrorAlert = true;
                }
              }
            }
          } else if (tag.tagName === "button" || tag.tagName === "Button") {
            hasButtonJsx = true;
            const onClickAttr = tag.attrs.get("onClick");
            if (onClickAttr && onClickAttr.kind === "expr") {
              const triggered = collectTriggeredMutationsFromHandler(onClickAttr.tokens, extraScope, shadowed);
              for (const m of triggered) {
                mutations.get(m).hasMutateTrigger = true;
              }
            }
          } else if (/^[A-Z]/.test(tag.tagName) && !visitedRefs.has(`jsx:${tag.tagName}`)) {
            // If a local helper component is rendered (e.g. `<MachineRow onDrain={(id) => drain.mutate(id)} />`),
            // inspect its returned JSX with passed props bound into its scope.
            const subToks = lookupBinding(tag.tagName, extraScope);
            const subFn = subToks ? parseFunctionLike(subToks) : null;
            if (subFn) {
              const nextVisited = new Set(visitedRefs);
              nextVisited.add(`jsx:${tag.tagName}`);
              const subScope = new Map(extraScope || []);
              const subShadow = new Set(shadowed);
              for (const p of subFn.params) {
                subShadow.add(p);
              }
              for (const [propName, propVal] of tag.attrs.entries()) {
                if (propVal.kind === "expr") {
                  subScope.set(propName, propVal.tokens);
                }
              }
              const subParsed = subFn.isBlock
                ? parseBlockTopLevel(subFn.bodyTokens)
                : { bindings: new Map(), returnExprs: [subFn.bodyTokens] };
              for (const [k, v] of subParsed.bindings.entries()) {
                subScope.set(k, v);
              }
              for (const re of subParsed.returnExprs) {
                walkRenderedJsx(re, subScope, subShadow, nextVisited, depth + 1);
              }
            }
          }

          // Also walk any JSX inside props (e.g. Base UI `render={<Button onClick={...} />}`), skipping `onClick` already checked.
          for (const [attrName, attrVal] of tag.attrs.entries()) {
            if (attrName !== "onClick" && attrVal.kind === "expr" && attrVal.tokens.some((tk) => tk.type === "punct" && tk.value === "<")) {
              walkRenderedJsx(attrVal.tokens, extraScope, shadowed, visitedRefs, depth + 1);
            }
          }

          i = tag.endIdx + 1;
          continue;
        }
      }
      i++;
    }
  };

  for (const retExpr of compParsed.returnExprs) {
    walkRenderedJsx(retExpr, null, new Set());
  }

  if (hasManualMemo) failures.push("forbidden manual useMemo/useCallback call found (rely on React Compiler)");
  if (hasAsChild) failures.push("forbidden Radix asChild prop found (use Base UI render prop)");
  if (!hasFilterCall) failures.push("missing machines.filter(...) implementation");
  if (!hasButtonJsx) failures.push("missing Drain button element");

  const validMut = Array.from(mutations.values()).find(
    (m) => m.hasToastErrorFalse && m.hasDrainWithTenantHeader && m.hasErrorAlert && m.hasMutateTrigger,
  );
  if (!validMut) {
    if (mutations.size === 0) {
      failures.push("missing named useApiMutation(...) binding");
    } else {
      const drainMuts = Array.from(mutations.values()).filter((m) => m.hasDrainWithTenantHeader);
      if (drainMuts.length === 0) {
        failures.push("no useApiMutation binding calls api.machines.drainMachine with explicit tenantHeaders/X-OpenGent-Tenant");
      } else {
        const dm = drainMuts[0];
        if (!dm.hasToastErrorFalse) failures.push(`drain mutation '${dm.varName}' missing toastError: false`);
        if (!dm.hasErrorAlert) failures.push(`drain mutation '${dm.varName}' missing inline <ErrorAlert error={${dm.varName}.error} />`);
        if (!dm.hasMutateTrigger) failures.push(`drain mutation '${dm.varName}' missing button onClick handler calling ${dm.varName}.mutate/mutateAsync`);
      }
    }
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

// Safe ReDoS-guarded RegExp builder for static AST evaluation (no eval/vm/host code).
function compileSafeRegex(pattern, flags = "") {
  if (typeof pattern !== "string" || pattern.length > 200) {
    throw new Error("regex pattern exceeds safety limit");
  }
  if (/\\[1-9]|\\k</.test(pattern)) {
    throw new Error("regex backreferences are disallowed");
  }
  // Reject adjacent unbounded wildcard quantifiers (e.g. `.*.*`, `.+.+`, `.*.+`, `.+.*`).
  if (/\.[+*]\??\.[+*]/.test(pattern)) {
    throw new Error("regex contains ambiguous adjacent wildcard quantifiers");
  }
  // Reject quantified alternations `(a|aa)+`, `(a|a?)+`, nested quantifiers `(a+)+`, `(a?)+`,
  // lookarounds `(?=...)`/`(?!...)`/`(?<=...)`/`(?<!...)`, and huge `{m,n}` bounds.
  let inClass = false;
  const groupStack = [];
  for (let i = 0; i < pattern.length; i++) {
    const ch = pattern[i];
    if (ch === "\\" && i + 1 < pattern.length) {
      i++;
      continue;
    }
    if (ch === "[") {
      inClass = true;
      continue;
    }
    if (ch === "]") {
      inClass = false;
      continue;
    }
    if (inClass) continue;
    if (ch === "(") {
      if (pattern[i + 1] === "?") {
        if (pattern[i + 2] === ":") {
          i += 2;
        } else if (
          pattern[i + 2] === "<" &&
          pattern[i + 3] !== "=" &&
          pattern[i + 3] !== "!"
        ) {
          const endName = pattern.indexOf(">", i + 3);
          if (endName < 0) throw new Error("unterminated named regex group");
          i = endName;
        } else {
          throw new Error("regex lookarounds and unsupported group modifiers are disallowed");
        }
      }
      groupStack.push({ hasQuantifier: false, hasAlt: false });
    } else if (ch === ")") {
      if (groupStack.length === 0) throw new Error("unbalanced regex group");
      const g = groupStack.pop();
      const next = pattern[i + 1];
      const nextRepeat = next === "+" || next === "*" || next === "{";
      if ((g.hasQuantifier || g.hasAlt) && nextRepeat) {
        throw new Error("regex contains quantified alternation or nested quantifier");
      }
      if (groupStack.length > 0) {
        const parent = groupStack[groupStack.length - 1];
        if (g.hasQuantifier || nextRepeat || next === "?") parent.hasQuantifier = true;
        if (g.hasAlt) parent.hasAlt = true;
      }
    } else if (ch === "|") {
      if (groupStack.length > 0) {
        groupStack[groupStack.length - 1].hasAlt = true;
      }
    } else if (ch === "+" || ch === "*" || ch === "?" || ch === "{") {
      if (ch === "{") {
        const closeBrace = pattern.indexOf("}", i + 1);
        if (closeBrace > i + 1) {
          const body = pattern.slice(i + 1, closeBrace);
          const m = /^(\d+)(?:,(\d*))?$/.exec(body);
          if (m && (Number(m[1]) > 50 || (m[2] && Number(m[2]) > 50))) {
            throw new Error("regex repetition bound exceeds safety limit");
          }
        }
      }
      if (groupStack.length > 0) {
        groupStack[groupStack.length - 1].hasQuantifier = true;
      }
    }
  }
  if (inClass || groupStack.length > 0) {
    throw new Error("unterminated regex group or character class");
  }
  const cleanFlags = String(flags || "").replace(/[^gimsuy]/g, "");
  return { __kind: "Regex", re: new RegExp(pattern, cleanFlags) };
}

// Pure recursive-descent parser for the static TypeScript subset of routeNamespaces.ts.
function parseTsRouteModule(tokens) {
  let pos = 0;
  const peek = (off = 0) => tokens[pos + off] || null;
  const next = () => tokens[pos++] || null;
  const isPunct = (val, off = 0) => {
    const t = peek(off);
    return t !== null && t.type === "punct" && t.value === val;
  };
  const isIdent = (val, off = 0) => {
    const t = peek(off);
    return t !== null && t.type === "ident" && (val === undefined || t.value === val);
  };
  const expectPunct = (val) => {
    if (!isPunct(val)) throw new Error(`expected '${val}' at token ${pos} (got ${JSON.stringify(peek())})`);
    return next();
  };
  const consumeSemi = () => {
    while (isPunct(";")) next();
  };

  const skipTypeUntil = (stopFn) => {
    let pd = 0;
    let bd = 0;
    let sd = 0;
    let ad = 0;
    while (pos < tokens.length) {
      if (pd === 0 && bd === 0 && sd === 0 && ad === 0 && stopFn()) return;
      const t = peek();
      if (t.type === "punct") {
        if (t.value === "(") pd++;
        else if (t.value === ")") {
          if (pd === 0) return;
          pd--;
        } else if (t.value === "{") bd++;
        else if (t.value === "}") {
          if (bd === 0) return;
          bd--;
        } else if (t.value === "[") sd++;
        else if (t.value === "]") {
          if (sd === 0) return;
          sd--;
        } else if (t.value === "<") ad++;
        else if (t.value === ">") {
          const prev = tokens[pos - 1];
          if (!(prev?.type === "punct" && prev.value === "=") && ad > 0) ad--;
        }
      }
      pos++;
    }
  };

  const trySkipGenericArgsBeforeParen = () => {
    if (!isPunct("<")) return false;
    const saved = pos;
    let ad = 0;
    while (pos < tokens.length) {
      const t = peek();
      if (t.type === "punct" && (t.value === ";" || t.value === "{")) {
        pos = saved;
        return false;
      }
      if (t.type === "punct" && t.value === "<") ad++;
      else if (t.type === "punct" && t.value === ">") {
        ad--;
        if (ad === 0) {
          pos++;
          if (isPunct("(")) return true;
          pos = saved;
          return false;
        }
      }
      pos++;
    }
    pos = saved;
    return false;
  };

  const parseParamList = () => {
    expectPunct("(");
    const params = [];
    while (pos < tokens.length && !isPunct(")")) {
      let rest = false;
      if (isPunct(".") && isPunct(".", 1) && isPunct(".", 2)) {
        rest = true;
        pos += 3;
      }
      if (!isIdent()) break;
      const name = next().value;
      if (isPunct("?")) next();
      if (isPunct(":")) {
        next();
        skipTypeUntil(() => isPunct(",") || isPunct(")") || (isPunct("=") && !isPunct(">", 1)));
      }
      let defaultExpr = null;
      if (isPunct("=") && !isPunct(">", 1)) {
        next();
        defaultExpr = parseExpr();
      }
      params.push({ name, rest, defaultExpr });
      if (isPunct(",")) next();
    }
    expectPunct(")");
    return params;
  };

  const parseBlock = () => {
    expectPunct("{");
    const body = [];
    while (pos < tokens.length && !isPunct("}")) {
      if (isPunct(";")) {
        next();
        continue;
      }
      body.push(parseStmt());
    }
    expectPunct("}");
    return { type: "Block", body };
  };

  const parseFunctionDecl = (exported = false) => {
    next(); // `function`
    const name = isIdent() ? next().value : "";
    if (isPunct("<")) skipTypeUntil(() => isPunct("("));
    const params = parseParamList();
    if (isPunct(":")) {
      next();
      skipTypeUntil(() => isPunct("{"));
    }
    const body = parseBlock();
    return { type: "FuncDecl", name, params, body, exported };
  };

  const parseVarDecl = (exported = false) => {
    const kind = next().value; // const | let | var
    const decls = [];
    while (pos < tokens.length) {
      let pattern;
      if (isPunct("[")) {
        next();
        const elems = [];
        while (pos < tokens.length && !isPunct("]")) {
          if (isPunct(",")) {
            elems.push(null);
            next();
            continue;
          }
          if (isIdent()) elems.push(next().value);
          if (isPunct(",")) next();
        }
        expectPunct("]");
        pattern = { type: "ArrayPat", elems };
      } else if (isIdent()) {
        pattern = { type: "IdentPat", name: next().value };
      } else {
        throw new Error(`unexpected variable binding token ${JSON.stringify(peek())}`);
      }
      if (isPunct(":")) {
        next();
        skipTypeUntil(() => (isPunct("=") && !isPunct(">", 1)) || isPunct(",") || isPunct(";"));
      }
      let init = null;
      if (isPunct("=") && !isPunct(">", 1)) {
        next();
        init = parseExpr();
      }
      decls.push({ pattern, init });
      if (isPunct(",")) {
        next();
        continue;
      }
      break;
    }
    consumeSemi();
    return { type: "VarDecl", kind, decls, exported };
  };

  const parseStmt = () => {
    if (isIdent("import")) {
      next();
      while (pos < tokens.length && !isPunct(";")) {
        if (peek().type === "string" && (!peek(1) || peek(1).line > peek().line || isPunct(";", 1))) {
          next();
          break;
        }
        next();
      }
      consumeSemi();
      return { type: "Noop" };
    }
    if (isIdent("type") && isIdent(undefined, 1) && (isPunct("=", 2) || isPunct("<", 2))) {
      next();
      skipTypeUntil(() => isPunct(";"));
      consumeSemi();
      return { type: "Noop" };
    }
    if (isIdent("interface") && isIdent(undefined, 1)) {
      next();
      skipTypeUntil(() => isPunct("{"));
      if (isPunct("{")) {
        const bEnd = findMatching(tokens, pos, "{", "}");
        pos = bEnd > 0 ? bEnd + 1 : tokens.length;
      }
      return { type: "Noop" };
    }
    if (isIdent("export")) {
      next();
      if (isIdent("type")) {
        next();
        skipTypeUntil(() => isPunct(";"));
        consumeSemi();
        return { type: "Noop" };
      }
      if (isIdent("function")) return parseFunctionDecl(true);
      if (isIdent("const") || isIdent("let") || isIdent("var")) return parseVarDecl(true);
      if (isPunct("{")) {
        next();
        const specs = [];
        while (pos < tokens.length && !isPunct("}")) {
          if (isIdent()) {
            const local = next().value;
            let exportedName = local;
            if (isIdent("as") && isIdent(undefined, 1)) {
              next();
              exportedName = next().value;
            }
            specs.push({ local, exported: exportedName });
          }
          if (isPunct(",")) next();
        }
        expectPunct("}");
        consumeSemi();
        return { type: "ExportNamed", specs };
      }
      if (isIdent("default")) {
        next();
        if (isIdent("function")) return parseFunctionDecl(false);
        parseExpr();
        consumeSemi();
        return { type: "Noop" };
      }
    }
    if (isIdent("function")) return parseFunctionDecl(false);
    if (isIdent("const") || isIdent("let") || isIdent("var")) return parseVarDecl(false);
    if (isPunct("{")) return parseBlock();
    if (isIdent("if")) {
      next();
      expectPunct("(");
      const test = parseExpr();
      expectPunct(")");
      const consequent = parseStmt();
      let alternate = null;
      if (isIdent("else")) {
        next();
        alternate = parseStmt();
      }
      return { type: "If", test, consequent, alternate };
    }
    if (isIdent("switch")) {
      next();
      expectPunct("(");
      const disc = parseExpr();
      expectPunct(")");
      expectPunct("{");
      const cases = [];
      while (pos < tokens.length && !isPunct("}")) {
        if (isIdent("case")) {
          next();
          const test = parseExpr();
          expectPunct(":");
          const body = [];
          while (pos < tokens.length && !isIdent("case") && !isIdent("default") && !isPunct("}")) {
            if (isPunct(";")) {
              next();
              continue;
            }
            body.push(parseStmt());
          }
          cases.push({ test, body });
        } else if (isIdent("default")) {
          next();
          expectPunct(":");
          const body = [];
          while (pos < tokens.length && !isIdent("case") && !isIdent("default") && !isPunct("}")) {
            if (isPunct(";")) {
              next();
              continue;
            }
            body.push(parseStmt());
          }
          cases.push({ test: null, body });
        } else {
          break;
        }
      }
      expectPunct("}");
      return { type: "Switch", disc, cases };
    }
    if (isIdent("for")) {
      next();
      expectPunct("(");
      if (isIdent("const") || isIdent("let") || isIdent("var")) next();
      const varName = isIdent() ? next().value : "_";
      if (isIdent("of")) {
        next();
        const iter = parseExpr();
        expectPunct(")");
        const body = parseStmt();
        return { type: "ForOf", varName, iter, body };
      }
      throw new Error("unsupported for-loop form in routeNamespaces.ts");
    }
    if (isIdent("return")) {
      const retTok = next();
      if (isPunct(";") || isPunct("}") || !peek() || peek().line > retTok.line) {
        consumeSemi();
        return { type: "Return", arg: null };
      }
      const arg = parseExpr();
      consumeSemi();
      return { type: "Return", arg };
    }
    if (isIdent("break")) {
      next();
      consumeSemi();
      return { type: "Break" };
    }
    const expr = parseExpr();
    consumeSemi();
    return { type: "ExprStmt", expr };
  };

  const parseExpr = () => parseAssign();

  const parseAssign = () => {
    const left = parseTernary();
    if (isPunct("=") && !isPunct("=", 1) && !isPunct(">", 1)) {
      next();
      const right = parseAssign();
      return { type: "Assign", left, right };
    }
    return left;
  };

  const parseTernary = () => {
    const test = parseNullishOr();
    if (isPunct("?") && !isPunct(".", 1) && !isPunct("?", 1)) {
      next();
      const consequent = parseExpr();
      expectPunct(":");
      const alternate = parseTernary();
      return { type: "Ternary", test, consequent, alternate };
    }
    return test;
  };

  const parseNullishOr = () => {
    let left = parseAnd();
    while (true) {
      if (isPunct("|") && isPunct("|", 1)) {
        pos += 2;
        left = { type: "Logical", op: "||", left, right: parseAnd() };
      } else if (isPunct("?") && isPunct("?", 1)) {
        pos += 2;
        left = { type: "Logical", op: "??", left, right: parseAnd() };
      } else {
        break;
      }
    }
    return left;
  };

  const parseAnd = () => {
    let left = parseEquality();
    while (isPunct("&") && isPunct("&", 1)) {
      pos += 2;
      left = { type: "Logical", op: "&&", left, right: parseEquality() };
    }
    return left;
  };

  const parseEquality = () => {
    let left = parseRelational();
    while (true) {
      if (isPunct("=") && isPunct("=", 1) && isPunct("=", 2)) {
        pos += 3;
        left = { type: "Binary", op: "===", left, right: parseRelational() };
      } else if (isPunct("!") && isPunct("=", 1) && isPunct("=", 2)) {
        pos += 3;
        left = { type: "Binary", op: "!==", left, right: parseRelational() };
      } else if (isPunct("=") && isPunct("=", 1)) {
        pos += 2;
        left = { type: "Binary", op: "==", left, right: parseRelational() };
      } else if (isPunct("!") && isPunct("=", 1)) {
        pos += 2;
        left = { type: "Binary", op: "!=", left, right: parseRelational() };
      } else {
        break;
      }
    }
    return left;
  };

  const parseRelational = () => {
    let left = parseAdditive();
    while (true) {
      if (isPunct("<") && isPunct("=", 1)) {
        pos += 2;
        left = { type: "Binary", op: "<=", left, right: parseAdditive() };
      } else if (isPunct(">") && isPunct("=", 1)) {
        pos += 2;
        left = { type: "Binary", op: ">=", left, right: parseAdditive() };
      } else if (isPunct("<")) {
        pos += 1;
        left = { type: "Binary", op: "<", left, right: parseAdditive() };
      } else if (isPunct(">")) {
        pos += 1;
        left = { type: "Binary", op: ">", left, right: parseAdditive() };
      } else {
        break;
      }
    }
    return left;
  };

  const parseAdditive = () => {
    let left = parseUnary();
    while (isPunct("+") || isPunct("-")) {
      const op = next().value;
      left = { type: "Binary", op, left, right: parseUnary() };
    }
    return left;
  };

  const parseUnary = () => {
    if (isPunct("!") || isPunct("-") || isPunct("+")) {
      const op = next().value;
      return { type: "Unary", op, arg: parseUnary() };
    }
    if (isIdent("typeof")) {
      next();
      return { type: "Unary", op: "typeof", arg: parseUnary() };
    }
    if (isIdent("new")) {
      next();
      let callee = parsePrimary();
      while (isPunct(".")) {
        next();
        const prop = next().value;
        callee = { type: "Member", object: callee, property: prop, computed: false, optional: false };
      }
      trySkipGenericArgsBeforeParen();
      const args = [];
      if (isPunct("(")) {
        next();
        while (pos < tokens.length && !isPunct(")")) {
          if (isPunct(".") && isPunct(".", 1) && isPunct(".", 2)) {
            pos += 3;
            args.push({ type: "Spread", arg: parseExpr() });
          } else {
            args.push(parseExpr());
          }
          if (isPunct(",")) next();
        }
        expectPunct(")");
      }
      return parsePostfix({ type: "New", callee, args });
    }
    return parsePostfix(parsePrimary());
  };

  const parsePostfix = (expr) => {
    while (pos < tokens.length) {
      if (isPunct("?") && isPunct(".", 1)) {
        pos += 2;
        if (isPunct("[")) {
          next();
          const idx = parseExpr();
          expectPunct("]");
          expr = { type: "Member", object: expr, property: idx, computed: true, optional: true };
        } else if (isPunct("(")) {
          const args = parseCallArgs();
          expr = { type: "Call", callee: expr, args, optional: true };
        } else if (isIdent()) {
          expr = { type: "Member", object: expr, property: next().value, computed: false, optional: true };
        }
        continue;
      }
      if (isPunct(".")) {
        next();
        const prop = next().value;
        expr = { type: "Member", object: expr, property: prop, computed: false, optional: false };
        continue;
      }
      if (isPunct("[")) {
        next();
        const idx = parseExpr();
        expectPunct("]");
        expr = { type: "Member", object: expr, property: idx, computed: true, optional: false };
        continue;
      }
      if (isPunct("<") && trySkipGenericArgsBeforeParen()) {
        const args = parseCallArgs();
        expr = { type: "Call", callee: expr, args, optional: false };
        continue;
      }
      if (isPunct("(") && peek().line === tokens[pos - 1]?.line) {
        const args = parseCallArgs();
        expr = { type: "Call", callee: expr, args, optional: false };
        continue;
      }
      if (isIdent("as") || isIdent("satisfies")) {
        next();
        skipTypeUntil(
          () =>
            isPunct(";") ||
            isPunct(",") ||
            isPunct(")") ||
            isPunct("]") ||
            isPunct("}") ||
            isPunct("?") ||
            isPunct(":") ||
            (isPunct("|") && isPunct("|", 1)) ||
            (isPunct("&") && isPunct("&", 1)),
        );
        continue;
      }
      break;
    }
    return expr;
  };

  const parseCallArgs = () => {
    expectPunct("(");
    const args = [];
    while (pos < tokens.length && !isPunct(")")) {
      if (isPunct(".") && isPunct(".", 1) && isPunct(".", 2)) {
        pos += 3;
        args.push({ type: "Spread", arg: parseExpr() });
      } else {
        args.push(parseExpr());
      }
      if (isPunct(",")) next();
    }
    expectPunct(")");
    return args;
  };

  const isArrowAtCurrentParen = () => {
    const pEnd = findMatching(tokens, pos, "(", ")");
    if (pEnd < 0) return false;
    let k = pEnd + 1;
    if (tokens[k]?.type === "punct" && tokens[k].value === ":") {
      k = skipTypeAnnotationUntil(
        tokens,
        k + 1,
        (ts, idx) =>
          (ts[idx].type === "punct" && ts[idx].value === "=" && ts[idx + 1]?.type === "punct" && ts[idx + 1].value === ">") ||
          (ts[idx].type === "punct" && ts[idx].value === ";") ||
          (ts[idx].type === "punct" && ts[idx].value === "{"),
      );
    }
    return tokens[k]?.type === "punct" && tokens[k].value === "=" && tokens[k + 1]?.type === "punct" && tokens[k + 1].value === ">";
  };

  const parsePrimary = () => {
    const t = peek();
    if (!t) throw new Error("unexpected EOF in expression");
    if (t.type === "string") {
      next();
      return { type: "Literal", value: t.value };
    }
    if (t.type === "number") {
      next();
      return { type: "Literal", value: Number(t.value.replace(/_/g, "")) };
    }
    if (t.type === "regex") {
      next();
      return { type: "RegexLit", pattern: t.pattern, flags: t.flags };
    }
    if (t.type === "ident") {
      if (t.value === "true") {
        next();
        return { type: "Literal", value: true };
      }
      if (t.value === "false") {
        next();
        return { type: "Literal", value: false };
      }
      if (t.value === "null") {
        next();
        return { type: "Literal", value: null };
      }
      if (t.value === "undefined") {
        next();
        return { type: "Literal", value: undefined };
      }
      if (t.value === "function") {
        const fn = parseFunctionDecl(false);
        return { type: "FuncExpr", params: fn.params, body: fn.body };
      }
      // Single-ident arrow: `p => ...`
      if (isPunct("=", 1) && isPunct(">", 2)) {
        const name = next().value;
        pos += 2;
        const body = isPunct("{") ? parseBlock() : parseExpr();
        return { type: "Arrow", params: [{ name, rest: false, defaultExpr: null }], body };
      }
      next();
      return { type: "Ident", name: t.value };
    }
    if (isPunct("(")) {
      if (isArrowAtCurrentParen()) {
        const params = parseParamList();
        if (isPunct(":")) {
          next();
          skipTypeUntil(() => isPunct("=") && isPunct(">", 1));
        }
        expectPunct("=");
        expectPunct(">");
        const body = isPunct("{") ? parseBlock() : parseExpr();
        return { type: "Arrow", params, body };
      }
      next();
      const inner = parseExpr();
      expectPunct(")");
      return inner;
    }
    if (isPunct("[")) {
      next();
      const elems = [];
      while (pos < tokens.length && !isPunct("]")) {
        if (isPunct(".") && isPunct(".", 1) && isPunct(".", 2)) {
          pos += 3;
          elems.push({ type: "Spread", arg: parseExpr() });
        } else {
          elems.push(parseExpr());
        }
        if (isPunct(",")) next();
      }
      expectPunct("]");
      return { type: "Array", elems };
    }
    if (isPunct("{")) {
      next();
      const props = [];
      while (pos < tokens.length && !isPunct("}")) {
        if (isPunct(".") && isPunct(".", 1) && isPunct(".", 2)) {
          pos += 3;
          props.push({ spread: true, value: parseExpr() });
        } else {
          let key;
          if (peek().type === "string" || peek().type === "ident" || peek().type === "number") {
            key = String(next().value);
          } else {
            throw new Error(`unexpected object key ${JSON.stringify(peek())}`);
          }
          if (isPunct(":")) {
            next();
            props.push({ spread: false, key, value: parseExpr() });
          } else {
            props.push({ spread: false, key, value: { type: "Ident", name: key } });
          }
        }
        if (isPunct(",")) next();
      }
      expectPunct("}");
      return { type: "Object", props };
    }
    throw new Error(`unexpected token in expression: ${JSON.stringify(t)}`);
  };

  const stmts = [];
  while (pos < tokens.length) {
    if (isPunct(";")) {
      next();
      continue;
    }
    stmts.push(parseStmt());
  }
  return stmts;
}

// Pure bounded AST evaluator for routeNamespaces.ts (ZERO eval/Function/vm/host globals).
function evalTsRouteModule(stmts) {
  const MAX_STEPS = 5000;
  const MAX_DEPTH = 12;
  let steps = 0;
  let callDepth = 0;

  const step = () => {
    steps++;
    if (steps > MAX_STEPS) throw new Error("static evaluation exceeded step budget");
  };

  const makeEnv = (parent = null) => ({ vars: new Map(), parent });
  const envGet = (env, name) => {
    for (let cur = env; cur; cur = cur.parent) {
      if (cur.vars.has(name)) return cur.vars.get(name);
    }
    if (name === "Array" || name === "Set" || name === "Map" || name === "Object" || name === "RegExp" || name === "String" || name === "Boolean") {
      return { __kind: "Builtin", name };
    }
    return undefined;
  };
  const envSet = (env, name, val) => {
    for (let cur = env; cur; cur = cur.parent) {
      if (cur.vars.has(name)) {
        cur.vars.set(name, val);
        return;
      }
    }
    env.vars.set(name, val);
  };

  const toIterableArray = (val) => {
    if (Array.isArray(val)) return val;
    if (val && typeof val === "object" && val.__kind === "Set") return [...val.items];
    if (typeof val === "string") return [...val];
    throw new Error("value is not iterable");
  };

  const evalArgs = (argNodes, env) => {
    const out = [];
    for (const a of argNodes) {
      if (a.type === "Spread") out.push(...toIterableArray(evalExpr(a.arg, env)));
      else out.push(evalExpr(a, env));
    }
    return out;
  };

  const callClosure = (fnVal, args) => {
    if (!fnVal || fnVal.__kind !== "Closure") {
      throw new Error("attempted to call non-function");
    }
    if (callDepth >= MAX_DEPTH) throw new Error("static evaluation exceeded recursion depth");
    callDepth++;
    try {
      const local = makeEnv(fnVal.env);
      for (let i = 0; i < fnVal.params.length; i++) {
        const p = fnVal.params[i];
        if (p.rest) {
          local.vars.set(p.name, args.slice(i));
        } else {
          const val = i < args.length && args[i] !== undefined ? args[i] : p.defaultExpr ? evalExpr(p.defaultExpr, local) : undefined;
          local.vars.set(p.name, val);
        }
      }
      if (fnVal.body.type === "Block") {
        const res = execBlock(fnVal.body.body, local);
        return res.kind === "return" ? res.value : undefined;
      }
      return evalExpr(fnVal.body, local);
    } finally {
      callDepth--;
    }
  };

  const callMethod = (obj, prop, args) => {
    if (obj && typeof obj === "object" && obj.__kind === "Builtin") {
      if (obj.name === "Array") {
        if (prop === "from") return toIterableArray(args[0]);
        if (prop === "isArray") return Array.isArray(args[0]);
      }
      if (obj.name === "Object") {
        const target = args[0];
        if (!target || typeof target !== "object" || target.__kind) return [];
        if (prop === "keys") return Object.keys(target);
        if (prop === "values") return Object.values(target);
        if (prop === "entries") return Object.entries(target);
      }
      throw new Error(`unsupported builtin method ${obj.name}.${prop}`);
    }
    if (typeof obj === "string") {
      switch (prop) {
        case "startsWith":
          return obj.startsWith(String(args[0] ?? ""), args[1]);
        case "endsWith":
          return obj.endsWith(String(args[0] ?? ""), args[1]);
        case "includes":
          return obj.includes(String(args[0] ?? ""), args[1]);
        case "indexOf":
          return obj.indexOf(String(args[0] ?? ""), args[1]);
        case "lastIndexOf":
          return obj.lastIndexOf(String(args[0] ?? ""), args[1]);
        case "slice":
          return obj.slice(args[0], args[1]);
        case "substring":
          return obj.substring(args[0], args[1]);
        case "trim":
          return obj.trim();
        case "toLowerCase":
          return obj.toLowerCase();
        case "toUpperCase":
          return obj.toUpperCase();
        case "split": {
          const sep = args[0];
          return obj.split(sep?.__kind === "Regex" ? sep.re : sep, args[1]);
        }
        case "match": {
          const pat = args[0];
          const re = pat?.__kind === "Regex" ? pat.re : compileSafeRegex(String(pat)).re;
          const m = obj.match(re);
          return m ? Array.from(m) : null;
        }
        case "replace": {
          const pat = args[0];
          const repl = String(args[1] ?? "");
          return obj.replace(pat?.__kind === "Regex" ? pat.re : String(pat), repl);
        }
        default:
          throw new Error(`unsupported string method .${prop}`);
      }
    }
    if (Array.isArray(obj)) {
      switch (prop) {
        case "includes":
          return obj.includes(args[0]);
        case "indexOf":
          return obj.indexOf(args[0]);
        case "concat": {
          const out = [...obj];
          for (const a of args) {
            if (Array.isArray(a)) out.push(...a);
            else out.push(a);
          }
          return out;
        }
        case "slice":
          return obj.slice(args[0], args[1]);
        case "push":
          return obj.push(...args);
        case "join":
          return obj.join(args[0]);
        case "flat":
          return obj.flat(args[0]);
        case "map":
          return obj.map((x, idx) => callClosure(args[0], [x, idx, obj]));
        case "filter":
          return obj.filter((x, idx) => Boolean(callClosure(args[0], [x, idx, obj])));
        case "some":
          return obj.some((x, idx) => Boolean(callClosure(args[0], [x, idx, obj])));
        case "every":
          return obj.every((x, idx) => Boolean(callClosure(args[0], [x, idx, obj])));
        case "find":
          return obj.find((x, idx) => Boolean(callClosure(args[0], [x, idx, obj])));
        default:
          throw new Error(`unsupported array method .${prop}`);
      }
    }
    if (obj && typeof obj === "object" && obj.__kind === "Set") {
      switch (prop) {
        case "add":
          if (!obj.items.includes(args[0])) obj.items.push(args[0]);
          return obj;
        case "has":
          return obj.items.includes(args[0]);
        case "delete": {
          const idx = obj.items.indexOf(args[0]);
          if (idx >= 0) {
            obj.items.splice(idx, 1);
            return true;
          }
          return false;
        }
        default:
          throw new Error(`unsupported Set method .${prop}`);
      }
    }
    if (obj && typeof obj === "object" && obj.__kind === "Map") {
      switch (prop) {
        case "get": {
          const entry = obj.entries.find(([k]) => k === args[0]);
          return entry ? entry[1] : undefined;
        }
        case "has":
          return obj.entries.some(([k]) => k === args[0]);
        case "set": {
          const entry = obj.entries.find(([k]) => k === args[0]);
          if (entry) entry[1] = args[1];
          else obj.entries.push([args[0], args[1]]);
          return obj;
        }
        case "entries":
          return obj.entries.map(([k, v]) => [k, v]);
        case "keys":
          return obj.entries.map(([k]) => k);
        case "values":
          return obj.entries.map(([, v]) => v);
        default:
          throw new Error(`unsupported Map method .${prop}`);
      }
    }
    if (obj && typeof obj === "object" && obj.__kind === "Regex") {
      switch (prop) {
        case "test":
          obj.re.lastIndex = 0;
          return obj.re.test(String(args[0] ?? ""));
        case "exec": {
          obj.re.lastIndex = 0;
          const m = obj.re.exec(String(args[0] ?? ""));
          return m ? Array.from(m) : null;
        }
        default:
          throw new Error(`unsupported RegExp method .${prop}`);
      }
    }
    if (obj && typeof obj === "object" && !obj.__kind && Object.prototype.hasOwnProperty.call(obj, prop)) {
      return callClosure(obj[prop], args);
    }
    throw new Error(`unsupported call on property .${prop}`);
  };

  const readProp = (obj, prop) => {
    if (obj === null || obj === undefined) return undefined;
    if (typeof obj === "string") {
      if (prop === "length") return obj.length;
      if (typeof prop === "number" || /^[0-9]+$/.test(String(prop))) return obj[Number(prop)];
      return undefined;
    }
    if (Array.isArray(obj)) {
      if (prop === "length") return obj.length;
      if (typeof prop === "number" || /^[0-9]+$/.test(String(prop))) return obj[Number(prop)];
      return undefined;
    }
    if (obj && typeof obj === "object" && obj.__kind === "Set") {
      if (prop === "size") return obj.items.length;
      return undefined;
    }
    if (obj && typeof obj === "object" && !obj.__kind) {
      if (prop === "__proto__" || prop === "constructor" || prop === "prototype") return undefined;
      if (Object.prototype.hasOwnProperty.call(obj, prop)) return obj[prop];
    }
    return undefined;
  };

  const evalExpr = (node, env) => {
    step();
    switch (node.type) {
      case "Literal":
        return node.value;
      case "RegexLit":
        return compileSafeRegex(node.pattern, node.flags);
      case "Ident":
        return envGet(env, node.name);
      case "Array": {
        const out = [];
        for (const el of node.elems) {
          if (el.type === "Spread") out.push(...toIterableArray(evalExpr(el.arg, env)));
          else out.push(evalExpr(el, env));
        }
        return out;
      }
      case "Object": {
        const out = Object.create(null);
        for (const p of node.props) {
          if (p.spread) {
            const v = evalExpr(p.value, env);
            if (v && typeof v === "object" && !v.__kind) {
              for (const k of Object.keys(v)) out[k] = v[k];
            }
          } else if (p.key !== "__proto__" && p.key !== "constructor" && p.key !== "prototype") {
            out[p.key] = evalExpr(p.value, env);
          }
        }
        return out;
      }
      case "Arrow":
      case "FuncExpr":
        return { __kind: "Closure", params: node.params, body: node.body, env };
      case "Unary": {
        const v = evalExpr(node.arg, env);
        if (node.op === "!") return !v;
        if (node.op === "-") return -v;
        if (node.op === "+") return +v;
        if (node.op === "typeof") return typeof v;
        throw new Error(`unsupported unary op ${node.op}`);
      }
      case "Logical": {
        const l = evalExpr(node.left, env);
        if (node.op === "||") return l ? l : evalExpr(node.right, env);
        if (node.op === "&&") return l ? evalExpr(node.right, env) : l;
        if (node.op === "??") return l !== null && l !== undefined ? l : evalExpr(node.right, env);
        throw new Error(`unsupported logical op ${node.op}`);
      }
      case "Binary": {
        const l = evalExpr(node.left, env);
        const r = evalExpr(node.right, env);
        switch (node.op) {
          case "===":
            return l === r;
          case "!==":
            return l !== r;
          case "==":
            return l == r;
          case "!=":
            return l != r;
          case "<":
            return l < r;
          case "<=":
            return l <= r;
          case ">":
            return l > r;
          case ">=":
            return l >= r;
          case "+":
            return l + r;
          case "-":
            return l - r;
          default:
            throw new Error(`unsupported binary op ${node.op}`);
        }
      }
      case "Ternary":
        return evalExpr(node.test, env) ? evalExpr(node.consequent, env) : evalExpr(node.alternate, env);
      case "Assign": {
        const v = evalExpr(node.right, env);
        if (node.left.type === "Ident") {
          envSet(env, node.left.name, v);
          return v;
        }
        throw new Error("unsupported assignment target");
      }
      case "Member": {
        const obj = evalExpr(node.object, env);
        if (node.optional && (obj === null || obj === undefined)) return undefined;
        const prop = node.computed ? evalExpr(node.property, env) : node.property;
        return readProp(obj, prop);
      }
      case "New": {
        const callee = evalExpr(node.callee, env);
        const args = evalArgs(node.args, env);
        if (callee?.__kind === "Builtin" && callee.name === "Set") {
          const items = [];
          if (args.length > 0 && args[0] !== undefined && args[0] !== null) {
            for (const x of toIterableArray(args[0])) {
              if (!items.includes(x)) items.push(x);
            }
          }
          return { __kind: "Set", items };
        }
        if (callee?.__kind === "Builtin" && callee.name === "Map") {
          const entries = [];
          if (args.length > 0 && args[0] !== undefined && args[0] !== null) {
            for (const pair of toIterableArray(args[0])) {
              if (Array.isArray(pair) && pair.length >= 2) {
                const existing = entries.find(([k]) => k === pair[0]);
                if (existing) existing[1] = pair[1];
                else entries.push([pair[0], pair[1]]);
              }
            }
          }
          return { __kind: "Map", entries };
        }
        if (callee?.__kind === "Builtin" && callee.name === "RegExp") {
          return compileSafeRegex(String(args[0] ?? ""), String(args[1] ?? ""));
        }
        throw new Error("unsupported constructor");
      }
      case "Call": {
        if (node.callee.type === "Member") {
          const obj = evalExpr(node.callee.object, env);
          if (node.callee.optional && (obj === null || obj === undefined)) return undefined;
          const prop = node.callee.computed ? evalExpr(node.callee.property, env) : node.callee.property;
          const args = evalArgs(node.args, env);
          return callMethod(obj, prop, args);
        }
        const fn = evalExpr(node.callee, env);
        if (node.optional && (fn === null || fn === undefined)) return undefined;
        const args = evalArgs(node.args, env);
        if (fn?.__kind === "Builtin") {
          if (fn.name === "String") return String(args[0] ?? "");
          if (fn.name === "Boolean") return Boolean(args[0]);
          if (fn.name === "RegExp") return compileSafeRegex(String(args[0] ?? ""), String(args[1] ?? ""));
        }
        return callClosure(fn, args);
      }
      default:
        throw new Error(`unsupported expression node ${node.type}`);
    }
  };

  const execStmt = (stmt, env) => {
    step();
    switch (stmt.type) {
      case "Noop":
      case "ExportNamed":
        return { kind: "normal" };
      case "FuncDecl":
        env.vars.set(stmt.name, { __kind: "Closure", params: stmt.params, body: stmt.body, env });
        return { kind: "normal" };
      case "VarDecl":
        for (const d of stmt.decls) {
          const v = d.init ? evalExpr(d.init, env) : undefined;
          if (d.pattern.type === "IdentPat") {
            env.vars.set(d.pattern.name, v);
          } else if (d.pattern.type === "ArrayPat") {
            const arr = Array.isArray(v) ? v : [];
            d.pattern.elems.forEach((nm, idx) => {
              if (nm) env.vars.set(nm, arr[idx]);
            });
          }
        }
        return { kind: "normal" };
      case "Block":
        return execBlock(stmt.body, makeEnv(env));
      case "If":
        if (evalExpr(stmt.test, env)) {
          return execStmt(stmt.consequent, env);
        }
        if (stmt.alternate) {
          return execStmt(stmt.alternate, env);
        }
        return { kind: "normal" };
      case "Switch": {
        const disc = evalExpr(stmt.disc, env);
        let matched = false;
        let defIdx = -1;
        for (let i = 0; i < stmt.cases.length; i++) {
          const c = stmt.cases[i];
          if (c.test === null) {
            defIdx = i;
            continue;
          }
          if (!matched && evalExpr(c.test, env) === disc) {
            matched = true;
          }
          if (matched) {
            const res = execBlock(c.body, env);
            if (res.kind === "return") return res;
            if (res.kind === "break") return { kind: "normal" };
          }
        }
        if (!matched && defIdx >= 0) {
          for (let i = defIdx; i < stmt.cases.length; i++) {
            const res = execBlock(stmt.cases[i].body, env);
            if (res.kind === "return") return res;
            if (res.kind === "break") return { kind: "normal" };
          }
        }
        return { kind: "normal" };
      }
      case "ForOf": {
        const items = toIterableArray(evalExpr(stmt.iter, env));
        for (const item of items) {
          const loopEnv = makeEnv(env);
          loopEnv.vars.set(stmt.varName, item);
          const res = execStmt(stmt.body, loopEnv);
          if (res.kind === "return") return res;
          if (res.kind === "break") break;
        }
        return { kind: "normal" };
      }
      case "Return":
        return { kind: "return", value: stmt.arg ? evalExpr(stmt.arg, env) : undefined };
      case "Break":
        return { kind: "break" };
      case "ExprStmt":
        evalExpr(stmt.expr, env);
        return { kind: "normal" };
      default:
        throw new Error(`unsupported statement node ${stmt.type}`);
    }
  };

  const execBlock = (body, env) => {
    // Hoist function declarations inside block first (JS semantics).
    for (const s of body) {
      if (s.type === "FuncDecl" && s.name) {
        env.vars.set(s.name, { __kind: "Closure", params: s.params, body: s.body, env });
      }
    }
    for (const s of body) {
      if (s.type === "FuncDecl") continue;
      const res = execStmt(s, env);
      if (res.kind !== "normal") return res;
    }
    return { kind: "normal" };
  };

  const moduleEnv = makeEnv(null);
  const exports = new Map();

  // Hoist top-level function declarations first.
  for (const s of stmts) {
    if (s.type === "FuncDecl" && s.name) {
      const fnVal = { __kind: "Closure", params: s.params, body: s.body, env: moduleEnv };
      moduleEnv.vars.set(s.name, fnVal);
      if (s.exported) exports.set(s.name, fnVal);
    }
  }
  for (const s of stmts) {
    if (s.type === "FuncDecl") continue;
    execStmt(s, moduleEnv);
    if (s.type === "VarDecl" && s.exported) {
      for (const d of s.decls) {
        if (d.pattern.type === "IdentPat") {
          exports.set(d.pattern.name, moduleEnv.vars.get(d.pattern.name));
        }
      }
    } else if (s.type === "ExportNamed") {
      for (const sp of s.specs) {
        exports.set(sp.exported, moduleEnv.vars.get(sp.local));
      }
    }
  }

  return { moduleEnv, exports, callClosure };
}

// B1 + S3: Pure static AST evaluation of exported routeNamespacesForPath (ZERO untrusted JS execution).
function staticCheckRouteNamespaces(rnSrc) {
  const failures = [];
  const tokens = tokenize(rnSrc, { allowRegex: true });
  if (!checkBalancedDelimiters(tokens)) {
    return ["routeNamespaces.ts has unbalanced delimiters"];
  }

  let stmts;
  try {
    stmts = parseTsRouteModule(tokens);
  } catch (err) {
    return [`routeNamespaces.ts static parse error: ${err.message}`];
  }

  let evaluated;
  try {
    evaluated = evalTsRouteModule(stmts);
  } catch (err) {
    return [`routeNamespaces.ts static evaluation error: ${err.message}`];
  }

  const { moduleEnv, exports, callClosure } = evaluated;

  // SHELL_NAMESPACES (const or export const) must NOT leak breakGlass globally!
  const shellNs = moduleEnv.vars.get("SHELL_NAMESPACES");
  if (Array.isArray(shellNs) && shellNs.includes("breakGlass")) {
    failures.push("SHELL_NAMESPACES must not include 'breakGlass' globally");
  }

  const routeFn = exports.get("routeNamespacesForPath");
  if (!routeFn || routeFn.__kind !== "Closure") {
    failures.push("routeNamespaces.ts missing exported callable routeNamespacesForPath");
    return failures;
  }

  const evalPath = (pathStr) => {
    try {
      const res = callClosure(routeFn, [pathStr]);
      if (!Array.isArray(res) || !res.every((x) => typeof x === "string")) {
        failures.push(`routeNamespacesForPath(${JSON.stringify(pathStr)}) did not return string[]`);
        return null;
      }
      return res;
    } catch (err) {
      failures.push(`routeNamespacesForPath(${JSON.stringify(pathStr)}) failed static eval: ${err.message}`);
      return null;
    }
  };

  // Detail route MUST include 'breakGlass' (and preserve shell namespaces when SHELL_NAMESPACES is defined).
  const detailNs = evalPath("/t/acme/instances/inst-1");
  if (detailNs) {
    if (!detailNs.includes("breakGlass")) {
      failures.push("routeNamespacesForPath('/t/acme/instances/inst-1') must include 'breakGlass'");
    }
    if (!detailNs.includes("instances")) {
      failures.push("routeNamespacesForPath('/t/acme/instances/inst-1') must include 'instances'");
    }
    if (Array.isArray(shellNs)) {
      for (const s of shellNs) {
        if (typeof s === "string" && s !== "breakGlass" && !detailNs.includes(s)) {
          failures.push(`routeNamespacesForPath('/t/acme/instances/inst-1') dropped shell namespace '${s}'`);
        }
      }
    }
  }

  // List route and unrelated routes MUST NOT preload 'breakGlass'.
  for (const nonDetailPath of ["/t/acme/instances", "/t/acme/machines", "/t/acme", "/"]) {
    const ns = evalPath(nonDetailPath);
    if (ns && ns.includes("breakGlass")) {
      failures.push(`routeNamespacesForPath(${JSON.stringify(nonDetailPath)}) must not preload 'breakGlass'`);
    }
  }

  return failures;
}

function checkRouteI18nAndTerminology(req) {
  const failures = [];
  const { routeNamespaces: rnPath, component: compPath, enUS: enPath, zhCN: zhPath } = req.paths;

  // 1. Pure static AST evaluation of exported routeNamespacesForPath (no VM/eval!)
  try {
    const rnSrc = readStrictUtf8(rnPath);
    failures.push(...staticCheckRouteNamespaces(rnSrc));
  } catch (err) {
    failures.push(`routeNamespaces.ts read error: ${err.message}`);
  }

  // 2. S2: Strict translation binding check on InstanceDetail.tsx
  try {
    const compSrc = readStrictUtf8(compPath);
    const tokens = tokenize(compSrc);
    if (!checkBalancedDelimiters(tokens)) {
      failures.push("InstanceDetail.tsx has unbalanced delimiters");
    }

    // Track explicit `import i18next from "i18next"` / `import * as i18next from "i18next"` aliases.
    const i18nObjNames = new Set();
    for (let i = 0; i < tokens.length; i++) {
      if (tokens[i].type === "ident" && tokens[i].value === "import") {
        let j = i + 1;
        let localName = "";
        if (tokens[j]?.type === "ident" && tokens[j].value !== "type") {
          localName = tokens[j].value;
        } else if (tokens[j]?.type === "punct" && tokens[j].value === "*" && tokens[j + 1]?.value === "as" && tokens[j + 2]?.type === "ident") {
          localName = tokens[j + 2].value;
        }
        while (j < tokens.length && tokens[j].type !== "string" && !(tokens[j].type === "punct" && tokens[j].value === ";")) j++;
        if (localName && tokens[j]?.type === "string" && tokens[j].value === "i18next") {
          i18nObjNames.add(localName);
        }
      }
    }

    const breakGlassDefaultTFns = new Set();
    const otherTFns = new Set();
    const breakGlassObjNames = new Set();
    const otherObjNames = new Set();
    let hasBreakGlassHook = false;
    let hasApprovalNoticeCall = false;

    for (let i = 0; i < tokens.length; i++) {
      const t = tokens[i];
      if (
        t.type === "ident" &&
        t.value === "useTranslation" &&
        tokens[i - 1]?.value !== "." &&
        tokens[i + 1]?.type === "punct" &&
        tokens[i + 1].value === "("
      ) {
        const closeP = findMatching(tokens, i + 1, "(", ")");
        if (closeP > i + 1) {
          const args = splitTopLevelArgs(tokens, i + 1, closeP);
          const arg0 = args[0] ? unwrapParens(args[0]) : [];
          let hasBg = false;
          let isDefaultBg = false;
          if (arg0.length >= 1 && arg0[0].type === "string") {
            hasBg = arg0[0].value === "breakGlass";
            isDefaultBg = hasBg;
          } else if (arg0.length >= 2 && arg0[0].type === "punct" && arg0[0].value === "[") {
            const arrEnd = findMatching(arg0, 0, "[", "]");
            if (arrEnd > 0) {
              const nsList = [];
              for (let k = 1; k < arrEnd; k++) {
                if (arg0[k].type === "string") nsList.push(arg0[k].value);
              }
              hasBg = nsList.includes("breakGlass");
              isDefaultBg = nsList[0] === "breakGlass";
            }
          }
          if (hasBg) hasBreakGlassHook = true;
          const fnSet = isDefaultBg ? breakGlassDefaultTFns : otherTFns;
          const objSet = isDefaultBg ? breakGlassObjNames : otherObjNames;

          if (tokens[i - 1]?.type === "punct" && tokens[i - 1].value === "=") {
            // Walk back across optional TS type annotation (`const x: Type = useTranslation(...)`).
            let lhsEnd = i - 2;
            let k = lhsEnd;
            let bd = 0;
            let pd = 0;
            let sd = 0;
            let ad = 0;
            while (k >= 0) {
              const tk = tokens[k];
              if (tk.type === "punct") {
                if (tk.value === "}") bd++;
                else if (tk.value === "{") {
                  if (bd === 0) break;
                  bd--;
                } else if (tk.value === ")") pd++;
                else if (tk.value === "(") {
                  if (pd === 0) break;
                  pd--;
                } else if (tk.value === "]") sd++;
                else if (tk.value === "[") {
                  if (sd === 0) break;
                  sd--;
                } else if (tk.value === ">" && !(tokens[k - 1]?.type === "punct" && tokens[k - 1].value === "=")) {
                  ad++;
                } else if (tk.value === "<") {
                  if (ad === 0) break;
                  ad--;
                } else if (bd === 0 && pd === 0 && sd === 0 && ad === 0 && tk.value === ":") {
                  lhsEnd = k - 1;
                  break;
                } else if (bd === 0 && pd === 0 && sd === 0 && ad === 0 && tk.value === ";") {
                  break;
                }
              } else if (bd === 0 && pd === 0 && sd === 0 && ad === 0 && tk.type === "ident" && (tk.value === "const" || tk.value === "let" || tk.value === "var")) {
                break;
              }
              k--;
            }

            if (tokens[lhsEnd]?.type === "ident") {
              objSet.add(tokens[lhsEnd].value);
            } else if (tokens[lhsEnd]?.type === "punct" && tokens[lhsEnd].value === "}") {
              let openB = lhsEnd;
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
                const props = parseObjectProperties(tokens, openB, lhsEnd);
                for (const p of props) {
                  if (p.spread) continue;
                  if (p.key === "t" && p.valueTokens[0]?.type === "ident") {
                    fnSet.add(p.valueTokens[0].value);
                  } else if (p.key === "i18n" && p.valueTokens[0]?.type === "ident") {
                    // `i18n.t(...)` does NOT default to the hook's namespace without explicit ns.
                    otherObjNames.add(p.valueTokens[0].value);
                  }
                }
              }
            } else if (tokens[lhsEnd]?.type === "punct" && tokens[lhsEnd].value === "]") {
              let openS = lhsEnd;
              let d = 0;
              while (openS >= 0) {
                if (tokens[openS].type === "punct" && tokens[openS].value === "]") d++;
                else if (tokens[openS].type === "punct" && tokens[openS].value === "[") {
                  d--;
                  if (d === 0) break;
                }
                openS--;
              }
              if (openS >= 0 && tokens[openS + 1]?.type === "ident") {
                fnSet.add(tokens[openS + 1].value);
              }
            }
          }
        }
      }
    }

    const argsMatchBreakGlassApproval = (args, defaultIsBreakGlass) => {
      if (!args || args.length === 0) return false;
      const arg0 = unwrapParens(args[0]);
      if (arg0.length !== 1 || arg0[0].type !== "string") return false;
      const key = arg0[0].value;
      if (key === "breakGlass:approvalNotice") return true;
      if (key !== "approvalNotice") return false;
      if (defaultIsBreakGlass) return true;
      if (args.length >= 2) {
        const arg1 = unwrapParens(args[1]);
        if (arg1[0]?.type === "punct" && arg1[0].value === "{") {
          const objEnd = findMatching(arg1, 0, "{", "}");
          if (objEnd > 0) {
            const props = parseObjectProperties(arg1, 0, objEnd);
            const nsProp = props.find((p) => !p.spread && p.key === "ns");
            if (nsProp && nsProp.valueTokens.length === 1 && nsProp.valueTokens[0].type === "string" && nsProp.valueTokens[0].value === "breakGlass") {
              return true;
            }
          }
        }
      }
      return false;
    };

    for (let i = 0; i < tokens.length; i++) {
      const t = tokens[i];
      const prev = tokens[i - 1];
      const isMemberProperty = prev?.type === "punct" && prev.value === ".";

      // 1. Bare identifier call `t(...)` — MUST NOT be a member property access (`other.t(...)` / `other?.t(...)`)!
      if (
        !isMemberProperty &&
        !(prev?.type === "ident" && (prev.value === "function" || prev.value === "new")) &&
        t.type === "ident" &&
        tokens[i + 1]?.type === "punct" &&
        tokens[i + 1].value === "("
      ) {
        const fnName = t.value;
        const openP = i + 1;
        if (breakGlassDefaultTFns.has(fnName) || otherTFns.has(fnName)) {
          const closeP = findMatching(tokens, openP, "(", ")");
          if (closeP > openP) {
            const args = splitTopLevelArgs(tokens, openP, closeP);
            if (argsMatchBreakGlassApproval(args, breakGlassDefaultTFns.has(fnName))) {
              hasApprovalNoticeCall = true;
            }
          }
        }
      }

      // 2. Member call `obj.t(...)`, `obj?.t(...)`, `obj["t"](...)`, `obj?.["t"](...)` — ONLY if `obj` is an explicit bound translator or imported `i18next`!
      if (!isMemberProperty && t.type === "ident") {
        let openP = -1;
        // `obj.t(`
        if (
          tokens[i + 1]?.type === "punct" &&
          tokens[i + 1].value === "." &&
          tokens[i + 2]?.type === "ident" &&
          tokens[i + 2].value === "t" &&
          tokens[i + 3]?.type === "punct" &&
          tokens[i + 3].value === "("
        ) {
          openP = i + 3;
        }
        // `obj?.t(`
        else if (
          tokens[i + 1]?.type === "punct" &&
          tokens[i + 1].value === "?" &&
          tokens[i + 2]?.type === "punct" &&
          tokens[i + 2].value === "." &&
          tokens[i + 3]?.type === "ident" &&
          tokens[i + 3].value === "t" &&
          tokens[i + 4]?.type === "punct" &&
          tokens[i + 4].value === "("
        ) {
          openP = i + 4;
        }
        // `obj["t"](`
        else if (
          tokens[i + 1]?.type === "punct" &&
          tokens[i + 1].value === "[" &&
          tokens[i + 2]?.type === "string" &&
          tokens[i + 2].value === "t" &&
          tokens[i + 3]?.type === "punct" &&
          tokens[i + 3].value === "]" &&
          tokens[i + 4]?.type === "punct" &&
          tokens[i + 4].value === "("
        ) {
          openP = i + 4;
        }
        // `obj?.["t"](`
        else if (
          tokens[i + 1]?.type === "punct" &&
          tokens[i + 1].value === "?" &&
          tokens[i + 2]?.type === "punct" &&
          tokens[i + 2].value === "." &&
          tokens[i + 3]?.type === "punct" &&
          tokens[i + 3].value === "[" &&
          tokens[i + 4]?.type === "string" &&
          tokens[i + 4].value === "t" &&
          tokens[i + 5]?.type === "punct" &&
          tokens[i + 5].value === "]" &&
          tokens[i + 6]?.type === "punct" &&
          tokens[i + 6].value === "("
        ) {
          openP = i + 6;
        }

        if (openP > 0) {
          const objName = t.value;
          const isBgObj = breakGlassObjNames.has(objName);
          const isOtherObj = otherObjNames.has(objName) || i18nObjNames.has(objName);
          if (isBgObj || isOtherObj) {
            const closeP = findMatching(tokens, openP, "(", ")");
            if (closeP > openP) {
              const args = splitTopLevelArgs(tokens, openP, closeP);
              if (argsMatchBreakGlassApproval(args, isBgObj)) {
                hasApprovalNoticeCall = true;
              }
            }
          }
        }
      }

      // 3. `<Trans i18nKey="approvalNotice" ns="breakGlass" />` or `<Trans i18nKey="breakGlass:approvalNotice" />`
      if (t.type === "punct" && t.value === "<" && tokens[i + 1]?.type === "ident" && tokens[i + 1].value === "Trans") {
        const tag = parseJsxOpeningTag(tokens, i);
        if (tag) {
          const extractStrAttr = (attr) => {
            if (!attr) return "";
            if (attr.kind === "string") return attr.value;
            if (attr.kind === "expr") {
              const u = unwrapParens(attr.tokens);
              if (u.length === 1 && u[0].type === "string") return u[0].value;
            }
            return "";
          };
          const keyVal = extractStrAttr(tag.attrs.get("i18nKey"));
          const nsVal = extractStrAttr(tag.attrs.get("ns"));
          if (keyVal === "breakGlass:approvalNotice" || (keyVal === "approvalNotice" && nsVal === "breakGlass")) {
            hasApprovalNoticeCall = true;
          }
        }
      }
    }

    if (!hasBreakGlassHook) {
      failures.push("InstanceDetail.tsx missing real useTranslation('breakGlass') call");
    }
    if (!hasApprovalNoticeCall) {
      failures.push("InstanceDetail.tsx missing translation call for 'approvalNotice' bound to breakGlass namespace");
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
