export function computeDistFingerprint(adminWebDir: string, env?: NodeJS.ProcessEnv): string;

export function ensureDist(options: {
  adminWebDir: string;
  env?: NodeJS.ProcessEnv;
  runBuild?: (adminWebDir: string, env: NodeJS.ProcessEnv) => void;
  log?: (msg: string) => void;
}): {
  rebuilt: boolean;
  fingerprint: string;
};
