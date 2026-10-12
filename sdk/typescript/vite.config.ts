import { defineConfig } from "vite-plus";

export default defineConfig({
  pack: {
    entry: ["src/index.ts"],
    format: ["esm", "cjs"],
    dts: true,
    platform: "neutral",
    clean: true,
  },
  test: {
    include: ["src/**/*.test.ts", "contract/**/*.test.ts"],
  },
});
