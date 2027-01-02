import { defineConfig, devices } from "@playwright/test";

import { resolvePlaywrightWorkers } from "./scripts/worker-budget";

const port = Number(process.env.E2E_PORT ?? 5181);

export default defineConfig({
  testDir: "e2e",
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  // external: GitHub Actions runners provide 2-4 vCPUs, so Playwright's default half-CPU worker count under-utilizes consolidated CI shards, while high-core local machines oversubscribe RAM across concurrent agent runs.
  workers: resolvePlaywrightWorkers(),
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: `http://localhost:${port}/admin/`,
    trace: "retain-on-failure",
    locale: "zh-CN",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    command: `${process.env.E2E_PREBUILT ? "" : "node scripts/ensure-dist.mjs && "}pnpm preview --port ${port} --strictPort`,
    url: `http://localhost:${port}/admin/`,
    reuseExistingServer: false,
    timeout: 120_000,
  },
});
