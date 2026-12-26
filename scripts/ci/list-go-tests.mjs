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
//
// Exit codes:
//   0  - success
//   1  - syntax/parse error, missing file/package, or malformed metadata (fail closed)
//   2  - invalid CLI usage
//   65 - unrecognized, generic, or malformed Test*/Fuzz* signature; caller should fall
//        back to native `go test -list '.*'` (which validates/compiles and fails closed).
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const FALLBACK_EXIT_CODE = 65;

const IDENT_START_RE = /^[\p{L}_]$/u;
const IDENT_CONT_RE = /^[\p{L}\p{Nd}_]$/u;
const LOWER_RE = /^\p{Ll}$/u;
// Matches Go's go/doc/example.go outputPrefix (exact single ASCII space after `unordered`)
// after stripping directive comments per go/ast/ast.go CommentGroup.Text().
const OUTPUT_PREFIX_RE = /^(?:unordered )?output:/i;
const DIRECTIVE_COMMENT_RE = /^(?:line |extern |export |[a-z0-9]+:[a-z0-9])/;

export class FallbackError extends Error {
  constructor(message) {
    super(message);
    this.name = "FallbackError";
    this.exitCode = FALLBACK_EXIT_CODE;
  }
}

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
  let line = 1;
  let lastTokenEndLine = 0;

  while (i < len) {
    const ch = src[i];

    // Whitespace
    if (ch === " " || ch === "\t" || ch === "\r") {
      i++;
      continue;
    }
    if (ch === "\n") {
      i++;
      line++;
      continue;
    }

    // Line comment
    if (ch === "/" && src[i + 1] === "/") {
      const start = i;
      const startLine = line;
      i += 2;
      while (i < len && src[i] !== "\n") i++;
      comments.push({
        kind: "line",
        text: src.slice(start + 2, i),
        start,
        end: i,
        startLine,
        endLine: line,
        tokenIndex: tokens.length,
        sameLineAsCode: startLine === lastTokenEndLine,
      });
      continue;
    }

    // Block comment
    if (ch === "/" && src[i + 1] === "*") {
      const start = i;
      const startLine = line;
      i += 2;
      let closed = false;
      while (i + 1 < len) {
        if (src[i] === "\n") {
          line++;
          i++;
          continue;
        }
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
      comments.push({
        kind: "block",
        text: src.slice(start + 2, i - 2),
        start,
        end: i,
        startLine,
        endLine: line,
        tokenIndex: tokens.length,
        sameLineAsCode: startLine === lastTokenEndLine,
      });
      continue;
    }

    // Raw string literal
    if (ch === "`") {
      const start = i;
      i++;
      while (i < len && src[i] !== "`") {
        if (src[i] === "\n") line++;
        i++;
      }
      if (i >= len) {
        throw new Error(`${filePath}: unterminated raw string literal`);
      }
      i++;
      const raw = src.slice(start, i);
      tokens.push({ type: "string", value: unquoteGoString(raw, filePath), start, end: i });
      lastTokenEndLine = line;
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
      lastTokenEndLine = line;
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
            throw new Error(`${filePath}: invalid escape in rune literal`);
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
      lastTokenEndLine = line;
      continue;
    }

    // Ellipsis (...) vs dot (.)
    if (ch === "." && src[i + 1] === "." && src[i + 2] === ".") {
      tokens.push({ type: "punct", value: "...", start: i, end: i + 3 });
      lastTokenEndLine = line;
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
      ch === ";" ||
      ch === "="
    ) {
      tokens.push({ type: "punct", value: ch, start: i, end: i + 1 });
      lastTokenEndLine = line;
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
      lastTokenEndLine = line;
      continue;
    }

    // Other operators/numbers
    tokens.push({ type: "other", value: charStr, start: i, end: i + charStr.length });
    lastTokenEndLine = line;
    i += charStr.length;
  }

  return { tokens, comments };
}

