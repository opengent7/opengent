import fs from "node:fs";

import ts from "typescript";
import { describe, expect, it } from "vite-plus/test";

import pkg from "../package.json";
import { LOCALES, LOCALE_STORAGE_KEY } from "./i18n/index";
import { COLOR_THEMES, THEME_MODES, THEME_STORAGE_KEY } from "./theme/theme";

const appSources = import.meta.glob<string>(
  ["./**/*.{ts,tsx}", "!./**/*.test.{ts,tsx}", "!./routeTree.gen.ts", "!./components/ui/**"],
  { query: "?raw", import: "default", eager: true },
);

const allSources = import.meta.glob<string>(
  ["./**/*.{ts,tsx}", "!./**/*.test.{ts,tsx}", "!./routeTree.gen.ts"],
  { query: "?raw", import: "default", eager: true },
);

const FORBIDDEN_PACKAGES = [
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

function stripComments(source: string): string {
  let out = "";
  let i = 0;
  let quote: string | null = null;
  while (i < source.length) {
    const ch = source[i]!;
    const next = source[i + 1];
    if (quote) {
      out += ch;
      if (ch === "\\" && i + 1 < source.length) {
        out += next!;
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

    const unwrapExpr = (expr: ts.Expression): ts.Expression => {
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
      const sf = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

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
    const findMethods = (node: ts.Node) => {
      if (
        ts.isVariableDeclaration(node) &&
        ts.isIdentifier(node.name) &&
        node.name.text === "operations" &&
        node.initializer
      ) {
        const obj = unwrap(node.initializer);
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
      const expr = unwrap(rawExpr);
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
        const callee = unwrap(expr.expression);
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
      const unwrapped = unwrap(arg);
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
        const paramsObj = paramsProp ? unwrap(paramsProp.initializer) : null;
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
      const expr = unwrap(rawExpr);
      if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) {
        return [expr.text];
      }
      if (ts.isIdentifier(expr)) {
        const init = resolveBindingInit(expr.text, fromNode, sf);
        return init ? resolveStringCandidates(init, init, sf, depth + 1) : null;
      }
      if (ts.isElementAccessExpression(expr) && ts.isIdentifier(expr.expression)) {
        const init = resolveBindingInit(expr.expression.text, fromNode, sf);
        const unwrapped = init ? unwrap(init) : null;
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
      const sf = ts.createSourceFile(
        file,
        source,
        ts.ScriptTarget.Latest,
        true,
        file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
      );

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
                    const callee = unwrap(n.expression);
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
          const callee = unwrap(node.expression);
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
      const sf = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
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
});
