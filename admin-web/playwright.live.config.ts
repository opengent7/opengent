import { defineConfig, devices } from "@playwright/test";

// 对真实环境运行的用例（make e2e-m1b）：Admin Web 由 Gateway 提供，账号来自 ogctl e2e 的状态文件。
// E2E_M3=1 只选择成员 Web 核心、恢复、Runtime 同步（R6 / R13）与桌面端（E2E_DESKTOP_ROOT）用例，用 E2E_STATE_FILE 读取状态；默认仍只运行 Admin Web。
// E2E_MODEL_GATEWAY=1 只选择模型网关验收用例（/p/ 一个、/m/ 原生协议与跨协议各一个真实回合，M6 L），由 scripts/e2e-m1a.sh 在其后检查账本。
// E2E_MEMBER_SSH_HOST=<ssh 目标> 只选择成员自助 SSH 机器用例（member-ssh-machines.spec.ts，需要 E2E_DESKTOP_ROOT）。
// E2E_DESKTOP_APP=<打包后的桌面端可执行文件> 只选择打包桌面端的平台模式与模型网关用例（member-desktop-gateway.spec.ts）。
// E2E_BASE_URL 为 Gateway 地址（例如 http://localhost:8080），OPENGENT_E2E_STATE 为状态文件路径。
// 成员侧用例（真实 Runtime）：不留 trace（可能含凭据），操作统一 30 秒超时。
const live =
  process.env.E2E_M3 === "1" ||
  process.env.E2E_MODEL_GATEWAY === "1" ||
  Boolean(process.env.E2E_DESKTOP_APP) ||
  Boolean(process.env.E2E_MEMBER_SSH_HOST);
const base = (process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");

export default defineConfig({
  testDir: "e2e-live",
  testMatch: process.env.E2E_DESKTOP_APP
    ? "member-desktop-gateway.spec.ts"
    : process.env.E2E_MEMBER_SSH_HOST
      ? "member-ssh-machines.spec.ts"
      : process.env.E2E_MODEL_GATEWAY === "1"
        ? "member-model-gateway.spec.ts"
        : process.env.E2E_M3 === "1"
          ? [
              "member-web.spec.ts",
              "member-recovery.spec.ts",
              "member-rebuild.spec.ts",
              "member-runtime-sync.spec.ts",
              "member-desktop.spec.ts",
            ]
          : "admin.spec.ts",
  fullyParallel: false,
  workers: 1,
  forbidOnly: Boolean(process.env.CI),
  reporter: "list",
  timeout: 60_000,
  use: {
    baseURL: `${base}/admin/`,
    trace: live ? "off" : "retain-on-failure",
    // Credentials and pairing tickets must never enter screenshots or videos.
    screenshot: "off",
    video: "off",
    actionTimeout: live ? 30_000 : 0,
    locale: "zh-CN",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
