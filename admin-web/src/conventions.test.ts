import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { IntlMessageFormat } from "intl-messageformat";
import ts from "typescript";
import { describe, expect, it } from "vite-plus/test";

import pkg from "../package.json";
import { LOCALES, LOCALE_STORAGE_KEY } from "./i18n/index";
import { COLOR_THEMES, THEME_MODES, THEME_STORAGE_KEY } from "./theme/theme";

const SRC_ROOT = path.dirname(fileURLToPath(import.meta.url));

function loadSourcesAndLocales(rootDir = SRC_ROOT): {
  allSources: Record<string, string>;
  appSources: Record<string, string>;
  localeSources: Record<string, Record<string, unknown>>;
} {
  const allEntries: [string, string][] = [];
  const localeEntries: [string, Record<string, unknown>][] = [];
  const activeAncestors = new Set<string>();
  try {
    activeAncestors.add(fs.realpathSync(rootDir));
  } catch {
    return { allSources: {}, appSources: {}, localeSources: {} };
  }

  const walk = (dir: string) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      if (entry.name.startsWith(".") || entry.name === "node_modules") {
        continue;
      }
      const full = path.join(dir, entry.name);
      let isDir = entry.isDirectory();
      let isFile = entry.isFile();
      if (entry.isSymbolicLink()) {
        try {
          const st = fs.statSync(full);
          isDir = st.isDirectory();
          isFile = st.isFile();
        } catch {
          continue;
        }
      }
      if (isDir) {
        let realDir: string;
        try {
          realDir = fs.realpathSync(full);
        } catch {
          continue;
        }
        if (activeAncestors.has(realDir)) {
          continue;
        }
        activeAncestors.add(realDir);
        try {
          walk(full);
        } finally {
          activeAncestors.delete(realDir);
        }
        continue;
      }
      if (!isFile) {
        continue;
      }
      const rel = `./${path.relative(rootDir, full).split(path.sep).join("/")}`;
      if (
        (entry.name.endsWith(".ts") || entry.name.endsWith(".tsx")) &&
        !entry.name.endsWith(".test.ts") &&
        !entry.name.endsWith(".test.tsx") &&
        rel !== "./routeTree.gen.ts"
      ) {
        allEntries.push([rel, fs.readFileSync(full, "utf8")]);
      } else if (rel.startsWith("./i18n/locales/") && entry.name.endsWith(".json")) {
        localeEntries.push([
          rel,
          JSON.parse(fs.readFileSync(full, "utf8")) as Record<string, unknown>,
        ]);
      }
    }
  };
  walk(rootDir);

  allEntries.sort((a, b) => a[0].localeCompare(b[0]));
  localeEntries.sort((a, b) => a[0].localeCompare(b[0]));

  const allSources: Record<string, string> = {};
  const appSources: Record<string, string> = {};
  for (const [rel, content] of allEntries) {
    allSources[rel] = content;
    if (!rel.startsWith("./components/ui/")) {
      appSources[rel] = content;
    }
  }

  const localeSources: Record<string, Record<string, unknown>> = {};
  for (const [rel, parsed] of localeEntries) {
    localeSources[rel] = parsed;
  }

  return { allSources, appSources, localeSources };
}

const { allSources, appSources, localeSources } = loadSourcesAndLocales();

const FORBIDDEN_PACKAGES = [
  "lucide-react",
  "antd",
  "@mui/material",
  "@mui/icons-material",
  "element-plus",
  "styled-components",
  "@emotion/react",
  "@emotion/styled",
  "redux",
  "@reduxjs/toolkit",
  "axios",
];

function readCssSources(): Record<string, string> {
  return {
    "./index.css": fs.readFileSync(new URL("./index.css", import.meta.url), "utf8"),
    "./theme/themes.css": fs.readFileSync(new URL("./theme/themes.css", import.meta.url), "utf8"),
  };
}

const strippedCommentsCache = new Map<string, string>();
const parsedSourceFileCache = new Map<string, ts.SourceFile>();

function getSourceFile(file: string, source: string): ts.SourceFile {
  const cached = parsedSourceFileCache.get(file);
  if (cached) return cached;
  const sf = ts.createSourceFile(
    file,
    source,
    ts.ScriptTarget.Latest,
    true,
    file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
  );
  parsedSourceFileCache.set(file, sf);
  return sf;
}

function stripComments(source: string): string {
  const cached = strippedCommentsCache.get(source);
  if (cached !== undefined) return cached;
  if (!source.includes("//") && !source.includes("/*")) {
    strippedCommentsCache.set(source, source);
    return source;
  }
  const parts: string[] = [];
  let chunkStart = 0;
  let i = 0;
  let quote: string | null = null;
  while (i < source.length) {
    const ch = source[i]!;
    const next = source[i + 1];
    if (quote) {
      if (ch === "\\" && i + 1 < source.length) {
        i += 2;
        continue;
      }
      if (ch === quote) quote = null;
      i++;
      continue;
    }
    if (ch === "'" || ch === '"' || ch === "`") {
      quote = ch;
      i++;
      continue;
    }
    if (ch === "/" && next === "/") {
      if (i > chunkStart) parts.push(source.slice(chunkStart, i));
      i += 2;
      while (i < source.length && source[i] !== "\n") i++;
      chunkStart = i;
      continue;
    }
    if (ch === "/" && next === "*") {
      if (i > chunkStart) parts.push(source.slice(chunkStart, i));
      i += 2;
      while (i + 1 < source.length && !(source[i] === "*" && source[i + 1] === "/")) i++;
      i += 2;
      parts.push(" ");
      chunkStart = i;
      continue;
    }
    i++;
  }
  if (chunkStart < source.length) parts.push(source.slice(chunkStart));
  const out = parts.join("");
  strippedCommentsCache.set(source, out);
  return out;
}

function unwrapExpr(expr: ts.Expression): ts.Expression {
  let cur = expr;
  while (
    ts.isAsExpression(cur) ||
    ts.isSatisfiesExpression(cur) ||
    ts.isParenthesizedExpression(cur)
  ) {
    cur = cur.expression;
  }
  return cur;
}

