#!/usr/bin/env node
// Zero-compile Go test/fuzz/example function enumerator for CI sharding.
//
// Usage:
//   node scripts/ci/list-go-tests.mjs --pkg <importPath> [--optional] <go-list-tsv-file>
//   node scripts/ci/list-go-tests.mjs <file1_test.go> [file2_test.go ...]
//
// Input TSV format (one line per package from `go list -f`):
//   <ImportPath>\t<Dir>\t<comma-separated TestGoFiles>\t<comma-separated XTestGoFiles>
//
// Matches `go test -list '.*'` discovery rules for Test*, Fuzz*, and executable
// Example* functions without compiling or linking Go test binaries.
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

const IDENT_START_RE = /^[\p{L}_]$/u;
const IDENT_CONT_RE = /^[\p{L}\p{Nd}_]$/u;
const LOWER_RE = /^\p{Ll}$/u;
const OUTPUT_COMMENT_RE = /^\s*(?:unordered\s+)?output:/im;

function isTestName(name, prefix) {
  if (!name.startsWith(prefix)) return false;
  if (name.length === prefix.length) return true;
  const first = Array.from(name.slice(prefix.length))[0];
  return !LOWER_RE.test(first);
}

function unquoteGoString(raw, filePath) {
  if (raw.startsWith("`")) {
    return raw.slice(1, -1);
  }
  // Interpreted string literal "..."
  let out = "";
  for (let i = 1; i < raw.length - 1; i++) {
    const ch = raw[i];
    if (ch !== "\\") {
      out += ch;
      continue;
    }
    i++;
    if (i >= raw.length - 1) {
      throw new Error(`${filePath}: invalid escape in string literal`);
    }
    const esc = raw[i];
    switch (esc) {
      case "n":
        out += "\n";
        break;
      case "r":
        out += "\r";
        break;
      case "t":
        out += "\t";
        break;
      case "\\":
        out += "\\";
        break;
      case '"':
        out += '"';
        break;
      default:
        out += esc;
        break;
    }
  }
  return out;
}

