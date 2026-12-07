import { defineConfig, devices } from "@playwright/test";

// 真实环境 E2E：需设 E2E_BASE_URL + OPENGENT_E2E_STATE（或 E2E_STATE_FILE）。
// 可选子集：E2E_M3=1、E2E_MODEL_GATEWAY=1、E2E_DESKTOP_APP、E2E_DESKTOP_ROOT + E2E_DESKTOP_LOCAL_MODELS=1。
const live =
  process.env.E2E_M3 === "1" ||
  process.env.E2E_MODEL_GATEWAY === "1" ||
  process.env.E2E_DESKTOP_LOCAL_MODELS === "1" ||
  Boolean(process.env.E2E_DESKTOP_APP);
const base = (process.env.E2E_BASE_URL ?? "http://localhost:8080").replace(/\/$/, "");

export default defineConfig({
  testDir: "e2e-live",
  testMatch: process.env.E2E_DESKTOP_APP
    ? "member-desktop-gateway.spec.ts"
    : process.env.E2E_DESKTOP_LOCAL_MODELS === "1"
      ? "member-desktop-local-models.spec.ts"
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
