import ts from "typescript";
import { describe, expect, it } from "vite-plus/test";

import pkg from "../package.json";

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
          const scopeText = fn ? source.slice(fn.getStart(sf), fn.getEnd()) : source;
          const code = stripComments(scopeText);
          const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1;

          const hasInlineComponent =
            /\b(?:ErrorAlert|SpecErrorAlert|SettingsCardForm)\b|<Alert\b|<ConfirmDialog[\s\S]*?\berror=/.test(
              code,
            );
          const usesMutationError = new RegExp(`\\b${varName}\\.(?:error|isError)\\b`).test(code);
          const catchesMutateAsync = new RegExp(
            `\\btry\\s*\\{[\\s\\S]{0,600}\\b${varName}\\.mutateAsync\\b[\\s\\S]{0,600}\\}\\s*catch\\b`,
          ).test(code);
          const setsErrorInOnError = new RegExp(
            `\\b${varName}\\.mutate\\s*\\([^;]{0,300}\\bonError\\s*:\\s*(?:set\\w*Err\\w*|\\([^)]*\\)\\s*=>\\s*\\{?[^}]*set\\w*Err\\w*)`,
          ).test(code);

          if (
            !hasToastErrorFalse &&
            hasInlineComponent &&
            (usesMutationError || catchesMutateAsync || setsErrorInOnError)
          ) {
            missingToastSuppression.push(`${file}:${line} (${varName})`);
          }

          if (hasToastErrorFalse) {
            const handlesLocally =
              hasOnErrorOption ||
              usesMutationError ||
              new RegExp(`\\b${varName}\\.mutateAsync\\b`).test(code) ||
              new RegExp(`\\b${varName}\\.mutate\\s*\\([^;]*\\bonError\\b`).test(code);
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
  });
});
