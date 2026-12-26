export function computeDistFingerprint(adminWebDir: string, env?: NodeJS.ProcessEnv): string | null;

export function collectDistManifest(distDir: string): Array<{ rel: string; sha256: string }> | null;

export function acquireLock(
  lockDir: string,
  timeoutMs?: number,
  hooks?: {
    fsOps?: Record<string, (...args: never[]) => unknown>;
    isAlive?: (pid: number) => boolean;
    sleep?: (ms: number) => void;
    now?: () => number;
  },
): () => void;

export function resolvePnpmBuildCommand(platform?: NodeJS.Platform): {
  cmd: string;
  args: string[];
};

export function ensureDist(options: {
  adminWebDir: string;
  env?: NodeJS.ProcessEnv;
  runBuild?: (adminWebDir: string, env: NodeJS.ProcessEnv) => void;
  log?: (msg: string) => void;
  lockDir?: string;
  lockTimeoutMs?: number;
}): {
  rebuilt: boolean;
  fingerprint: string | null;
};
