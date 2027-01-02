import os from "node:os";
import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.E2E_PORT ?? 5181);

function resolvePlaywrightWorkers(): number {
  const raw = process.env.PLAYWRIGHT_WORKERS?.trim();
  if (raw) {
    const parsed = Number(raw);
    if (Number.isInteger(parsed) && parsed >= 1) {
      return parsed;
    }
  }
  const cpus =
    typeof os.availableParallelism === "function" ? os.availableParallelism() : os.cpus().length;
  if (process.env.CI) {
    return Math.max(1, Math.min(4, cpus));
  }
  return Math.max(1, Math.min(4, Math.floor(cpus / 2)));
}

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