describe("admin-web conventions", () => {
  it("does not install forbidden UI, CSS-in-JS, state, or HTTP libraries", () => {
    const deps = new Set([
      ...Object.keys(pkg.dependencies ?? {}),
      ...Object.keys(pkg.devDependencies ?? {}),
    ]);
    const installed = FORBIDDEN_PACKAGES.filter((name) => deps.has(name));
    expect(installed).toEqual([]);
  });

  it("uses Base UI render prop instead of Radix asChild", () => {
    const bad: string[] = [];
    for (const [file, source] of Object.entries(allSources)) {
      if (/\basChild\b/.test(stripComments(source))) bad.push(file);
    }
    expect(bad).toEqual([]);
  });

  it("uses function components instead of React class components", () => {
    const bad: string[] = [];
    for (const [file, source] of Object.entries(allSources)) {
      if (/\bextends\s+(?:React\.)?(?:Pure)?Component\b/.test(stripComments(source))) {
        bad.push(file);
      }
    }
    expect(bad).toEqual([]);
  });

  it("relies on React Compiler instead of manual useMemo/useCallback outside components/ui", () => {
    const bad: string[] = [];
    for (const [file, source] of Object.entries(appSources)) {
      if (source.includes("react-compiler-bypass:")) continue;
      if (/\b(?:useMemo|useCallback)\s*\(/.test(stripComments(source))) bad.push(file);
    }
    expect(bad).toEqual([]);
  });

  it("uses flex + gap-* instead of space-x-*/space-y-* outside components/ui", () => {
    const bad: string[] = [];
    for (const [file, source] of Object.entries(appSources)) {
      if (/\bspace-[xy]-/.test(stripComments(source))) bad.push(file);
    }
    expect(bad).toEqual([]);
  });

  it("uses semantic color tokens instead of raw Tailwind palette shades or hex classes outside components/ui", () => {
    const rawPalette =
      /\b(?:text|bg|border|ring|fill|stroke|from|to|via|outline|divide|shadow|accent|placeholder)-(?:(?:red|green|emerald|amber|yellow|blue|indigo|purple|pink|orange|teal|cyan|lime|rose|violet|fuchsia|sky|slate|gray|zinc|neutral|stone)-\d{2,3}|\[#[0-9a-fA-F]{3,8}\])/;
    const bad: string[] = [];
    for (const [file, source] of Object.entries(appSources)) {
      if (rawPalette.test(stripComments(source))) bad.push(file);
    }
    expect(bad).toEqual([]);
  });

  it("uses useCan instead of combining useCurrentAccess with 2-arg can() in feature components", () => {
    const bad: string[] = [];
    for (const [file, source] of Object.entries(appSources)) {
      if (!file.startsWith("./features/") || file.startsWith("./features/shell/")) continue;
      if (!file.includes("/components/")) continue;
      const code = stripComments(source);
      if (
        /\buseCurrentAccess\s*\(/.test(code) &&
        /\bcan\s*\([^,]+,\s*["'][^"']+["']\s*\)/.test(code)
      ) {
        bad.push(file);
      }
    }
    expect(bad).toEqual([]);
  });

  it("sets toastError: false on useApiMutation calls whose errors are rendered inline, and never suppresses errors without inline handling", () => {
    const missingToastSuppression: string[] = [];
    const orphanedToastSuppression: string[] = [];
    const confirmWithoutErrorProp: string[] = [];

    const isTryCaught = (call: ts.CallExpression, stopAt: ts.Node): boolean => {
      let awaited: ts.Node = call;
      while (awaited.parent && ts.isParenthesizedExpression(awaited.parent)) {
        awaited = awaited.parent;
      }
      if (!awaited.parent || !ts.isAwaitExpression(awaited.parent)) return false;

      let cur: ts.Node | undefined = awaited.parent.parent;
      while (cur && cur !== stopAt) {
        if (ts.isFunctionLike(cur)) return false;
        if (ts.isTryStatement(cur) && cur.catchClause) {
          if (
            awaited.parent.getStart() >= cur.tryBlock.getStart() &&
            awaited.parent.getEnd() <= cur.tryBlock.getEnd()
          ) {
            return true;
          }
        }
        cur = cur.parent;
      }
      return false;
    };

    const resolveLocalHandlerText = (
      ident: string,
      fromNode: ts.Node,
      stopAt: ts.Node,
      sf: ts.SourceFile,
      source: string,
    ): string | null => {
      let cur: ts.Node | undefined = fromNode.parent;
      while (cur) {
        if (ts.isFunctionLike(cur)) {
          for (const param of cur.parameters) {
            if (ts.isIdentifier(param.name) && param.name.text === ident) return null;
          }
        }
        if (ts.isBlock(cur) || ts.isSourceFile(cur)) {
          for (const stmt of cur.statements) {
            if (ts.isFunctionDeclaration(stmt) && stmt.name?.text === ident && stmt.body) {
              return source.slice(stmt.body.getStart(sf), stmt.body.getEnd());
            }
            if (stmt.getStart(sf) > fromNode.getStart(sf) && cur !== sf) continue;
            if (ts.isVariableStatement(stmt)) {
              for (const decl of stmt.declarationList.declarations) {
                if (ts.isIdentifier(decl.name) && decl.name.text === ident && decl.initializer) {
                  return source.slice(decl.initializer.getStart(sf), decl.initializer.getEnd());
                }
              }
            }
          }
        }
        if (cur === stopAt) break;
        cur = cur.parent;
      }
      return null;
    };

    const isPromiseRejectionHandled = (call: ts.CallExpression): boolean => {
      let cur: ts.Node = call;
      while (cur.parent && ts.isParenthesizedExpression(cur.parent)) cur = cur.parent;
      if (
        cur.parent &&
        ts.isPropertyAccessExpression(cur.parent) &&
        cur.parent.expression === cur
      ) {
        const method = cur.parent.name.text;
        const outer = cur.parent.parent;
        if (outer && ts.isCallExpression(outer)) {
          if (method === "catch") return true;
          if (method === "then" && outer.arguments.length >= 2) return true;
        }
      }
      return false;
    };

    for (const [file, source] of Object.entries(appSources)) {
      if (!file.endsWith(".tsx") || !source.includes("useApiMutation")) continue;
      const sf = getSourceFile(file, source);

      const visit = (node: ts.Node) => {
        if (
          ts.isVariableDeclaration(node) &&
          ts.isIdentifier(node.name) &&
          node.initializer &&
          ts.isCallExpression(node.initializer) &&
          ts.isIdentifier(node.initializer.expression) &&
          node.initializer.expression.text === "useApiMutation"
        ) {
          const varName = node.name.text;
          const arg = node.initializer.arguments[0];
          let hasToastErrorFalse = false;
          let hasOnErrorOption = false;
          if (arg && ts.isObjectLiteralExpression(arg)) {
            for (const prop of arg.properties) {
              if (ts.isPropertyAssignment(prop) && ts.isIdentifier(prop.name)) {
                if (
                  prop.name.text === "toastError" &&
                  prop.initializer.kind === ts.SyntaxKind.FalseKeyword
                ) {
                  hasToastErrorFalse = true;
                }
                if (prop.name.text === "onError") {
                  hasOnErrorOption = true;
                }
              }
            }
          }

          let fn: ts.Node | undefined = node.parent;
          while (fn && !ts.isFunctionLike(fn)) fn = fn.parent;
          const scopeNode: ts.Node = fn ?? sf;
          const scopeText = fn ? source.slice(fn.getStart(sf), fn.getEnd()) : source;
          const code = stripComments(scopeText);
          const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;

          const hasInlineComponent =
            /\b(?:ErrorAlert|SpecErrorAlert)\b|<SettingsCardForm[\s\S]*?\berror=|<ConfirmDialog[\s\S]*?\berror=|<Alert[^>]*\bvariant=["']destructive["']/.test(
              code,
            );
          const usesMutationError = new RegExp(`\\b${varName}\\.(?:error|isError)\\b`).test(code);

          let hasHandledMutateAsync = false;
          let catchesMutateAsyncWithSetter = false;
          let hasMutateOnError = false;
          let setsErrorInMutateOnError = false;

          const scanScope = (n: ts.Node) => {
            if (ts.isCallExpression(n) && ts.isPropertyAccessExpression(n.expression)) {
              const target = unwrapExpr(n.expression.expression);
              if (ts.isIdentifier(target) && target.text === varName) {
                const prop = n.expression.name.text;
                if (prop === "mutateAsync") {
                  if (isTryCaught(n, scopeNode) || isPromiseRejectionHandled(n)) {
                    hasHandledMutateAsync = true;
                    let cur: ts.Node | undefined = n.parent;
                    while (cur && cur !== scopeNode) {
                      if (ts.isTryStatement(cur) && cur.catchClause) {
                        const catchText = source.slice(
                          cur.catchClause.getStart(sf),
                          cur.catchClause.getEnd(),
                        );
                        if (/\bset\w*Err\w*\b/.test(catchText)) {
                          catchesMutateAsyncWithSetter = true;
                        }
                        break;
                      }
                      cur = cur.parent;
                    }
                  }
                } else if (prop === "mutate" && n.arguments.length >= 2) {
                  const optsArg = unwrapExpr(n.arguments[1]!);
                  if (ts.isObjectLiteralExpression(optsArg)) {
                    const onErrProp = optsArg.properties.find(
                      (p) =>
                        (ts.isPropertyAssignment(p) || ts.isMethodDeclaration(p)) &&
                        ts.isIdentifier(p.name) &&
                        p.name.text === "onError",
                    );
                    if (onErrProp) {
                      hasMutateOnError = true;
                      const onErrText = source.slice(onErrProp.getStart(sf), onErrProp.getEnd());
                      if (/\bset\w*Err\w*\b/.test(onErrText)) {
                        setsErrorInMutateOnError = true;
                      }
                    }
                  }
                }
              }
            }

            if (
              hasToastErrorFalse &&
              (ts.isJsxSelfClosingElement(n) || ts.isJsxOpeningElement(n)) &&
              ts.isIdentifier(n.tagName) &&
              n.tagName.text === "ConfirmDialog"
            ) {
              const attrs = n.attributes.properties;
              const hasErrorAttr = attrs.some(
                (a) => ts.isJsxAttribute(a) && ts.isIdentifier(a.name) && a.name.text === "error",
              );
              const onConfirmAttr = attrs.find(
                (a): a is ts.JsxAttribute =>
                  ts.isJsxAttribute(a) && ts.isIdentifier(a.name) && a.name.text === "onConfirm",
              );
              if (!hasErrorAttr && onConfirmAttr) {
                let confirmText = source.slice(onConfirmAttr.getStart(sf), onConfirmAttr.getEnd());
                if (
                  onConfirmAttr.initializer &&
                  ts.isJsxExpression(onConfirmAttr.initializer) &&
                  onConfirmAttr.initializer.expression
                ) {
                  const confirmExpr = unwrapExpr(onConfirmAttr.initializer.expression);
                  if (ts.isIdentifier(confirmExpr)) {
                    const resolved = resolveLocalHandlerText(
                      confirmExpr.text,
                      confirmExpr,
                      scopeNode,
                      sf,
                      source,
                    );
                    if (resolved) confirmText += `\n${resolved}`;
                  }
                }
                if (new RegExp(`\\b${varName}\\.(?:mutate|mutateAsync)\\b`).test(confirmText)) {
                  const dlgLine = sf.getLineAndCharacterOfPosition(n.getStart(sf)).line + 1;
                  confirmWithoutErrorProp.push(`${file}:${dlgLine} (${varName})`);
                }
              }
            }
            ts.forEachChild(n, scanScope);
          };
          scanScope(scopeNode);

          if (
            !hasToastErrorFalse &&
            hasInlineComponent &&
            (usesMutationError || catchesMutateAsyncWithSetter || setsErrorInMutateOnError)
          ) {
            missingToastSuppression.push(`${file}:${line} (${varName})`);
          }

          if (hasToastErrorFalse) {
            const handlesLocally =
              hasOnErrorOption || usesMutationError || hasHandledMutateAsync || hasMutateOnError;
            if (!hasInlineComponent || !handlesLocally) {
              orphanedToastSuppression.push(`${file}:${line} (${varName})`);
            }
          }
        }
        ts.forEachChild(node, visit);
      };
      visit(sf);
    }

    expect(missingToastSuppression).toEqual([]);
    expect(orphanedToastSuppression).toEqual([]);
    expect(confirmWithoutErrorProp).toEqual([]);
  });

  it("passes an explicit X-OpenGent-Tenant header on every tenant-scoped SDK call", () => {
    const schemaSrc = fs.readFileSync(
      new URL("../../sdk/typescript/src/gen/schema.ts", import.meta.url),
      "utf8",
    );
    const schemaSf = ts.createSourceFile("schema.ts", schemaSrc, ts.ScriptTarget.Latest, true);
    const tenantOps = new Set<string>();
    const findOps = (node: ts.Node) => {
      if (ts.isInterfaceDeclaration(node) && node.name.text === "operations") {
        for (const member of node.members) {
          if (ts.isPropertySignature(member) && member.type) {
            const opId = member.name.getText(schemaSf).replace(/^["']|["']$/g, "");
            const text = schemaSrc.slice(member.type.getStart(schemaSf), member.type.getEnd());
            if (/header:\s*\{[^}]*["']X-OpenGent-Tenant["']\s*:/.test(text)) {
              tenantOps.add(opId);
            }
          }
        }
      }
      ts.forEachChild(node, findOps);
    };
    findOps(schemaSf);

    const opsSrc = fs.readFileSync(
      new URL("../../sdk/typescript/src/gen/operations.ts", import.meta.url),
      "utf8",
    );
    const opsSf = ts.createSourceFile("operations.ts", opsSrc, ts.ScriptTarget.Latest, true);
    const tenantMethods = new Set<string>();
    const tenantRawEndpoints = new Set<string>();
    const findMethods = (node: ts.Node) => {
      if (
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        node.name.text === "operations" &&
        node.initializer
      ) {
        const obj = unwrapExpr(node.initializer);
        if (ts.isObjectLiteralExpression(obj)) {
          for (const grp of obj.properties) {
            if (ts.isPropertyAssignment(grp) && ts.isObjectLiteralExpression(grp.initializer)) {
              const gName = grp.name.getText(opsSf).replace(/^["']|["']$/g, "");
              for (const m of grp.initializer.properties) {
                if (ts.isPropertyAssignment(m) && ts.isObjectLiteralExpression(m.initializer)) {
                  const mName = m.name.getText(opsSf).replace(/^["']|["']$/g, "");
                  const mTxt = opsSrc.slice(m.initializer.getStart(opsSf), m.initializer.getEnd());
                  const opMatch = /operationId:\s*["']([^"']+)["']/.exec(mTxt);
                  if (opMatch && tenantOps.has(opMatch[1]!)) {
                    tenantMethods.add(`${gName}.${mName}`);
                    const methodMatch = /method:\s*["']([^"']+)["']/.exec(mTxt);
                    const pathMatch = /path:\s*["']([^"']+)["']/.exec(mTxt);
                    if (methodMatch && pathMatch) {
                      tenantRawEndpoints.add(`${methodMatch[1]!.toUpperCase()} ${pathMatch[1]!}`);
                    }
                  }
                }
              }
            }
          }
        }
      }
      ts.forEachChild(node, findMethods);
    };
    findMethods(opsSf);

    expect(tenantMethods.size).toBeGreaterThan(300);

    const propKeyName = (name: ts.PropertyName, sf: ts.SourceFile): string | null => {
      if (
        ts.isIdentifier(name) ||
        ts.isStringLiteral(name) ||
        ts.isNoSubstitutionTemplateLiteral(name)
      ) {
        return name.text;
      }
      if (ts.isComputedPropertyName(name) && ts.isStringLiteral(name.expression)) {
        return name.expression.text;
      }
      return name.getText(sf).replace(/^["']|["']$/g, "");
    };

    const resolveBindingNode = (
      ident: string,
      fromNode: ts.Node,
      sf: ts.SourceFile,
    ): ts.Expression | ts.FunctionDeclaration | ts.ParameterDeclaration | null => {
      let cur: ts.Node | undefined = fromNode.parent;
      while (cur) {
        if (ts.isFunctionLike(cur)) {
          for (const param of cur.parameters) {
            if (ts.isIdentifier(param.name) && param.name.text === ident) {
              return param;
            }
          }
        }
        if (ts.isBlock(cur) || ts.isSourceFile(cur)) {
          for (const stmt of cur.statements) {
            if (ts.isFunctionDeclaration(stmt) && stmt.name?.text === ident) {
              return stmt;
            }
            if (stmt.getStart(sf) > fromNode.getStart(sf) && cur !== sf) continue;
            if (ts.isVariableStatement(stmt)) {
              for (const decl of stmt.declarationList.declarations) {
                if (ts.isIdentifier(decl.name) && decl.name.text === ident && decl.initializer) {
                  return decl.initializer;
                }
              }
            }
          }
        }
        cur = cur.parent;
      }
      return null;
    };

    const resolveBindingInit = (
      ident: string,
      fromNode: ts.Node,
      sf: ts.SourceFile,
    ): ts.Expression | null => {
      const node = resolveBindingNode(ident, fromNode, sf);
      return node && !ts.isFunctionDeclaration(node) && !ts.isParameter(node) ? node : null;
    };

    const hasImportedTenantHeaders = (sf: ts.SourceFile): boolean => {
      for (const stmt of sf.statements) {
        if (
          ts.isImportDeclaration(stmt) &&
          ts.isStringLiteral(stmt.moduleSpecifier) &&
          stmt.moduleSpecifier.text === "~/features/machines/api" &&
          stmt.importClause?.namedBindings &&
          ts.isNamedImports(stmt.importClause.namedBindings)
        ) {
          for (const spec of stmt.importClause.namedBindings.elements) {
            const localName = spec.name.text;
            const importedName = spec.propertyName?.text ?? localName;
            if (localName === "tenantHeaders" && importedName === "tenantHeaders") return true;
          }
        }
      }
      return false;
    };

    const functionBodyProvidesTenantHeader = (
      fn: ts.ArrowFunction | ts.FunctionExpression | ts.FunctionDeclaration,
      sf: ts.SourceFile,
      depth: number,
    ): boolean => {
      if (!fn.body) return false;
      if (ts.isExpression(fn.body)) {
        return exprProvidesTenantHeader(fn.body, fn, sf, depth + 1);
      }
      const returns: ts.Expression[] = [];
      const collectReturns = (n: ts.Node) => {
        if (n !== fn && ts.isFunctionLike(n)) return;
        if (ts.isReturnStatement(n) && n.expression) returns.push(n.expression);
        ts.forEachChild(n, collectReturns);
      };
      collectReturns(fn.body);
      return (
        returns.length > 0 &&
        returns.every((ret) => exprProvidesTenantHeader(ret, fn, sf, depth + 1))
      );
    };

    const exprProvidesTenantHeader = (
      rawExpr: ts.Expression,
      fromNode: ts.Node,
      sf: ts.SourceFile,
      depth = 0,
    ): boolean => {
      if (depth > 4) return false;
      const expr = unwrapExpr(rawExpr);
      if (ts.isObjectLiteralExpression(expr)) {
        for (const prop of expr.properties) {
          if (ts.isPropertyAssignment(prop) && propKeyName(prop.name, sf) === "X-OpenGent-Tenant") {
            return true;
          }
          if (
            ts.isSpreadAssignment(prop) &&
            exprProvidesTenantHeader(prop.expression, fromNode, sf, depth + 1)
          ) {
            return true;
          }
        }
        return false;
      }
      if (ts.isCallExpression(expr)) {
        const callee = unwrapExpr(expr.expression);
        if (ts.isIdentifier(callee) && callee.text === "tenantHeaders") {
          const local = resolveBindingNode("tenantHeaders", expr, sf);
          if (local) {
            if (
              ts.isArrowFunction(local) ||
              ts.isFunctionExpression(local) ||
              ts.isFunctionDeclaration(local)
            ) {
              return functionBodyProvidesTenantHeader(local, sf, depth);
            }
            return false;
          }
          return hasImportedTenantHeaders(sf);
        }
        return false;
      }
      if (ts.isIdentifier(expr)) {
        const init = resolveBindingInit(expr.text, fromNode, sf);
        if (init) return exprProvidesTenantHeader(init, init, sf, depth + 1);
        return false;
      }
      if (ts.isConditionalExpression(expr)) {
        return (
          exprProvidesTenantHeader(expr.whenTrue, fromNode, sf, depth + 1) &&
          exprProvidesTenantHeader(expr.whenFalse, fromNode, sf, depth + 1)
        );
      }
      return false;
    };

    const callOptionsHaveTenantHeader = (
      call: ts.CallExpression,
      argIndex: number,
      sf: ts.SourceFile,
      allowParamsHeader = false,
    ): string | null => {
      const arg = call.arguments[argIndex];
      if (!arg) return "missing options/headers";
      const unwrapped = unwrapExpr(arg);
      if (!ts.isObjectLiteralExpression(unwrapped)) return "non-object options";
      const hp = unwrapped.properties.find(
        (p): p is ts.PropertyAssignment | ts.ShorthandPropertyAssignment =>
          (ts.isPropertyAssignment(p) || ts.isShorthandPropertyAssignment(p)) &&
          ts.isIdentifier(p.name) &&
          p.name.text === "headers",
      );
      if (hp) {
        const headerExpr: ts.Expression = ts.isPropertyAssignment(hp) ? hp.initializer : hp.name;
        if (exprProvidesTenantHeader(headerExpr, call, sf)) return null;
      }
      if (allowParamsHeader) {
        const paramsProp = unwrapped.properties.find(
          (p): p is ts.PropertyAssignment =>
            ts.isPropertyAssignment(p) && ts.isIdentifier(p.name) && p.name.text === "params",
        );
        const paramsObj = paramsProp ? unwrapExpr(paramsProp.initializer) : null;
        if (paramsObj && ts.isObjectLiteralExpression(paramsObj)) {
          const headerProp = paramsObj.properties.find(
            (p): p is ts.PropertyAssignment | ts.ShorthandPropertyAssignment =>
              (ts.isPropertyAssignment(p) || ts.isShorthandPropertyAssignment(p)) &&
              ts.isIdentifier(p.name) &&
              p.name.text === "header",
          );
          if (headerProp) {
            const hdrExpr: ts.Expression = ts.isPropertyAssignment(headerProp)
              ? headerProp.initializer
              : headerProp.name;
            if (exprProvidesTenantHeader(hdrExpr, call, sf)) return null;
          }
        }
      }
      return hp ? "headers does not resolve to X-OpenGent-Tenant" : "missing headers";
    };

    const resolveStringCandidates = (
      rawExpr: ts.Expression,
      fromNode: ts.Node,
      sf: ts.SourceFile,
      depth = 0,
    ): string[] | null => {
      if (depth > 3) return null;
      const expr = unwrapExpr(rawExpr);
      if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
        return [expr.text];
      }
      if (ts.isIdentifier(expr)) {
        const init = resolveBindingInit(expr.text, fromNode, sf);
        return init ? resolveStringCandidates(init, init, sf, depth + 1) : null;
      }
      if (ts.isElementAccessExpression(expr) && ts.isIdentifier(expr.expression)) {
        const init = resolveBindingInit(expr.expression.text, fromNode, sf);
        const unwrapped = init ? unwrapExpr(init) : null;
        if (unwrapped && ts.isObjectLiteralExpression(unwrapped)) {
          const vals: string[] = [];
          for (const prop of unwrapped.properties) {
            if (ts.isPropertyAssignment(prop)) {
              const sub = resolveStringCandidates(prop.initializer, prop, sf, depth + 1);
              if (!sub) return null;
              vals.push(...sub);
            }
          }
          return vals;
        }
      }
      return null;
    };

    const missing: string[] = [];
    let checked = 0;
    let checkedRaw = 0;
    let checkedDynamic = 0;

    for (const [file, source] of Object.entries(allSources)) {
      if (!source.includes("api.")) continue;
      const sf = getSourceFile(file, source);

      const visit = (node: ts.Node) => {
        if (ts.isPropertyAccessExpression(node)) {
          const method = node.name.text;
          const lhs = node.expression;
          if (
            ts.isPropertyAccessExpression(lhs) &&
            ts.isIdentifier(lhs.expression) &&
            lhs.expression.text === "api"
          ) {
            const key = `${lhs.name.text}.${method}`;
            if (tenantMethods.has(key)) {
              const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
              if (ts.isTypeQueryNode(node.parent)) {
              } else if (ts.isCallExpression(node.parent) && node.parent.expression === node) {
                checked++;
                const err = callOptionsHaveTenantHeader(node.parent, 0, sf);
                if (err) missing.push(`${file}:${line} api.${key} (${err})`);
              } else {
                let scope: ts.Node | undefined = node.parent;
                while (scope && !ts.isFunctionLike(scope) && !ts.isSourceFile(scope)) {
                  scope = scope.parent;
                }
                const searchRoot = scope ?? sf;
                let mapName: string | null = null;
                let fnName: string | null = null;
                if (
                  ts.isPropertyAssignment(node.parent) &&
                  ts.isObjectLiteralExpression(node.parent.parent) &&
                  ts.isVariableDeclaration(node.parent.parent.parent) &&
                  ts.isIdentifier(node.parent.parent.parent.name)
                ) {
                  mapName = node.parent.parent.parent.name.text;
                } else if (
                  ts.isVariableDeclaration(node.parent) &&
                  ts.isIdentifier(node.parent.name)
                ) {
                  fnName = node.parent.name.text;
                }
                let matchedCalls = 0;
                const findDynamicCalls = (n: ts.Node) => {
                  if (ts.isCallExpression(n)) {
                    const callee = unwrapExpr(n.expression);
                    const isMapCall =
                      mapName !== null &&
                      ts.isElementAccessExpression(callee) &&
                      ts.isIdentifier(callee.expression) &&
                      callee.expression.text === mapName;
                    const isFnCall =
                      fnName !== null && ts.isIdentifier(callee) && callee.text === fnName;
                    if (isMapCall || isFnCall) {
                      matchedCalls++;
                      checkedDynamic++;
                      const err = callOptionsHaveTenantHeader(n, 0, sf);
                      if (err) {
                        const callLine = sf.getLineAndCharacterOfPosition(n.getStart(sf)).line + 1;
                        missing.push(`${file}:${callLine} dynamic api.${key} (${err})`);
                      }
                    }
                  }
                  ts.forEachChild(n, findDynamicCalls);
                };
                if (mapName || fnName) findDynamicCalls(searchRoot);
                if (matchedCalls === 0) {
                  missing.push(`${file}:${line} unverified alias/dispatch for api.${key}`);
                }
              }
            }
          }
        }

        if (ts.isCallExpression(node)) {
          const callee = unwrapExpr(node.expression);
          if (
            ts.isPropertyAccessExpression(callee) &&
            ts.isPropertyAccessExpression(callee.expression) &&
            ts.isIdentifier(callee.expression.expression) &&
            callee.expression.expression.text === "api" &&
            callee.expression.name.text === "raw"
          ) {
            const verb = callee.name.text.toUpperCase();
            const pathArg = node.arguments[0];
            if (pathArg) {
              const candidates = resolveStringCandidates(pathArg, node, sf);
              const isTenantRaw =
                candidates === null ||
                candidates.some((p) => tenantRawEndpoints.has(`${verb} ${p}`));
              if (isTenantRaw) {
                checkedRaw++;
                const err = callOptionsHaveTenantHeader(node, 1, sf, true);
                if (err) {
                  const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
                  missing.push(`${file}:${line} api.raw.${verb} (${err})`);
                }
              }
            }
          }
        }

        ts.forEachChild(node, visit);
      };
      visit(sf);
    }

    expect(checked).toBeGreaterThan(200);
    expect(checkedDynamic).toBeGreaterThan(0);
    expect(checkedRaw).toBeGreaterThan(0);
    expect(missing).toEqual([]);
  });

  it("keeps feature search modules pure without React or component imports", () => {
    const searchFiles = Object.entries(appSources).filter(([file]) =>
      /^\.\/features\/[^/]+\/search\.ts$/.test(file),
    );
    expect(searchFiles.length).toBeGreaterThan(0);
    const bad: string[] = [];
    for (const [file, source] of searchFiles) {
      const sf = getSourceFile(file, source);
      for (const stmt of sf.statements) {
        if (!ts.isImportDeclaration(stmt) || !ts.isStringLiteral(stmt.moduleSpecifier)) continue;
        const spec = stmt.moduleSpecifier.text;
        if (spec === "react" || spec.includes("/components/") || spec.includes("Page")) {
          bad.push(`${file} imports ${spec}`);
        }
      }
    }
    expect(bad).toEqual([]);
  });

  it("keeps public/boot.js theme and locale keys aligned with runtime modules", () => {
    const bootSource = fs.readFileSync(new URL("../public/boot.js", import.meta.url), "utf8");
    expect(bootSource).toContain(`"${THEME_STORAGE_KEY}"`);
    expect(bootSource).toContain(`"${LOCALE_STORAGE_KEY}"`);
    for (const mode of THEME_MODES) expect(bootSource).toContain(`"${mode}"`);
    for (const color of COLOR_THEMES) expect(bootSource).toContain(`"${color}"`);
    for (const locale of LOCALES) expect(bootSource).toContain(`"${locale}"`);
  });

  it("routes all icons through ~/components/icons without direct lucide-react or @tabler/icons-react imports", () => {
    const bad: string[] = [];
    for (const [file, source] of Object.entries(allSources)) {
      const sf = getSourceFile(file, source);
      for (const stmt of sf.statements) {
        if (ts.isImportDeclaration(stmt) && ts.isStringLiteral(stmt.moduleSpecifier)) {
          const spec = stmt.moduleSpecifier.text;
          if (spec === "lucide-react") bad.push(`${file}: imports lucide-react`);
          if (spec === "@tabler/icons-react") {
            if (file !== "./components/icons.ts") {
              bad.push(`${file}: imports @tabler/icons-react directly`);
            } else if (
              stmt.importClause?.namedBindings &&
              ts.isNamespaceImport(stmt.importClause.namedBindings)
            ) {
              bad.push(`${file}: uses namespace import for @tabler/icons-react`);
            }
          }
        }
        if (
          ts.isExportDeclaration(stmt) &&
          stmt.moduleSpecifier &&
          ts.isStringLiteral(stmt.moduleSpecifier)
        ) {
          const spec = stmt.moduleSpecifier.text;
          if (spec === "lucide-react") bad.push(`${file}: exports from lucide-react`);
          if (spec === "@tabler/icons-react") {
            if (file !== "./components/icons.ts") {
              bad.push(`${file}: re-exports @tabler/icons-react outside facade`);
            } else if (!stmt.exportClause) {
              bad.push(`${file}: uses wildcard re-export for @tabler/icons-react`);
            }
          }
        }
      }
    }
    expect(bad).toEqual([]);
  });

  it("enforces single sans font family, three font sizes, no serif, and no bold weights", () => {
    const ALLOWED_SIZES = new Set(["xs", "sm", "xl"]);
    const bad: string[] = [];
    const sizeTokenRe =
      /(?:^|[\s"'`])(?:[^\s"'`]+:)?!?text-(xs|sm|base|lg|[1-9]?xl|\[[0-9.]+(?:px|rem|em|vw|vh|ch|pt)\])(?:\/[a-z0-9.[\]-]+)?!?(?=$|[\s"'`])/g;
    const forbiddenWeight =
      /(?:^|[\s"'`])(?:[^\s"'`]+:)?!?font-(?:semibold|bold|extrabold|black|serif|\[(?:[6-9]\d\d|1000|bold|bolder)\])!?(?=$|[\s"'`])/;
    const boldTag = /<(?:strong|b)\b/;
    const inlineTypography = /\b(?:fontSize|fontWeight|fontFamily)\s*:/;

    for (const sample of [
      "data-[state=open]:text-6xl",
      "sm:hover:data-[state=open]:text-6xl",
      "text-[11px]!",
      "hover:!text-base",
      "sm:text-2xl/tight",
    ]) {
      const matched = [...sample.matchAll(sizeTokenRe)].some((m) => !ALLOWED_SIZES.has(m[1]!));
      expect(matched, `sizeTokenRe failed to reject ${sample}`).toBe(true);
    }
    for (const sample of [
      "font-bold!",
      "hover:font-[700]!",
      "sm:hover:data-[active=true]:font-semibold",
    ]) {
      expect(forbiddenWeight.test(sample), `forbiddenWeight failed to reject ${sample}`).toBe(true);
    }
    const colonChain = `${"a:".repeat(40)}flex`;
    expect([...colonChain.matchAll(sizeTokenRe)]).toEqual([]);
    expect(forbiddenWeight.test(colonChain)).toBe(false);

    for (const [file, source] of Object.entries(allSources)) {
      const code = stripComments(source);
      for (const m of code.matchAll(sizeTokenRe)) {
        if (!ALLOWED_SIZES.has(m[1]!)) {
          bad.push(`${file}: forbidden font size token ${m[0].trim()}`);
        }
      }
      if (forbiddenWeight.test(code)) bad.push(`${file}: forbidden bold or serif class`);
      if (boldTag.test(code)) bad.push(`${file}: forbidden <strong> or <b> tag`);
      if (inlineTypography.test(code)) bad.push(`${file}: inline typography style`);
    }

    const cssSources = readCssSources();
    const indexCss = cssSources["./index.css"] ?? "";
    expect(indexCss).toContain("--font-sans: var(--font-ui)");
    expect(indexCss).toContain("--font-mono: var(--font-ui)");
    for (const [file, css] of Object.entries(cssSources)) {
      const noComments = css.replace(/\/\*[\s\S]*?\*\//g, "");
      if (/\bserif\b/i.test(noComments.replace(/sans-serif/gi, ""))) {
        bad.push(`${file}: contains serif font`);
      }
      if (/font-weight\s*:\s*(?:[6-9]\d\d|bold|bolder)\b/i.test(noComments)) {
        bad.push(`${file}: contains bold font-weight`);
      }
    }
    expect(bad).toEqual([]);
  });

  it("defines purpose-named CSS design tokens and avoids high-chroma purple hues", () => {
    const cssSources = readCssSources();
    const indexCss = cssSources["./index.css"] ?? "";
    for (const token of [
      "--surface-page",
      "--surface-panel",
      "--surface-subtle",
      "--text-default",
      "--text-secondary",
      "--border-default",
      "--border-control",
      "--border-control-strong",
      "--action-primary",
      "--action-danger",
      "--status-danger",
      "--viz-series-1",
      "--viz-series-4",
    ]) {
      expect(indexCss).toContain(token);
    }

    const purpleViolations: string[] = [];
    const oklchRe = /oklch\(\s*([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)/g;
    for (const [file, css] of Object.entries(cssSources)) {
      for (const m of css.matchAll(oklchRe)) {
        const chroma = Number(m[2]);
        const hue = Number(m[3]);
        if (chroma > 0.1 && hue >= 270 && hue <= 330) {
          purpleViolations.push(`${file}: ${m[0]})`);
        }
      }
    }
    expect(purpleViolations).toEqual([]);
  });

  it("disallows PageHeader descriptions, visible SidebarGroupLabel, and uppercase section labels", () => {
    const bad: string[] = [];
    for (const [file, source] of Object.entries(allSources)) {
      const code = stripComments(source);
      if (/\buppercase\b/.test(code)) bad.push(`${file}: uppercase class`);
      if (file !== "./components/ui/sidebar.tsx" && /\bSidebarGroupLabel\b/.test(code)) {
        bad.push(`${file}: uses SidebarGroupLabel`);
      }
      if (!source.includes("PageHeader")) continue;
      const sf = getSourceFile(file, source);
      const visit = (n: ts.Node) => {
        if (
          (ts.isJsxSelfClosingElement(n) || ts.isJsxOpeningElement(n)) &&
          ts.isIdentifier(n.tagName) &&
          n.tagName.text === "PageHeader"
        ) {
          for (const prop of n.attributes.properties) {
            if (
              ts.isJsxAttribute(prop) &&
              ts.isIdentifier(prop.name) &&
              prop.name.text === "description"
            ) {
              bad.push(`${file}: PageHeader uses description prop`);
            }
          }
        }
        ts.forEachChild(n, visit);
      };
      visit(sf);
    }
    expect(bad).toEqual([]);
  });

  it("bans middle dots, Unicode arrow symbols, and arrow icons across source and locale JSON", () => {
    const forbiddenGlyph = /[·•・→←↑↓↗↘↖↙⟶➜›»]/;
    const forbiddenArrowIcon =
      /\b(?:Arrow(?:Left|Right|Up|Down|UpCircle|DownCircle)Icon|Icon(?:Circle)?Arrow(?:Left|Right|Up|Down))\b/;
    const bad: string[] = [];

    for (const [file, source] of Object.entries(allSources)) {
      const code = stripComments(source);
      if (forbiddenArrowIcon.test(code)) {
        bad.push(`${file}: uses forbidden arrow icon`);
      }
      const sf = getSourceFile(file, source);
      const visit = (node: ts.Node) => {
        if (
          ts.isStringLiteral(node) ||
          ts.isNoSubstitutionTemplateLiteral(node) ||
          ts.isTemplateHead(node) ||
          ts.isTemplateMiddle(node) ||
          ts.isTemplateTail(node) ||
          ts.isJsxText(node)
        ) {
          if (forbiddenGlyph.test(node.text)) {
            const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;
            bad.push(`${file}:${line}: ${node.text.trim().slice(0, 60)}`);
          }
        }
        ts.forEachChild(node, visit);
      };
      visit(sf);
    }

    const walkJson = (file: string, obj: unknown, prefix = "") => {
      if (typeof obj === "string") {
        if (forbiddenGlyph.test(obj)) bad.push(`${file}:${prefix}: ${obj.slice(0, 60)}`);
        return;
      }
      if (obj && typeof obj === "object") {
        for (const [k, v] of Object.entries(obj)) {
          walkJson(file, v, prefix ? `${prefix}.${k}` : k);
        }
      }
    };
    for (const [file, data] of Object.entries(localeSources)) {
      walkJson(file, data);
    }
    expect(bad).toEqual([]);
  });

  it("validates ICU syntax compilation and bilingual placeholder parity across locales", () => {
    const LITERAL_JSON_EXAMPLES = new Set([
      "capabilities.json:mcp.jsonHelp",
      "modelGateway.json:accounts.serviceTokenHint",
      "modelGateway.json:accounts.serviceTokenPlaceholder",
    ]);
    const bad: string[] = [];
    const byNamespace = new Map<string, Map<string, Set<string>>>();

    const collectAstVars = (nodes: ReturnType<IntlMessageFormat["getAst"]>, out: Set<string>) => {
      for (const node of nodes) {
        if (node.type === 1 || node.type === 2 || node.type === 3 || node.type === 4) {
          out.add(node.value);
        } else if (node.type === 5 || node.type === 6) {
          out.add(node.value);
          for (const opt of Object.values(node.options)) {
            collectAstVars(opt.value, out);
          }
        }
      }
    };

    const walkJson = (file: string, locale: string, nsFile: string, obj: unknown, prefix = "") => {
      if (typeof obj === "string") {
        const nsKey = `${nsFile}:${prefix}`;
        if (!LITERAL_JSON_EXAMPLES.has(nsKey)) {
          try {
            const mf = new IntlMessageFormat(obj, locale, undefined, { ignoreTag: true });
            const vars = new Set<string>();
            collectAstVars(mf.getAst(), vars);
            let map = byNamespace.get(nsKey);
            if (!map) {
              map = new Map();
              byNamespace.set(nsKey, map);
            }
            map.set(locale, vars);
          } catch (err) {
            bad.push(`${file}:${prefix}: ${(err as Error).message}`);
          }
        }
        return;
      }
      if (obj && typeof obj === "object") {
        for (const [k, v] of Object.entries(obj)) {
          walkJson(file, locale, nsFile, v, prefix ? `${prefix}.${k}` : k);
        }
      }
    };

    for (const [file, data] of Object.entries(localeSources)) {
      const locale = file.includes("/zh-CN/") ? "zh-CN" : "en-US";
      const nsFile = file.split("/").pop() ?? file;
      walkJson(file, locale, nsFile, data);
    }

    for (const [nsKey, localeVars] of byNamespace) {
      if (LITERAL_JSON_EXAMPLES.has(nsKey)) continue;
      const zh = localeVars.get("zh-CN");
      const en = localeVars.get("en-US");
      if (!zh || !en) continue;
      const zhSorted = [...zh].sort().join(",");
      const enSorted = [...en].sort().join(",");
      if (zhSorted !== enSorted) {
        bad.push(`${nsKey}: placeholder mismatch zh-CN=[${zhSorted}] en-US=[${enSorted}]`);
      }
    }
    expect(bad).toEqual([]);
  });

  it("renders sandbox drivers dynamically from API descriptors without hardcoded driver lists in target/platform/instance views", () => {
    const forbiddenStaticLists =
      /\b(?:DRIVER_ORDER|CUSTOM_IMAGE_DRIVERS|SANDBOX_DRIVERS|SandboxPlatformChoiceKey)\b/;
    const forbiddenDriverLiteral = /["'](?:opensandbox|e2b|cubesandbox|space|daytona|vercel)["']/;
    const dynamicOnlyFiles = [
      "./features/platform/components/SandboxDriverSettingsCard.tsx",
      "./features/machines/sandboxCapabilities.ts",
      "./features/machines/components/TargetsPage.tsx",
      "./features/machines/components/TargetDetailPage.tsx",
      "./features/machines/components/NodesPage.tsx",
      "./features/config/components/InstanceClassDialog.tsx",
      "./features/instances/components/CreateInstanceDialog.tsx",
      "./features/instances/components/SandboxInstanceNotices.tsx",
    ];
    const bad: string[] = [];
    for (const [file, source] of Object.entries(appSources)) {
      const code = stripComments(source);
      if (forbiddenStaticLists.test(code)) {
        bad.push(`${file}: hardcoded sandbox driver list/union`);
      }
      if (dynamicOnlyFiles.includes(file) && forbiddenDriverLiteral.test(code)) {
        bad.push(`${file}: hardcoded sandbox driver literal in dynamic descriptor view`);
      }
    }
    expect(bad).toEqual([]);
  });

  it("enforces deslop-ui mechanical guards: no sparkle icons, no internal ADR IDs or raw backend identifiers in locales, no left-border accents, no gradients/blur/pulse", () => {
    const bad: string[] = [];
    const forbiddenSparkle = /\b(?:IconSparkles|SparklesIcon)\b/;
    const forbiddenDecor =
      /(?:^|[\s"'`])(?:[^\s"'`]+:)?!?(?:bg-gradient-|bg-linear-|backdrop-blur|blur-(?:xs|sm|md|lg|xl|2xl|3xl|\[)|animate-pulse|animate-ping|animate-bounce|border-l-[248]|border-l-(?:primary|destructive|warning|info|success|error))/;

    for (const sample of [
      "bg-gradient-to-r",
      "hover:bg-linear-to-b",
      "backdrop-blur-md",
      "blur-sm",
      "blur-[8px]",
      "animate-pulse",
      "border-l-4",
      "border-l-primary",
    ]) {
      expect(forbiddenDecor.test(sample), `forbiddenDecor failed to reject ${sample}`).toBe(true);
    }
    for (const sample of ["bg-card", "border-b", "border-l", "animate-spin", "blur-none"]) {
      expect(forbiddenDecor.test(sample), `forbiddenDecor false positive on ${sample}`).toBe(false);
    }

    const ALLOWED_UI_PULSE = new Set(["./components/ui/skeleton.tsx"]);
    for (const [file, source] of Object.entries(allSources)) {
      const code = stripComments(source);
      if (forbiddenSparkle.test(code)) {
        bad.push(`${file}: forbidden sparkle icon`);
      }
      if (!ALLOWED_UI_PULSE.has(file) && forbiddenDecor.test(code)) {
        bad.push(`${file}: forbidden decorative class (gradient/blur/pulse/left-border accent)`);
      }
    }

    const forbiddenLocaleTokens =
      /\b(?:D-\d{3}|capture_epoch|eval_trial_payloads|use_first|no_stand_in|cap_max_tokens|set_reasoning_effort|ops_system_logs|allow_body_capture|eval_body_capture|allow_provider_plugins)\b/;
    const walkJson = (file: string, obj: unknown, prefix = "") => {
      if (typeof obj === "string") {
        const hit = forbiddenLocaleTokens.exec(obj);
        if (hit) {
          bad.push(`${file}:${prefix}: leaks internal identifier '${hit[0]}'`);
        }
        return;
      }
      if (obj && typeof obj === "object") {
        for (const [k, v] of Object.entries(obj)) {
          walkJson(file, v, prefix ? `${prefix}.${k}` : k);
        }
      }
    };
    for (const [file, data] of Object.entries(localeSources)) {
      walkJson(file, data);
    }
    expect(bad).toEqual([]);
  });

  it("forwards AbortSignal from every TanStack Query queryFn to its SDK calls", () => {
    const missingParam: string[] = [];
    const missingForward: string[] = [];
    let checked = 0;

    const unwrap = (expr: ts.Expression): ts.Expression => {
      let cur = expr;
      while (
        ts.isAsExpression(cur) ||
        ts.isSatisfiesExpression(cur) ||
        ts.isParenthesizedExpression(cur)
      ) {
        cur = cur.expression;
      }
      return cur;
    };

    const objectHasSignal = (rawExpr: ts.Expression | undefined, signalIdent: string): boolean => {
      if (!rawExpr) return false;
      const expr = unwrap(rawExpr);
      if (!ts.isObjectLiteralExpression(expr)) return false;
      for (const prop of expr.properties) {
        if (ts.isShorthandPropertyAssignment(prop) && prop.name.text === signalIdent) return true;
        if (
          ts.isPropertyAssignment(prop) &&
          ts.isIdentifier(prop.name) &&
          prop.name.text === "signal"
        ) {
          return true;
        }
      }
      return false;
    };

    for (const [file, source] of Object.entries(appSources)) {
      if (!source.includes("queryFn")) continue;
      const sf = getSourceFile(file, source);

      const visit = (node: ts.Node) => {
        const isQueryFnProp =
          ts.isPropertyAssignment(node) &&
          ts.isIdentifier(node.name) &&
          node.name.text === "queryFn" &&
          (ts.isArrowFunction(node.initializer) || ts.isFunctionExpression(node.initializer));
        const isQueryFnMethod =
          ts.isMethodDeclaration(node) &&
          ts.isIdentifier(node.name) &&
          node.name.text === "queryFn";

        if (isQueryFnProp || isQueryFnMethod) {
          checked++;
          const fn: ts.FunctionLikeDeclarationBase = isQueryFnProp
            ? (node.initializer as ts.ArrowFunction | ts.FunctionExpression)
            : (node as ts.MethodDeclaration);
          const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;

          let signalIdent: string | null = null;
          let ctxIdent: string | null = null;
          const p0 = fn.parameters[0];
          if (p0 && ts.isObjectBindingPattern(p0.name)) {
            for (const el of p0.name.elements) {
              const propName = el.propertyName ? el.propertyName.getText(sf) : el.name.getText(sf);
              if (propName === "signal" && ts.isIdentifier(el.name)) {
                signalIdent = el.name.text;
              }
            }
          } else if (p0 && ts.isIdentifier(p0.name)) {
            ctxIdent = p0.name.text;
          }

          const body = fn.body;
          if (!body) return;
          const bodyText = source.slice(body.getStart(sf), body.getEnd());
          const hasSignal =
            signalIdent !== null ||
            (ctxIdent !== null && new RegExp(`\\b${ctxIdent}\\.signal\\b`).test(bodyText));
          if (!hasSignal) {
            missingParam.push(`${file}:${line}`);
          } else {
            const scanCalls = (n: ts.Node) => {
              if (ts.isCallExpression(n) && ts.isPropertyAccessExpression(n.expression)) {
                const lhs = n.expression.expression;
                if (
                  ts.isPropertyAccessExpression(lhs) &&
                  ts.isIdentifier(lhs.expression) &&
                  lhs.expression.text === "api"
                ) {
                  const argIndex = lhs.name.text === "raw" ? 1 : 0;
                  const ok =
                    signalIdent !== null
                      ? objectHasSignal(n.arguments[argIndex], signalIdent)
                      : ctxIdent !== null &&
                        n.arguments[argIndex] !== undefined &&
                        new RegExp(`\\b${ctxIdent}\\.signal\\b`).test(
                          source.slice(
                            n.arguments[argIndex]!.getStart(sf),
                            n.arguments[argIndex]!.getEnd(),
                          ),
                        );
                  if (!ok) {
                    const callLine = sf.getLineAndCharacterOfPosition(n.getStart(sf)).line + 1;
                    missingForward.push(`${file}:${callLine}`);
                  }
                }
              }
              ts.forEachChild(n, scanCalls);
            };
            scanCalls(body);
          }
        }
        ts.forEachChild(node, visit);
      };
      visit(sf);
    }

    expect(checked).toBeGreaterThan(150);
    expect(missingParam).toEqual([]);
    expect(missingForward).toEqual([]);
  });

  it("enforces consistent Card, CardHeader, CardContent, and CardFooter layout primitives", () => {
    const cardSource = allSources["./components/ui/card.tsx"] ?? "";
    expect(cardSource).not.toMatch(/data-\[slot=field(?:-(?:group|set))?\]:max-w-/);

    const extractClassTokens = (el: ts.JsxOpeningLikeElement): string[] => {
      const tokens: string[] = [];
      for (const prop of el.attributes.properties) {
        if (
          !ts.isJsxAttribute(prop) ||
          !ts.isIdentifier(prop.name) ||
          prop.name.text !== "className"
        )
          continue;
        const init = prop.initializer;
        if (!init) continue;
        const collectStrings = (n: ts.Node) => {
          if (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n)) {
            tokens.push(...n.text.split(/\s+/).filter(Boolean));
            return;
          }
          if (ts.isTemplateExpression(n)) {
            tokens.push(...n.head.text.split(/\s+/).filter(Boolean));
            for (const span of n.templateSpans) {
              collectStrings(span.expression);
              tokens.push(...span.literal.text.split(/\s+/).filter(Boolean));
            }
            return;
          }
          ts.forEachChild(n, collectStrings);
        };
        collectStrings(init);
      }
      return tokens;
    };

    const bad: string[] = [];
    const headerFlexRe =
      /^(?:(?:sm|md|lg|xl|2xl):)?(?:flex|inline-flex|flex-row|flex-col|flex-row-reverse|flex-col-reverse|flex-wrap)$/;
    const checkHeaderTokens = (tokens: readonly string[]) =>
      tokens.some((tok) => headerFlexRe.test(tok));

    expect(checkHeaderTokens(["flex-row", "flex-wrap", "justify-between"])).toBe(true);
    expect(checkHeaderTokens(["flex-row", "items-center"])).toBe(true);
    expect(checkHeaderTokens(["flex", "flex-row", "justify-between"])).toBe(true);
    expect(checkHeaderTokens(["sm:flex", "items-center"])).toBe(true);
    expect(checkHeaderTokens(["border-b"])).toBe(false);

    for (const [file, source] of Object.entries(appSources)) {
      if (
        !file.endsWith(".tsx") ||
        (!source.includes("Card") &&
          !source.includes("SheetContent") &&
          !source.includes("TabsContent"))
      )
        continue;
      const sf = getSourceFile(file, source);
      const visit = (node: ts.Node, cardTokensStack: string[][]) => {
        const opening = ts.isJsxElement(node)
          ? node.openingElement
          : ts.isJsxSelfClosingElement(node)
            ? node
            : null;
        if (opening && ts.isIdentifier(opening.tagName)) {
          const tag = opening.tagName.text;
          const tokens = extractClassTokens(opening);
          const line = sf.getLineAndCharacterOfPosition(opening.getStart(sf)).line + 1;

          if (tag === "CardHeader") {
            if (checkHeaderTokens(tokens)) {
              bad.push(
                `${file}:${line} CardHeader uses flex layout classes instead of grid + CardAction`,
              );
            }
            if (ts.isJsxElement(node)) {
              const findFieldDescription = (n: ts.Node) => {
                const childOpen = ts.isJsxElement(n)
                  ? n.openingElement
                  : ts.isJsxSelfClosingElement(n)
                    ? n
                    : null;
                if (
                  childOpen &&
                  ts.isIdentifier(childOpen.tagName) &&
                  childOpen.tagName.text === "FieldDescription"
                ) {
                  const childLine =
                    sf.getLineAndCharacterOfPosition(childOpen.getStart(sf)).line + 1;
                  bad.push(
                    `${file}:${childLine} CardHeader uses FieldDescription instead of CardDescription`,
                  );
                }
                ts.forEachChild(n, findFieldDescription);
              };
              for (const child of node.children) findFieldDescription(child);
            }
          } else if (tag === "CardFooter") {
            if (tokens.includes("border-t")) {
              bad.push(`${file}:${line} CardFooter duplicates built-in border-t`);
            }
          } else if (tag === "CardContent") {
            if (tokens.includes("pt-5") || tokens.includes("pt-6")) {
              bad.push(`${file}:${line} CardContent adds redundant top padding inside Card`);
            }
            if (tokens.includes("p-0") && cardTokensStack.length > 0) {
              const parentCardTokens = cardTokensStack[cardTokensStack.length - 1]!;
              if (!parentCardTokens.includes("py-0") && !parentCardTokens.includes("pb-0")) {
                bad.push(
                  `${file}:${line} CardContent p-0 requires enclosing Card to set py-0 or pb-0`,
                );
              }
            }
          } else if (tag === "SheetContent" && ts.isJsxElement(node)) {
            if (!tokens.includes("w-full")) {
              bad.push(`${file}:${line} SheetContent must include w-full for mobile screens`);
            }
            for (const child of node.children) {
              if (!ts.isJsxElement(child)) continue;
              const childTag = child.openingElement.tagName.getText(sf);
              if (childTag === "div" || childTag === "form" || childTag === "dl") {
                const childTokens = extractClassTokens(child.openingElement);
                if (childTokens.includes("px-4")) {
                  const childLine =
                    sf.getLineAndCharacterOfPosition(child.openingElement.getStart(sf)).line + 1;
                  bad.push(
                    `${file}:${childLine} SheetContent body uses px-4 instead of px-6 matching SheetHeader`,
                  );
                }
              }
            }
          } else if (tag === "CardTitle" && ts.isJsxElement(node)) {
            const ALLOWED_STATUS_ICONS = new Set([
              "CircleCheckIcon",
              "CircleXIcon",
              "AlertTriangleIcon",
              "TriangleAlertIcon",
            ]);
            const findDecorativeIcon = (n: ts.Node) => {
              const childOpen = ts.isJsxElement(n)
                ? n.openingElement
                : ts.isJsxSelfClosingElement(n)
                  ? n
                  : null;
              if (childOpen && ts.isIdentifier(childOpen.tagName)) {
                const iconName = childOpen.tagName.text;
                if (iconName.endsWith("Icon") && !ALLOWED_STATUS_ICONS.has(iconName)) {
                  const childLine =
                    sf.getLineAndCharacterOfPosition(childOpen.getStart(sf)).line + 1;
                  bad.push(
                    `${file}:${childLine} CardTitle renders decorative icon ${iconName} (remove per deslop-ui)`,
                  );
                }
              }
              ts.forEachChild(n, findDecorativeIcon);
            };
            for (const child of node.children) findDecorativeIcon(child);
          } else if (tag === "TabsContent") {
            if (tokens.some((tok) => /^mt-/.test(tok))) {
              bad.push(`${file}:${line} TabsContent uses mt-* instead of pt-* padding`);
            }
          } else if (
            (tag === "div" || tag === "footer") &&
            tokens.includes("sticky") &&
            tokens.includes("bottom-0")
          ) {
            bad.push(
              `${file}:${line} floating sticky bottom-0 action bar breaks unified settings layout`,
            );
          }

          if (tag === "Card" && ts.isJsxElement(node)) {
            const nextStack = [...cardTokensStack, tokens];
            for (const child of node.children) visit(child, nextStack);
            return;
          }
        }
        ts.forEachChild(node, (child) => visit(child, cardTokensStack));
      };
      visit(sf, []);
    }

    expect(bad).toEqual([]);
  });

  it("loadSourcesAndLocales mirrors Vite glob rules for hidden dirs, node_modules, symlinks, and cycles", () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "og-conv-walk-"));
    try {
      const srcDir = path.join(tmp, "src");
      const extDir = path.join(tmp, "linked-feature");
      fs.mkdirSync(path.join(srcDir, ".hidden"), { recursive: true });
      fs.mkdirSync(path.join(srcDir, "node_modules/pkg"), { recursive: true });
      fs.mkdirSync(path.join(srcDir, "components/ui"), { recursive: true });
      fs.mkdirSync(path.join(srcDir, "i18n/locales/en-US"), { recursive: true });
      fs.mkdirSync(extDir, { recursive: true });

      fs.writeFileSync(path.join(srcDir, "main.tsx"), "export const Main = () => <div />;\n");
      fs.writeFileSync(path.join(srcDir, "main.test.tsx"), "export {};\n");
      fs.writeFileSync(path.join(srcDir, "routeTree.gen.ts"), "export {};\n");
      fs.writeFileSync(path.join(srcDir, ".dotfile.ts"), "export const hidden = 1;\n");
      fs.writeFileSync(path.join(srcDir, ".hidden/secret.ts"), "export const hidden = 2;\n");
      fs.writeFileSync(path.join(srcDir, "node_modules/pkg/vendored.ts"), "export const v = 1;\n");
      fs.writeFileSync(
        path.join(srcDir, "components/ui/button.tsx"),
        "export const B = () => null;\n",
      );
      fs.writeFileSync(path.join(srcDir, "i18n/locales/en-US/common.json"), '{"ok":"OK"}\n');
      fs.writeFileSync(path.join(extDir, "LinkedPage.tsx"), "export const L = () => <span />;\n");

      fs.symlinkSync(extDir, path.join(srcDir, "linked"));
      fs.symlinkSync(extDir, path.join(srcDir, "components/ui/linked-alias"));
      fs.symlinkSync(srcDir, path.join(srcDir, "cycle-to-root"));
      fs.symlinkSync(path.join(tmp, "does-not-exist.ts"), path.join(srcDir, "dangling.ts"));

      const loaded = loadSourcesAndLocales(srcDir);
      expect(Object.keys(loaded.allSources).sort()).toEqual([
        "./components/ui/button.tsx",
        "./components/ui/linked-alias/LinkedPage.tsx",
        "./linked/LinkedPage.tsx",
        "./main.tsx",
      ]);
      expect(Object.keys(loaded.appSources).sort()).toEqual([
        "./linked/LinkedPage.tsx",
        "./main.tsx",
      ]);
      expect(loaded.localeSources).toEqual({
        "./i18n/locales/en-US/common.json": { ok: "OK" },
      });
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });
});
