import { fileURLToPath } from "node:url";

import babel, { defineRolldownBabelPreset } from "@rolldown/plugin-babel";
import tailwindcss from "@tailwindcss/vite";
import { tanstackRouter } from "@tanstack/router-plugin/vite";
import react, { reactCompilerPreset } from "@vitejs/plugin-react";
import { defineConfig, type PluginOption } from "vite-plus";

import { parallelReactCompilerPlugins } from "./scripts/parallel-react-compiler";
import { resolveVitestMaxWorkers } from "./scripts/worker-budget";

const apiTarget = process.env.OPENGENT_API_URL?.trim() || "http://localhost:8080";
const isVitest = Boolean(process.env.VITEST);
const enableSourcemap = process.env.VITE_SOURCEMAP !== "false";

const babelExclude =
  /[\/\\]node_modules[\/\\]|routeTree\.gen\.ts|sdk[\/\\]typescript[\/\\]src[\/\\]|src[\/\\]components[\/\\]icons\.ts$|\.json(?:$|\?)/;
const reactJsxCodeFilter = /forwardRef|memo|\b(?:[A-Z]|use[A-Z0-9])/;
const reactTsCodeFilter =
  /\buse[A-Z0-9]|\buse\s*\(|["']use memo["']|createElement|\bReact\.|\bforwardRef\b|\bmemo\(|\bjsx(?:s|DEV)?\(/;
const baseReactCompilerPreset = reactCompilerPreset();
const reactCompilerTsPreset = defineRolldownBabelPreset({
  ...baseReactCompilerPreset,
  rolldown: {
    ...baseReactCompilerPreset.rolldown,
    filter: {
      ...baseReactCompilerPreset.rolldown.filter,
      code: reactTsCodeFilter,
    },
  },
});

const jsdomTsTests = [
  "src/api/errors.test.ts",
  "src/features/instances/failure.test.ts",
  "src/api/queryClient.test.ts",
  "src/features/auth/session.test.ts",
  "src/features/auth/ssoVerify.test.ts",
  "src/features/custom-images/schema.test.ts",
  "src/features/instances/useInstanceAction.test.ts",
  "src/features/model-gateway/api.test.ts",
  "src/features/model-gateway/providerDraft.prop.test.ts",
  "src/features/settings/schema.test.ts",
  "src/hooks/useCursorPage.test.ts",
  "src/hooks/useCursorPage.prop.test.ts",
  "src/i18n/i18n.test.ts",
  "src/i18n/terminology.test.ts",
  "src/lib/scrollRestoration.test.ts",
  "src/lib/status.test.ts",
  "src/router.test.ts",
  "src/routes/routeLoaders.test.ts",
  "src/theme/brand.test.ts",
  "src/theme/theme.test.ts",
];

type BabelPlugin = Awaited<ReturnType<typeof babel>>;

async function serveOnly(plugin: Promise<BabelPlugin>): Promise<Awaited<PluginOption>> {
  return { ...(await plugin), apply: "serve" as const };
}

export default defineConfig({
  base: "/admin/",
  plugins: [
    tanstackRouter({
      autoCodeSplitting: true,
      routeFileIgnorePattern: "\\.test\\.tsx?$",
      codeSplittingOptions: {
        defaultBehavior: [
          ["loader"],
          ["component"],
          ["pendingComponent"],
          ["errorComponent"],
          ["notFoundComponent"],
        ],
        splitBehavior: ({ routeId }) => {
          if (routeId === "__root__") {
            return [["component"], ["pendingComponent"], ["errorComponent"], ["notFoundComponent"]];
          }
          if (routeId === "/_app") {
            return [["loader"], ["component"], ["errorComponent"], ["notFoundComponent"]];
          }
        },
      },
    }),
    react(),
    ...(isVitest
      ? []
      : [
          ...parallelReactCompilerPlugins({
            sourceMap: enableSourcemap,
            rules: [
              {
                name: "opengent:parallel-react-compiler-jsx",
                include: /^[^?#]*\.[jt]sx(?:[?#]|$)/,
                exclude: babelExclude,
                codeFilter: reactJsxCodeFilter,
              },
              {
                name: "opengent:parallel-react-compiler-ts",
                include: /^[^?#]*\.[cm]?[jt]s(?:[?#]|$)/,
                exclude: babelExclude,
                codeFilter: reactTsCodeFilter,
              },
            ],
          }),
          serveOnly(
            babel({
              include: /^[^?#]*\.[jt]sx(?:[?#]|$)/,
              exclude: babelExclude,
              sourceMap: enableSourcemap,
              parserOpts: { plugins: ["typescript", "jsx"] },
              presets: [baseReactCompilerPreset],
            }),
          ),
          serveOnly(
            babel({
              include: /^[^?#]*\.[cm]?[jt]s(?:[?#]|$)/,
              exclude: babelExclude,
              sourceMap: enableSourcemap,
              parserOpts: { plugins: ["typescript"] },
              presets: [reactCompilerTsPreset],
            }),
          ),
        ]),
    tailwindcss(),
  ],
  resolve: {
    tsconfigPaths: true,
    dedupe: ["react", "react-dom"],
    alias: {
      "@opengent/sdk": fileURLToPath(new URL("../sdk/typescript/src/index.ts", import.meta.url)),
    },
  },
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
    sourcemap: enableSourcemap,
    rolldownOptions: {
      output: {
        codeSplitting: {
          minSize: 16_000,
          groups: [
            {
              name: "vendor-react",
              test: /node_modules\/(react|react-dom|scheduler)\//,
              priority: 40,
            },
            {
              name: "vendor-helpers",
              test: /node_modules\/(tslib|clsx|tailwind-merge|class-variance-authority|use-sync-external-store|zustand)\/|node_modules\/@tabler\/icons-react\/dist\/esm\/(createReactComponent|defaultAttributes)/,
              includeDependenciesRecursively: false,
              priority: 35,
            },
            {
              name: "vendor-table",
              test: /node_modules\/@tanstack\/(react-table|table-core)\//,
              priority: 32,
            },
            {
              name: "vendor-tanstack",
              test: /node_modules\/@tanstack\//,
              priority: 30,
            },
            {
              name: "i18n-shell-zh-CN",
              test: /src\/i18n\/locales\/zh-CN\/(nav|shell|status)\.json$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 26,
            },
            {
              name: "i18n-shell-en-US",
              test: /src\/i18n\/locales\/en-US\/(nav|shell|status)\.json$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 26,
            },
            {
              name: "vendor-i18n",
              test: /node_modules\/(i18next|react-i18next)\//,
              includeDependenciesRecursively: false,
              priority: 25,
            },
            {
              name: "vendor-charts",
              test: /node_modules\/(recharts|d3-|victory-vendor|react-redux|@reduxjs|immer|reselect|es-toolkit|decimal\.js-light)\//,
              priority: 25,
            },
            {
              name: "vendor-cmdk",
              test: /node_modules\/(cmdk|@radix-ui|react-remove-scroll|react-style-singleton|use-callback-ref|use-sidecar|aria-hidden|get-nonce)\//,
              priority: 25,
            },
            {
              name: "vendor-zod-util",
              test: /node_modules\/zod\/v4\/core\/(?:core|util)\.js$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 23,
            },
            {
              name: "vendor-zod",
              test: /node_modules\/zod\/(?!v4\/locales\/(?:zh-CN|en)\.js$)/,
              includeDependenciesRecursively: false,
              priority: 22,
            },
            {
              name: "vendor-rhf",
              test: /node_modules\/(react-hook-form|@hookform)\//,
              priority: 22,
            },
            {
              name: "vendor-icons",
              test: /node_modules\/@tabler\/icons-react\/dist\/esm\/icons\/(?!Icon(?:AlertCircle|AlertTriangle|Check|ChevronLeft|ChevronRight|CircleCheck|Copy|DeviceDesktop|InfoCircle|Language|Loader2|Moon|OctagonMinus|Sun|X)\.mjs$)/,
              includeDependenciesRecursively: false,
              priority: 20,
            },
            {
              name: "vendor-icons-core",
              test: /node_modules\/@tabler\/icons-react\/dist\/esm\/icons\/Icon(?:AlertCircle|AlertTriangle|Check|ChevronLeft|ChevronRight|CircleCheck|Copy|DeviceDesktop|InfoCircle|Language|Loader2|Moon|OctagonMinus|Sun|X)\.mjs$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 19,
            },
            {
              name: "vendor-baseui-nav",
              test: /node_modules\/@base-ui\/react\/(tabs|menu)\//,
              includeDependenciesRecursively: false,
              priority: 18,
            },
            {
              name: "vendor-baseui-shell",
              test: /node_modules\/@base-ui\/react\/(popover|avatar)\//,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 18,
            },
            {
              name: "vendor-baseui-toggle",
              test: /node_modules\/@base-ui\/react\/(toggle|toggle-group)\//,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 18,
            },
            {
              name: "vendor-baseui-toast",
              test: /node_modules\/@base-ui\/react\/toast\//,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 18,
            },
            {
              name: "vendor-baseui-dialog",
              test: /node_modules\/@base-ui\/react\/dialog\//,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 18,
            },
            {
              name: "vendor-baseui-app",
              test: /node_modules\/@base-ui\/react\/(alert-dialog|select|scroll-area|switch|checkbox|checkbox-group)\//,
              includeDependenciesRecursively: false,
              priority: 18,
            },
            {
              name: "vendor-baseui-core",
              test: /node_modules\/@floating-ui\/utils\/|node_modules\/@base-ui\/utils\/(useStableCallback|useRefWithInit|reactVersion|error|safeReact|useIsoLayoutEffect|mergeObjects|formatErrorMessage|owner|useMergedRefs|getReactElementRef|warn|empty)\b|node_modules\/@base-ui\/react\/(utils\/(dispatchClickWithModifiers|resolveClassName|resolveStyle|useFocusableWhenDisabled)|button|merge-props|use-render|separator|internals\/(use-button|useRenderElement|getStateAttributesProps|composite\/root\/CompositeRootContext))/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 19,
            },
            {
              name: "vendor-baseui-floating",
              test: /node_modules\/(@base-ui\/utils|@floating-ui)\/|node_modules\/@base-ui\/react\/(utils|internals|floating-ui-react|tooltip|input|field|toolbar|menubar|context-menu|direction-provider|csp-provider)\//,
              includeDependenciesRecursively: false,
              priority: 17,
            },
            {
              name: "auth-ui",
              test: /src\/components\/(BrandMark|ui\/(card|field|label|separator|spinner))\.tsx$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 15,
            },
            {
              name: "shell-ui",
              test: /src\/hooks\/use-mobile\.ts$|src\/components\/ui\/(dropdown-menu|popover|tooltip|avatar|kbd|sidebar)\.tsx$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 15,
            },
            {
              name: "display-ui",
              test: /src\/(lib\/status|hooks\/useTimeZoneFormats)\.ts$|src\/components\/(PageHeader|StatusBadge|OverviewPrimitives|SetupChecklistCard|StepBadge|BackLink|ui\/(badge|toggle|toggle-group))\.tsx$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 15,
            },
            {
              name: "lazy-boundaries",
              test: /src\/components\/Lazy(?:Panel|Dialog)Boundary\.tsx$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 15,
            },
            {
              name: "app-hooks",
              test: /src\/hooks\/(?:useRowWindow|useCursorPage|useSecondTick|useDebouncedValue|useDirtyGuard|useSyncedDebouncedFilter)\.ts$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 15,
            },
            {
              name: "app-dialog-ui",
              test: /src\/components\/ui\/(?:dialog|modal-surface)\.tsx$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 14,
            },
            {
              name: "app-overlay-ui",
              test: /src\/components\/(?:ConfirmDialog|ui\/(?:alert-dialog|sheet))\.tsx$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 14,
            },
            {
              name: "app-form-ui",
              test: /src\/components\/(?:ArchiveDropzone|FormDialogFooter|SearchInput|DebouncedSearchInput|ui\/(?:select|input|input-group|textarea|switch|checkbox|radio-card-group))\.tsx$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 14,
            },
            {
              name: "shell-apis",
              test: /src\/api\/polling\.ts$|src\/features\/(shell\/(context|pending)|dashboard\/api|notifications\/api|instances\/actions|agents\/api|config\/api|custom-images\/(api|useImageAccess)|platform\/api)\.ts$/,
              includeDependenciesRecursively: false,
              minSize: 0,
              priority: 13,
            },
            {
              name: "entry-core",
              test: /sdk\/typescript\/src\/|node_modules\/openapi-fetch\/|src\/(api\/(client|errors|queryClient|pagination)|hooks\/useApiMutation|lib\/(format|utils|timezones|zodCsp)|i18n\/(index|routeNamespaces|bundles\/namespaces)|features\/(auth\/(api|crossTab|redirect|session)|tenants\/api|shell\/store|access\/(guard|permissions)|audit\/range|platform\/verification|instances\/operationPollers|custom-images\/constants|[^/]+\/search))\.ts$|src\/components\/(ErrorAlert|CopyButton|ui\/(button|alert|empty|skeleton|toast))\.tsx$/,
              includeDependenciesRecursively: false,
              priority: 10,
            },
          ],
        },
      },
    },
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
  lint: {
    ignorePatterns: ["dist", "node_modules", "**/routeTree.gen.ts"],
    plugins: ["eslint", "oxc", "react", "unicorn", "typescript", "jsx-a11y"],
    jsPlugins: ["@shadcn/lint"],
    settings: { shadcn: { ui: "~/components/ui" } },
    categories: { correctness: "error", suspicious: "warn", perf: "warn" },
    rules: {
      "oxc/no-accumulating-spread": "error",
      "react/memo-dependencies": "error",
      "react/purity": "error",
      "react/refs": "error",
      "react/exhaustive-effect-dependencies": "error",
      "react/set-state-in-effect": "error",
      "react/immutability": "error",
      "react/no-array-index-key": "error",
      // external: TanStack Table column definitions require render functions passed via props.
      "react/no-unstable-nested-components": ["error", { allowAsProps: true }],
      "react/static-components": "error",
      "react/capitalized-calls": "error",
      // external: Base UI render props and scrollable log regions trigger false positives in these jsx-a11y rules.
      "jsx-a11y/control-has-associated-label": "off",
      "jsx-a11y/no-noninteractive-tabindex": "off",
      "jsx-a11y/prefer-tag-over-role": "off",
      "jsx-a11y/no-autofocus": "off",
      "typescript/no-extraneous-class": "error",
      "eslint/no-empty-pattern": "error",
      "eslint/no-new": "error",
      "unicorn/no-useless-spread": "error",
      "eslint/no-unused-vars": [
        "error",
        { argsIgnorePattern: "^_", varsIgnorePattern: "^_", caughtErrorsIgnorePattern: "^_" },
      ],
      "eslint/no-unsafe-optional-chaining": "error",
      "eslint/no-unneeded-ternary": "error",
      "unicorn/no-useless-fallback-in-spread": "error",
      "unicorn/require-module-specifiers": "error",
      "react-in-jsx-scope": "off",
      "react-hooks/exhaustive-deps": "off",
      "eslint/no-shadow": "off",
      "eslint/no-await-in-loop": "off",
      "eslint/no-underscore-dangle": "off",
      "unicorn/consistent-function-scoping": "off",
      "unicorn/no-array-sort": "off",
      "unicorn/prefer-array-find": "off",
      "unicorn/prefer-add-event-listener": "off",
      "unicorn/prefer-string-starts-ends-with": "off",
      "unicorn/prefer-set-has": "off",
      "unicorn/no-new-array": "off",
      "unicorn/no-array-reverse": "off",
      "oxc/no-map-spread": "off",
      "react/no-object-type-as-default-prop": "off",
      "react/jsx-no-constructed-context-values": "off",
      "typescript/no-explicit-any": "error",
      "typescript/ban-ts-comment": ["error", { "ts-expect-error": "allow-with-description" }],
      "shadcn/no-raw-colors": "error",
      "shadcn/no-unknown-classes": "error",
      "eslint/no-restricted-imports": [
        "error",
        {
          patterns: [
            {
              group: ["../../../*"],
              message: "Use the ~/ path alias instead of relative imports deeper than two levels.",
            },
            {
              group: [
                "lucide-react",
                "@tabler/icons-react",
                "@tabler/icons-react/**",
                "antd",
                "@mui/*",
                "element-plus",
                "styled-components",
                "@emotion/*",
                "redux",
                "@reduxjs/toolkit",
                "axios",
              ],
              message:
                "Import icons through ~/components/icons; forbidden UI/state/HTTP libraries are disallowed.",
            },
          ],
        },
      ],
    },
    overrides: [
      {
        // external: Single unified Tabler icon facade allowed to import @tabler/icons-react directly.
        files: ["src/components/icons.ts"],
        rules: {
          "eslint/no-restricted-imports": "off",
        },
      },
      {
        // external: Upstream shadcn UI primitives wire Label via caller htmlFor and InputGroup click focus.
        files: ["src/components/ui/**"],
        rules: {
          "jsx-a11y/label-has-associated-control": "off",
          "jsx-a11y/click-events-have-key-events": "off",
          "jsx-a11y/no-noninteractive-element-interactions": "off",
        },
      },
    ],
  },
  test: {
    pool: "vmThreads",
    vmMemoryLimit: "384Mb",
    maxWorkers: resolveVitestMaxWorkers(),
    // external: i18next-icu ESM entry imports intl-messageformat CJS default export and needs Vite transform in Vitest.
    server: { deps: { inline: ["i18next-icu"] } },
    projects: [
      {
        extends: true,
        test: {
          name: "node",
          environment: "node",
          testTimeout: 15_000,
          include: ["src/**/*.test.ts"],
          exclude: jsdomTsTests,
        },
      },
      {
        extends: true,
        test: {
          name: "jsdom",
          environment: "jsdom",
          testTimeout: 15_000,
          include: ["src/**/*.test.tsx", ...jsdomTsTests],
          setupFiles: ["./src/test/setup.ts"],
        },
      },
    ],
  },
});
