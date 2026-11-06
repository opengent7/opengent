import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.E2E_PORT ?? 5181);

// 冒烟测试跑在构建产物上（vp preview）；需要后端的流程用例在 W2 起接入 make dev 的环境。
export default defineConfig({
  testDir: "e2e",
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  // GitHub 私有仓库的 runner 只有 2 个 vCPU，默认（核数一半）只开 1 个 worker；用例都走页面级 mock，可以并行。
  workers: process.env.CI ? 2 : undefined,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: {
    baseURL: `http://localhost:${port}/admin/`,
    trace: "retain-on-failure",
    locale: "zh-CN",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    // E2E_PREBUILT=1：dist 已由 CI 的构建任务产出，只启动预览，不重复构建。
    command: `${process.env.E2E_PREBUILT ? "" : "pnpm build && "}pnpm preview --port ${port} --strictPort`,
    url: `http://localhost:${port}/admin/`,
    // 总是重新构建并启动，避免复用残留的旧构建。
    reuseExistingServer: false,
    timeout: 120_000,
  },
});
