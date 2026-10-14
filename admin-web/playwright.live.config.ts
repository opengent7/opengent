import { defineConfig, devices } from "@playwright/test";

// 对真实环境运行的用例（make e2e-m1b）：Admin Web 由 Gateway 提供，账号来自 ogctl e2e 的状态文件。
// E2E_BASE_URL 为 Gateway 地址（例如 http://localhost:8080），OPENGENT_E2E_STATE 为状态文件路径。
const base = (process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");

export default defineConfig({
  testDir: "e2e-live",
  fullyParallel: false,
  workers: 1,
  forbidOnly: Boolean(process.env.CI),
  reporter: "list",
  timeout: 60_000,
  use: {
    baseURL: `${base}/admin/`,
    trace: "retain-on-failure",
    locale: "zh-CN",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
