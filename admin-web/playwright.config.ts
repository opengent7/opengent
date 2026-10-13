import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.E2E_PORT ?? 5181);

// 冒烟测试跑在构建产物上（vp preview）；需要后端的流程用例在 W2 起接入 make dev 的环境。
export default defineConfig({
  testDir: "e2e",
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: `http://localhost:${port}/admin/`,
    trace: "retain-on-failure",
    locale: "zh-CN",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    command: `pnpm build && pnpm preview --port ${port} --strictPort`,
    url: `http://localhost:${port}/admin/`,
    // 总是重新构建并启动，避免复用残留的旧构建。
    reuseExistingServer: false,
    timeout: 120_000,
  },
});