function collectFileMetadata(tokens, filePath) {
  let pkgName = "";
  const testingAliases = new Set();
  let hasDotTesting = false;
  // Tracks local `type T = testing.T`, `type F = testing.F`, `type M = testing.M` aliases.
  const localTypeAliases = new Set();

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

  function recordTypeAliasSpec(idx) {
    // Matches: <Name> = <testingAlias>.<Name>  OR  <Name> = <Name> (when dot-imported)
    const nameTok = tokens[idx];
    const eqTok = tokens[idx + 1];
    if (!nameTok || nameTok.type !== "ident" || !eqTok || eqTok.type !== "punct" || eqTok.value !== "=") {
      return idx;
    }
    const aliasName = nameTok.value;
    if (aliasName !== "T" && aliasName !== "F" && aliasName !== "M") {
      return idx + 2;
    }
    const rhs0 = tokens[idx + 2];
    const rhs1 = tokens[idx + 3];
    const rhs2 = tokens[idx + 4];
    if (
      rhs0?.type === "ident" &&
      testingAliases.has(rhs0.value) &&
      rhs1?.type === "punct" &&
      rhs1.value === "." &&
      rhs2?.type === "ident" &&
      rhs2.value === aliasName
    ) {
      localTypeAliases.add(aliasName);
      return idx + 5;
    }
    if (hasDotTesting && rhs0?.type === "ident" && rhs0.value === aliasName) {
      localTypeAliases.add(aliasName);
      return idx + 3;
    }
    return idx + 2;
  }

  let braceDepth = 0;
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
    if (braceDepth !== 0 || tok.type !== "ident") continue;

    if (tok.value === "package" && !pkgName && tokens[i + 1]?.type === "ident") {
      pkgName = tokens[i + 1].value;
      i++;
      continue;
    }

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

    if (tok.value === "type") {
      const next = tokens[i + 1];
      if (!next) continue;
      if (next.type === "punct" && next.value === "(") {
        let parenDepth = 1;
        let j = i + 2;
        while (j < tokens.length && parenDepth > 0) {
          if (tokens[j].type === "punct") {
            if (tokens[j].value === "(") parenDepth++;
            else if (tokens[j].value === ")") {
              parenDepth--;
              if (parenDepth === 0) break;
            }
          }
          if (parenDepth === 1 && tokens[j].type === "ident" && tokens[j + 1]?.type === "punct" && tokens[j + 1].value === "=") {
            j = recordTypeAliasSpec(j);
            continue;
          }
          j++;
        }
        if (parenDepth !== 0) {
          throw new Error(`${filePath}: unterminated type block`);
        }
        i = j;
      } else {
        const nextIdx = recordTypeAliasSpec(i + 1);
        i = nextIdx - 1;
      }
    }
  }

  if (braceDepth !== 0) {
    throw new Error(`${filePath}: unbalanced '{' / '}'`);
  }

  return { pkgName, testingAliases, hasDotTesting, localTypeAliases };
}

