import path from "node:path";
import { fileURLToPath } from "node:url";

import { defineConfig } from "@playwright/test";

import baseConfig from "../playwright.config";

const adminWebDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

export default defineConfig({
  ...baseConfig,
  testDir: ".",
  testMatch: "readme-screenshots.spec.ts",
  webServer: baseConfig.webServer
    ? Array.isArray(baseConfig.webServer)
      ? baseConfig.webServer.map((server) => ({ ...server, cwd: adminWebDir }))
      : { ...baseConfig.webServer, cwd: adminWebDir }
    : undefined,
});