export function tokenizeGo(src, filePath = "<input>") {
  const tokens = [];
  const comments = [];
  const len = src.length;
  let i = 0;

  while (i < len) {
    const ch = src[i];

    // Whitespace
    if (ch === " " || ch === "\t" || ch === "\r" || ch === "\n") {
      i++;
      continue;
    }

    // Line comment
    if (ch === "/" && src[i + 1] === "/") {
      const start = i;
      i += 2;
      while (i < len && src[i] !== "\n") i++;
      comments.push({ text: src.slice(start + 2, i), start, end: i });
      continue;
    }

    // Block comment
    if (ch === "/" && src[i + 1] === "*") {
      const start = i;
      i += 2;
      let closed = false;
      while (i + 1 < len) {
        if (src[i] === "*" && src[i + 1] === "/") {
          i += 2;
          closed = true;
          break;
        }
        i++;
      }
      if (!closed) {
        throw new Error(`${filePath}: unterminated block comment`);
      }
      comments.push({ text: src.slice(start + 2, i - 2), start, end: i });
      continue;
    }

    // Raw string literal
    if (ch === "`") {
      const start = i;
      i++;
      while (i < len && src[i] !== "`") i++;
      if (i >= len) {
        throw new Error(`${filePath}: unterminated raw string literal`);
      }
      i++;
      const raw = src.slice(start, i);
      tokens.push({ type: "string", value: unquoteGoString(raw, filePath), start, end: i });
      continue;
    }

    // Interpreted string literal
    if (ch === '"') {
      const start = i;
      i++;
      let closed = false;
      while (i < len) {
        if (src[i] === "\\") {
          if (i + 1 >= len || src[i + 1] === "\n") {
            throw new Error(`${filePath}: invalid escape in string literal`);
          }
          i += 2;
          continue;
        }
        if (src[i] === "\n") {
          throw new Error(`${filePath}: newline in interpreted string literal`);
        }
        if (src[i] === '"') {
          i++;
          closed = true;
          break;
        }
        i++;
      }
      if (!closed) {
        throw new Error(`${filePath}: unterminated string literal`);
      }
      const raw = src.slice(start, i);
      tokens.push({ type: "string", value: unquoteGoString(raw, filePath), start, end: i });
      continue;
    }

    // Rune literal
    if (ch === "'") {
      const start = i;
      i++;
      let closed = false;
      while (i < len) {
        if (src[i] === "\\") {
          if (i + 1 >= len || src[i + 1] === "\n") {
            throw new Error(`${filePath}: invalid escape in string literal`);
          }
          i += 2;
          continue;
        }
        if (src[i] === "\n") {
          throw new Error(`${filePath}: newline in rune literal`);
        }
        if (src[i] === "'") {
          i++;
          closed = true;
          break;
        }
        i++;
      }
      if (!closed) {
        throw new Error(`${filePath}: unterminated rune literal`);
      }
      tokens.push({ type: "other", value: src.slice(start, i), start, end: i });
      continue;
    }

    // Ellipsis (...) vs dot (.)
    if (ch === "." && src[i + 1] === "." && src[i + 2] === ".") {
      tokens.push({ type: "punct", value: "...", start: i, end: i + 3 });
      i += 3;
      continue;
    }

    if (
      ch === "(" ||
      ch === ")" ||
      ch === "{" ||
      ch === "}" ||
      ch === "[" ||
      ch === "]" ||
      ch === "*" ||
      ch === "." ||
      ch === "," ||
      ch === ";"
    ) {
      tokens.push({ type: "punct", value: ch, start: i, end: i + 1 });
      i++;
      continue;
    }

    // Identifier (supports Unicode letters/digits per Go spec)
    const cp = src.codePointAt(i);
    const charStr = String.fromCodePoint(cp);
    if (IDENT_START_RE.test(charStr)) {
      const start = i;
      i += charStr.length;
      while (i < len) {
        const nextCp = src.codePointAt(i);
        const nextChar = String.fromCodePoint(nextCp);
        if (!IDENT_CONT_RE.test(nextChar)) break;
        i += nextChar.length;
      }
      tokens.push({ type: "ident", value: src.slice(start, i), start, end: i });
      continue;
    }

    // Other operators/numbers
    tokens.push({ type: "other", value: charStr, start: i, end: i + charStr.length });
    i += charStr.length;
  }

  return { tokens, comments };
}

function matchesSingleTestingPtrParam(params, typeName, testingAliases, hasDotTesting) {
  let end = params.length;
  if (end > 0 && params[end - 1].type === "punct" && params[end - 1].value === ",") {
    end--;
  }
  const p = params.slice(0, end);

  // Named: t *testing.T
  if (
    p.length === 5 &&
    p[0].type === "ident" &&
    p[1].type === "punct" &&
    p[1].value === "*" &&
    p[2].type === "ident" &&
    testingAliases.has(p[2].value) &&
    p[3].type === "punct" &&
    p[3].value === "." &&
    p[4].type === "ident" &&
    p[4].value === typeName
  ) {
    return true;
  }

  // Unnamed: *testing.T
  if (
    p.length === 4 &&
    p[0].type === "punct" &&
    p[0].value === "*" &&
    p[1].type === "ident" &&
    testingAliases.has(p[1].value) &&
    p[2].type === "punct" &&
    p[2].value === "." &&
    p[3].type === "ident" &&
    p[3].value === typeName
  ) {
    return true;
  }

  if (hasDotTesting) {
    // Dot-imported named: t *T
    if (
      p.length === 3 &&
      p[0].type === "ident" &&
      p[1].type === "punct" &&
      p[1].value === "*" &&
      p[2].type === "ident" &&
      p[2].value === typeName
    ) {
      return true;
    }
    // Dot-imported unnamed: *T
    if (
      p.length === 2 &&
      p[0].type === "punct" &&
      p[0].value === "*" &&
      p[1].type === "ident" &&
      p[1].value === typeName
    ) {
      return true;
    }
  }

  return false;
}

