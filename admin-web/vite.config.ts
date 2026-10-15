import { fileURLToPath } from "node:url";

import babel from "@rolldown/plugin-babel";
import tailwindcss from "@tailwindcss/vite";
import { tanstackRouter } from "@tanstack/router-plugin/vite";
import react, { reactCompilerPreset } from "@vitejs/plugin-react";
import { defineConfig } from "vite-plus";

// 开发时把 /api 代理到控制面（make dev 起的 server，默认 :8080）。
const apiTarget = process.env.OPENGENT_API_URL?.trim() || "http://localhost:8080";

export default defineConfig({
  // Admin Web 挂在 /admin 下，与 Gateway 的实例路由共用一个域名（需求文档 §10）。
  base: "/admin/",
  plugins: [
    tanstackRouter({ autoCodeSplitting: true }),
    react(),
    babel({
      parserOpts: { plugins: ["typescript", "jsx"] },
      presets: [reactCompilerPreset()],
    }),
    tailwindcss(),
  ],
  resolve: {
    tsconfigPaths: true,
    dedupe: ["react", "react-dom"],
    alias: {
      // 直接使用 SDK 源码，开发与测试都不需要先构建 sdk/typescript。
      "@opengent/sdk": fileURLToPath(new URL("../sdk/typescript/src/index.ts", import.meta.url)),
    },
  },
  // 预览（Playwright 用例运行的构建产物）使用与 Gateway 相同的 CSP（server/internal/gateway 的 securityHeaders），
  // 让违反 CSP 的写法（内联脚本、内联 <style>）在测试中暴露。
  preview: {
    headers: {
      "Content-Security-Policy":
        "default-src 'self'; frame-ancestors 'none'; base-uri 'self'; object-src 'none'",
    },
  },
  server: {
    port: Number(process.env.PORT ?? 5180),
    strictPort: true,
    proxy: { "/api": { target: apiTarget, changeOrigin: true } },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    sourcemap: true,
  },
  fmt: {
    ignorePatterns: [
      "dist",
      "node_modules",
      "**/routeTree.gen.ts",
      "playwright-report",
      "test-results",
    ],
    sortPackageJson: {},
  },
  // 与 t3code 的 lint 配置一致（插件、类别、@shadcn/lint），去掉 t3code 自有规则。
  lint: {
    ignorePatterns: ["dist", "node_modules", "**/routeTree.gen.ts"],
    plugins: ["eslint", "oxc", "react", "unicorn", "typescript"],
    jsPlugins: ["@shadcn/lint"],
    settings: { shadcn: { ui: "~/components/ui" } },
    categories: { correctness: "error", suspicious: "warn", perf: "warn" },
    rules: {
      "react-in-jsx-scope": "off",
      "react-hooks/exhaustive-deps": "off",
      "eslint/no-shadow": "off",
      "unicorn/consistent-function-scoping": "off",
      "unicorn/no-array-sort": "off",
      "oxc/no-map-spread": "off",
      // TanStack Table 的列定义以对象属性传入 cell / header 渲染函数。
      "react/no-unstable-nested-components": ["warn", { allowAsProps: true }],
      "typescript/no-explicit-any": "error",
      "typescript/ban-ts-comment": ["error", { "ts-expect-error": "allow-with-description" }],
    },
  },
  test: {
    // ICU 的 ESM 入口需经 Vite 转换，避免 Node 将 intl-messageformat 的 CJS 默认导出读成对象。
    server: { deps: { inline: ["i18next-icu"] } },
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["./src/test/setup.ts"],
  },
});
