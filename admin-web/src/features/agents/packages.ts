import type { components } from "@opengent/sdk";

type AgentPackages = components["schemas"]["AgentPackages"];
type AgentVersion = components["schemas"]["AgentVersion"];
type TenantAgent = components["schemas"]["TenantAgent"];

export const BINARY_PLATFORMS = ["linux-x64", "linux-arm64"] as const;
export type BinaryPlatform = (typeof BINARY_PLATFORMS)[number];

export type BinaryRow = { url: string; sha256: string; command: string };

/** ACP 版本制品表单（M6 A1）：npm 与 binary 二选一。 */
export type PackagesForm =
  | { kind: "npm"; npm: string; integrity: string }
  | { kind: "binary"; binary: Partial<Record<BinaryPlatform, BinaryRow>> };

/** 校验失败时返回的错误 key（platform:agents.packages.errors.*）。 */
export type PackagesError =
  | "npmSpec"
  | "integrity"
  | "binaryEmpty"
  | "binaryURL"
  | "sha256"
  | "command";

export type PackagesResult =
  | { ok: true; value: AgentPackages }
  | { ok: false; error: PackagesError };

const NPM_NAME = /^(@[a-z0-9][a-z0-9._-]*\/)?[a-z0-9][a-z0-9._-]*$/;
const INTEGRITY = /^sha512-[A-Za-z0-9+/]{86}==$/;
const SHA256 = /^[0-9a-f]{64}$/;

function validCommand(p: string): boolean {
  if (p === "" || p.length > 256 || p.startsWith("/") || p.includes("\\")) return false;
  const parts = p.split("/");
  return parts.every((s) => s !== "" && s !== "." && s !== "..");
}

function validHttpsURL(raw: string): boolean {
  try {
    const u = new URL(raw);
    return u.protocol === "https:" && u.host !== "" && u.username === "" && u.password === "";
  } catch {
    return false;
  }
}

/**
 * 按表单生成 createAgentVersion 的 packages，规则与后端 domain.NormalizeAgentPackages 一致，只用于提前提示，
 * 以服务端结果为准。npm 规格必须是条目的包名加上本版本号。
 */
export function buildPackages(
  form: PackagesForm,
  version: string,
  npmPackage?: string,
): PackagesResult {
  if (form.kind === "npm") {
    const npm = form.npm.trim();
    const at = npm.lastIndexOf("@");
    const name = at > 0 ? npm.slice(0, at) : "";
    if (
      at <= 0 ||
      npm.slice(at + 1) !== version ||
      !NPM_NAME.test(name) ||
      (npmPackage !== undefined && npmPackage !== "" && name !== npmPackage)
    ) {
      return { ok: false, error: "npmSpec" };
    }
    const integrity = form.integrity.trim();
    if (!INTEGRITY.test(integrity)) return { ok: false, error: "integrity" };
    return { ok: true, value: { npm, integrity } };
  }
  const binary: Record<string, components["schemas"]["AgentBinaryPackage"]> = {};
  for (const platform of BINARY_PLATFORMS) {
    const row = form.binary[platform];
    if (!row || (row.url.trim() === "" && row.sha256.trim() === "" && row.command.trim() === "")) {
      continue;
    }
    const url = row.url.trim();
    const sha256 = row.sha256.trim();
    const command = row.command.trim();
    if (!validHttpsURL(url)) return { ok: false, error: "binaryURL" };
    if (!SHA256.test(sha256)) return { ok: false, error: "sha256" };
    if (!validCommand(command)) return { ok: false, error: "command" };
    binary[platform] = { url, sha256, command };
  }
  if (Object.keys(binary).length === 0) return { ok: false, error: "binaryEmpty" };
  return { ok: true, value: { binary } };
}

/** 版本表中制品列的简短描述。 */
export function describePackages(p: AgentPackages | undefined): string | undefined {
  if (!p) return undefined;
  if (p.npm) return p.npm;
  const platforms = Object.keys(p.binary ?? {}).sort();
  return platforms.length > 0 ? platforms.join(", ") : undefined;
}

/** 租户可以固定的版本：只有已发布的版本（与后端 domain.ValidateTenantAgentChange 一致）。 */
export function pinnableVersions(versions: readonly AgentVersion[] | undefined): AgentVersion[] {
  return (versions ?? []).filter((v) => v.status === "published");
}

/** 租户区 ACP Agent 的提示（agents:tenant.hints.*）；按严重程度只返回一条。 */
export type TenantAgentHint = "noProvider" | "pinnedBlocked" | "noVersion";

export function tenantAgentHint(a: TenantAgent): TenantAgentHint | undefined {
  if (a.kind !== "acp" || !a.enabled) return undefined;
  if (!a.provider_available) return "noProvider";
  if (!a.effective_version) return a.pinned_version ? "pinnedBlocked" : "noVersion";
  return undefined;
}