function hasExampleOutputComment(comments, bodyStart, bodyEnd) {
  for (const c of comments) {
    if (c.start >= bodyStart && c.end <= bodyEnd) {
      if (OUTPUT_COMMENT_RE.test(c.text)) {
        return true;
      }
    }
  }
  return false;
}

export function extractGoTestFunctions(src, filePath = "<input>") {
  const { tokens, comments } = tokenizeGo(src, filePath);
  const testingAliases = new Set();
  let hasDotTesting = false;
  const results = [];

  let braceDepth = 0;

  function recordImportSpec(aliasTok, pathTok) {
    if (pathTok.value !== "testing") return;
    if (!aliasTok) {
      testingAliases.add("testing");
      return;
    }
    if (aliasTok.type === "punct" && aliasTok.value === ".") {
      hasDotTesting = true;
      return;
    }
    if (aliasTok.type === "ident" && aliasTok.value !== "_") {
      testingAliases.add(aliasTok.value);
    }
  }

  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];

    if (tok.type === "punct" && tok.value === "{") {
      braceDepth++;
      continue;
    }
    if (tok.type === "punct" && tok.value === "}") {
      braceDepth--;
      if (braceDepth < 0) {
        throw new Error(`${filePath}: unexpected '}'`);
      }
      continue;
    }

    if (braceDepth !== 0 || tok.type !== "ident") {
      continue;
    }

    // Parse top-level import declarations
    if (tok.value === "import") {
      const next = tokens[i + 1];
      if (!next) continue;
      if (next.type === "punct" && next.value === "(") {
        i += 2;
        while (i < tokens.length && !(tokens[i].type === "punct" && tokens[i].value === ")")) {
          if (tokens[i].type === "punct" && tokens[i].value === ";") {
            i++;
            continue;
          }
          if (tokens[i].type === "string") {
            recordImportSpec(null, tokens[i]);
            i++;
            continue;
          }
          if (
            (tokens[i].type === "ident" || (tokens[i].type === "punct" && tokens[i].value === ".")) &&
            tokens[i + 1]?.type === "string"
          ) {
            recordImportSpec(tokens[i], tokens[i + 1]);
            i += 2;
            continue;
          }
          i++;
        }
        if (i >= tokens.length) {
          throw new Error(`${filePath}: unterminated import block`);
        }
      } else if (next.type === "string") {
        recordImportSpec(null, next);
        i += 1;
      } else if (
        (next.type === "ident" || (next.type === "punct" && next.value === ".")) &&
        tokens[i + 2]?.type === "string"
      ) {
        recordImportSpec(next, tokens[i + 2]);
        i += 2;
      }
      continue;
    }

    // Parse top-level func declarations
    if (tok.value === "func") {
      const nameTok = tokens[i + 1];
      // Skip methods (func (r *Recv) ...) or invalid declarations
      if (!nameTok || nameTok.type !== "ident") continue;

      const openParen = tokens[i + 2];
      // Skip generic functions (func TestFoo[T any](...))
      if (!openParen || openParen.type !== "punct" || openParen.value !== "(") continue;

      // Find matching ')'
      let parenDepth = 1;
      let j = i + 3;
      while (j < tokens.length && parenDepth > 0) {
        if (tokens[j].type === "punct") {
          if (tokens[j].value === "(") parenDepth++;
          else if (tokens[j].value === ")") parenDepth--;
        }
        j++;
      }
      if (parenDepth !== 0) {
        throw new Error(`${filePath}: unterminated parameter list for func ${nameTok.value}`);
      }
      const closeParenIdx = j - 1;
      const bodyOpen = tokens[j];

      // Test*, Fuzz*, and Example* functions must have no return values, so '{' immediately follows ')'.
      if (!bodyOpen || bodyOpen.type !== "punct" || bodyOpen.value !== "{") {
        continue;
      }

      // Scan to matching '}' of function body
      let bodyDepth = 1;
      let k = j + 1;
      while (k < tokens.length && bodyDepth > 0) {
        if (tokens[k].type === "punct") {
          if (tokens[k].value === "{") bodyDepth++;
          else if (tokens[k].value === "}") bodyDepth--;
        }
        k++;
      }
      if (bodyDepth !== 0) {
        throw new Error(`${filePath}: unterminated function body for func ${nameTok.value}`);
      }
      const bodyClose = tokens[k - 1];

      const name = nameTok.value;
      const params = tokens.slice(i + 3, closeParenIdx);

      if (name !== "TestMain" && isTestName(name, "Test")) {
        if (matchesSingleTestingPtrParam(params, "T", testingAliases, hasDotTesting)) {
          results.push(name);
        }
      } else if (isTestName(name, "Fuzz")) {
        if (matchesSingleTestingPtrParam(params, "F", testingAliases, hasDotTesting)) {
          results.push(name);
        }
      } else if (isTestName(name, "Example")) {
        if (params.length === 0 && hasExampleOutputComment(comments, bodyOpen.end, bodyClose.start)) {
          results.push(name);
        }
      }

      i = k - 1;
    }
  }

  if (braceDepth !== 0) {
    throw new Error(`${filePath}: unbalanced '{' / '}'`);
  }

  return results;
}

