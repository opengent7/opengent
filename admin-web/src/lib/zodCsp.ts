// external: Zod 4 JIT compilation probes Function(), which violates strict CSP without unsafe-eval.
const g = globalThis as typeof globalThis & { __zod_globalConfig?: Record<string, unknown> };
g.__zod_globalConfig ??= {};
g.__zod_globalConfig.jitless = true;
