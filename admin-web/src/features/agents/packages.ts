import type { components } from "@opengent/sdk";

type AgentPackages = components["schemas"]["AgentPackages"];
type AgentVersion = components["schemas"]["AgentVersion"];
type TenantAgent = components["schemas"]["TenantAgent"];

export const BINARY_PLATFORMS = ["linux-x64", "linux-arm64"] as const;
export type BinaryPlatform = (typeof BINARY_PLATFORMS)[number];

export type BinaryRow = {
  url: string;
  sha256?: string;
  sha512?: string;
  checksum?: string;
  command: string;
};

export type PackagesForm =
  | { kind: "npm"; npm: string; integrity: string }
  | { kind: "binary"; binary: Partial<Record<BinaryPlatform, BinaryRow>> };

export type PackagesError =
  | "npmSpec"
  | "integrity"
  | "binaryEmpty"
  | "binaryURL"
  | "sha256"
  | "sha512"
  | "checksum"
  | "command";

export type PackagesResult =
  | { ok: true; value: AgentPackages }
  | { ok: false; error: PackagesError };

const NPM_NAME = /^(@[a-z0-9][a-z0-9._-]*\/)?[a-z0-9][a-z0-9._-]*$/;
const INTEGRITY = /^sha512-[A-Za-z0-9+/]{86}==$/;
const SHA256 = /^[0-9a-f]{64}$/;
const SHA512 = /^[0-9a-f]{128}$/;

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
    if (!row) continue;
    const url = row.url.trim();
    const rawSha256 = (row.sha256 ?? "").trim();
    const rawSha512 = (row.sha512 ?? "").trim();
    const rawChecksum = (row.checksum ?? "").trim();
    const command = row.command.trim();
    if (
      url === "" &&
      rawSha256 === "" &&
      rawSha512 === "" &&
      rawChecksum === "" &&
      command === ""
    ) {
      continue;
    }
    if (!validHttpsURL(url)) return { ok: false, error: "binaryURL" };
    let sha256 = rawSha256;
    let sha512 = rawSha512;
    if (rawChecksum !== "") {
      if (SHA256.test(rawChecksum)) {
        sha256 = rawChecksum;
      } else if (SHA512.test(rawChecksum)) {
        sha512 = rawChecksum;
      } else {
        return { ok: false, error: "checksum" };
      }
    } else {
      if (sha256 !== "" && !SHA256.test(sha256)) return { ok: false, error: "sha256" };
      if (sha512 !== "" && !SHA512.test(sha512)) return { ok: false, error: "sha512" };
      if (sha256 === "" && sha512 === "") {
        return { ok: false, error: "checksum" in row ? "checksum" : "sha256" };
      }
    }
    if (!validCommand(command)) return { ok: false, error: "command" };
    binary[platform] = {
      url,
      ...(sha256 ? { sha256 } : {}),
      ...(sha512 ? { sha512 } : {}),
      command,
    };
  }
  if (Object.keys(binary).length === 0) return { ok: false, error: "binaryEmpty" };
  return { ok: true, value: { binary } };
}

export function describePackages(p: AgentPackages | undefined): string | undefined {
  if (!p) return undefined;
  if (p.npm) return p.npm;
  const platforms = Object.keys(p.binary ?? {}).sort();
  return platforms.length > 0 ? platforms.join(", ") : undefined;
}

export function pinnableVersions(versions: readonly AgentVersion[] | undefined): AgentVersion[] {
  return (versions ?? []).filter((v) => v.status === "published");
}

export type TenantAgentHint = "noProvider" | "pinnedBlocked" | "noVersion";

export function tenantAgentHint(a: TenantAgent): TenantAgentHint | undefined {
  if (a.kind !== "acp" || !a.enabled) return undefined;
  if (!a.provider_available) return "noProvider";
  if (!a.effective_version) return a.pinned_version ? "pinnedBlocked" : "noVersion";
  return undefined;
}
