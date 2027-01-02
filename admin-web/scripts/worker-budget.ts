import os from "node:os";

function defaultCpuCount(): number {
  return typeof os.availableParallelism === "function"
    ? os.availableParallelism()
    : os.cpus().length;
}

export function isCIEnv(env: Readonly<Record<string, string | undefined>> = process.env): boolean {
  const raw = env.CI?.trim().toLowerCase();
  return Boolean(raw && raw !== "false" && raw !== "0");
}

export function parsePositiveInt(raw: string | undefined): number | undefined {
  const trimmed = raw?.trim();
  if (!trimmed || !/^[1-9]\d*$/.test(trimmed)) {
    return undefined;
  }
  const parsed = Number(trimmed);
  return Number.isSafeInteger(parsed) && parsed >= 1 ? parsed : undefined;
}

export function resolveVitestMaxWorkers(
  env: Readonly<Record<string, string | undefined>> = process.env,
  cpuCount: number = defaultCpuCount(),
): number | undefined {
  const explicit = parsePositiveInt(env.VITEST_MAX_WORKERS);
  if (explicit !== undefined) {
    return explicit;
  }
  if (isCIEnv(env)) {
    return undefined;
  }
  const cpus = Math.max(1, Math.floor(cpuCount));
  return Math.max(1, Math.min(6, Math.floor(cpus / 2)));
}

export function resolvePlaywrightWorkers(
  env: Readonly<Record<string, string | undefined>> = process.env,
  cpuCount: number = defaultCpuCount(),
): number {
  const explicit = parsePositiveInt(env.PLAYWRIGHT_WORKERS);
  if (explicit !== undefined) {
    return explicit;
  }
  const cpus = Math.max(1, Math.floor(cpuCount));
  if (isCIEnv(env)) {
    return Math.max(1, Math.min(4, cpus));
  }
  return Math.max(1, Math.min(4, Math.floor(cpus / 2)));
}