export function listTestsFromPackageMeta(tsvPath, targetPkg, { optional = false } = {}) {
  const raw = readFileSync(tsvPath, "utf8");
  const lines = raw.split(/\r?\n/);
  let foundLine = null;
  for (const line of lines) {
    if (!line) continue;
    const cols = line.split("\t");
    if (cols[0] === targetPkg) {
      foundLine = cols;
      break;
    }
  }
  if (!foundLine) {
    if (optional) return [];
    throw new Error(`package ${targetPkg} not found in ${tsvPath}`);
  }
  if (foundLine.length < 4 || !foundLine[1]) {
    throw new Error(`malformed go list metadata for ${targetPkg} in ${tsvPath}`);
  }
  const dir = foundLine[1];
  const files = [];
  for (const csv of [foundLine[2], foundLine[3]]) {
    if (!csv) continue;
    for (const f of csv.split(",")) {
      if (f) files.push(join(dir, f));
    }
  }
  return listTestsFromFiles(files);
}

export function listTestsFromFiles(filePaths) {
  const names = [];
  for (const fp of filePaths) {
    const src = readFileSync(fp, "utf8");
    names.push(...extractGoTestFunctions(src, fp));
  }
  return names;
}

function main(argv) {
  if (argv.length === 0) {
    console.error("usage: list-go-tests.mjs [--pkg <importPath> [--optional] <tsv-file> | <file.go>...]");
    process.exit(2);
  }

  if (argv[0] === "--pkg") {
    let optional = false;
    let idx = 1;
    const targetPkg = argv[idx++];
    if (!targetPkg) {
      console.error("missing package name after --pkg");
      process.exit(2);
    }
    if (argv[idx] === "--optional") {
      optional = true;
      idx++;
    }
    const tsvPath = argv[idx];
    if (!tsvPath || idx + 1 !== argv.length) {
      console.error("usage: list-go-tests.mjs --pkg <importPath> [--optional] <tsv-file>");
      process.exit(2);
    }
    const names = listTestsFromPackageMeta(tsvPath, targetPkg, { optional });
    if (names.length > 0) {
      process.stdout.write(`${names.join("\n")}\n`);
    }
    return;
  }

  const names = listTestsFromFiles(argv);
  if (names.length > 0) {
    process.stdout.write(`${names.join("\n")}\n`);
  }
}

if (process.argv[1] && pathToFileURL(resolve(process.argv[1])).href === import.meta.url) {
  try {
    main(process.argv.slice(2));
  } catch (err) {
    console.error(err instanceof Error ? err.message : String(err));
    process.exit(1);
  }
}