function matchesSingleTestingPtrParam(params, typeName, testingAliases, allowBareType) {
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

  if (allowBareType) {
    // Dot-imported or package-level `type T = testing.T`: t *T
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
    // Unnamed: *T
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

// Matches Go's go/doc/example.go: an Example* function is executable iff the
// LAST comment group inside its body starts with `Output:` or `Unordered output:`.
function hasExampleOutputComment(comments, bodyStart, bodyEnd) {
  const bodyComments = comments.filter((c) => c.start >= bodyStart && c.end <= bodyEnd);
  if (bodyComments.length === 0) return false;

  // Walk backwards from the last comment to reconstruct the last comment group.
  // Matches go/parser consumeCommentGroup: an inline trailing comment on the same line
  // as preceding code closes its group at end-of-line, while standalone comments merge
  // across consecutive lines with no blank line and no intervening code tokens.
  let firstInLastGroup = bodyComments.length - 1;
  while (firstInLastGroup > 0) {
    const prev = bodyComments[firstInLastGroup - 1];
    const curr = bodyComments[firstInLastGroup];
    if (!prev.sameLineAsCode && prev.tokenIndex === curr.tokenIndex && curr.startLine <= prev.endLine + 1) {
      firstInLastGroup--;
    } else {
      break;
    }
  }

  // Strip directive line comments (//go:, //nolint:, //line , //extern , //export )
  // matching Go's go/ast/ast.go CommentGroup.Text() before checking outputPrefix.
  const lines = [];
  for (const c of bodyComments.slice(firstInLastGroup)) {
    if (c.kind === "line" && DIRECTIVE_COMMENT_RE.test(c.text)) {
      continue;
    }
    lines.push(c.text);
  }
  const groupText = lines.join("\n").trim();

  return OUTPUT_PREFIX_RE.test(groupText);
}

function extractFromParsedFile(parsed, packageTypeAliases) {
  const { tokens, comments, meta, filePath } = parsed;
  const results = [];
  let braceDepth = 0;

  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];

    if (tok.type === "punct" && tok.value === "{") {
      braceDepth++;
      continue;
    }
    if (tok.type === "punct" && tok.value === "}") {
      braceDepth--;
      continue;
    }

    if (braceDepth !== 0 || tok.type !== "ident" || tok.value !== "func") {
      continue;
    }

    const nameTok = tokens[i + 1];
    // Skip methods (func (r *Recv) ...) or function literals
    if (!nameTok || nameTok.type !== "ident") continue;

    const name = nameTok.value;
    const isTest = isTestName(name, "Test");
    const isFuzz = !isTest && isTestName(name, "Fuzz");
    const isExample = !isTest && !isFuzz && isTestName(name, "Example");

    const openParen = tokens[i + 2];
    if (!openParen || openParen.type !== "punct" || openParen.value !== "(") {
      // Top-level generic Test*/Fuzz*/Example* (e.g. `func TestFoo[T any](...)`) requires Go compiler check.
      if (isTest || isFuzz || isExample) {
        throw new FallbackError(`${filePath}: ${name} has non-standard signature (e.g. type parameters)`);
      }
      continue;
    }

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
      throw new Error(`${filePath}: unterminated parameter list for func ${name}`);
    }
    const closeParenIdx = j - 1;

    // Go permits an explicit empty result list `()` (e.g. `func Example_empty() () { ... }`).
    if (
      tokens[j]?.type === "punct" &&
      tokens[j].value === "(" &&
      tokens[j + 1]?.type === "punct" &&
      tokens[j + 1].value === ")"
    ) {
      j += 2;
    }
    const bodyOpen = tokens[j];

    // Test*/Fuzz*/Example* functions must have no return values.
    if (!bodyOpen || bodyOpen.type !== "punct" || bodyOpen.value !== "{") {
      if (isTest || isFuzz || isExample) {
        throw new FallbackError(`${filePath}: ${name} has return values or missing body`);
      }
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
      throw new Error(`${filePath}: unterminated function body for func ${name}`);
    }
    const bodyClose = tokens[k - 1];
    const params = tokens.slice(i + 3, closeParenIdx);

    if (isTest) {
      const allowBareT = meta.hasDotTesting || packageTypeAliases.has("T");
      if (name === "TestMain") {
        const allowBareM = meta.hasDotTesting || packageTypeAliases.has("M");
        if (matchesSingleTestingPtrParam(params, "M", meta.testingAliases, allowBareM)) {
          // TestMain(*testing.M) is the special test runner hook and is not listed by `go test -list`.
        } else if (matchesSingleTestingPtrParam(params, "T", meta.testingAliases, allowBareT)) {
          // TestMain(*testing.T) IS a normal Go test function.
          results.push(name);
        } else {
          throw new FallbackError(`${filePath}: TestMain has unrecognized parameter signature`);
        }
      } else if (matchesSingleTestingPtrParam(params, "T", meta.testingAliases, allowBareT)) {
        results.push(name);
      } else {
        throw new FallbackError(`${filePath}: ${name} has unrecognized parameter signature`);
      }
    } else if (isFuzz) {
      const allowBareF = meta.hasDotTesting || packageTypeAliases.has("F");
      if (matchesSingleTestingPtrParam(params, "F", meta.testingAliases, allowBareF)) {
        results.push(name);
      } else {
        throw new FallbackError(`${filePath}: ${name} has unrecognized parameter signature`);
      }
    } else if (isExample) {
      if (params.length !== 0) {
        throw new FallbackError(`${filePath}: ${name} has non-empty parameter list`);
      }
      if (hasExampleOutputComment(comments, bodyOpen.end, bodyClose.start)) {
        results.push(name);
      }
    }

    i = k - 1;
  }

  return results;
}

export function extractGoTestFunctions(src, filePath = "<input>") {
  const { tokens, comments } = tokenizeGo(src, filePath);
  const meta = collectFileMetadata(tokens, filePath);
  return extractFromParsedFile({ tokens, comments, meta, filePath }, meta.localTypeAliases);
}

export function listTestsFromFiles(filePaths) {
  const parsedFiles = [];
  const aliasesByPkg = new Map();

  for (const fp of filePaths) {
    const src = readFileSync(fp, "utf8");
    const { tokens, comments } = tokenizeGo(src, fp);
    const meta = collectFileMetadata(tokens, fp);
    parsedFiles.push({ tokens, comments, meta, filePath: fp });
    let pkgAliases = aliasesByPkg.get(meta.pkgName);
    if (!pkgAliases) {
      pkgAliases = new Set();
      aliasesByPkg.set(meta.pkgName, pkgAliases);
    }
    for (const a of meta.localTypeAliases) {
      pkgAliases.add(a);
    }
  }

  const names = [];
  for (const parsed of parsedFiles) {
    const pkgAliases = aliasesByPkg.get(parsed.meta.pkgName) ?? new Set();
    names.push(...extractFromParsedFile(parsed, pkgAliases));
  }
  return names;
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
    process.exit(err instanceof FallbackError ? err.exitCode : 1);
  }
}
