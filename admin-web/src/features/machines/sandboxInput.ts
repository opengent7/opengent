import type { components } from "@opengent/sdk";

import { isBuiltinDriver } from "~/features/machines/api";
import type { PlatformEntry } from "~/features/machines/components/PlatformEntryField";
import { sameConfigurationSchema } from "~/features/machines/sandboxCapabilities";

export function usesSandboxTrafficUrl(driver: string): boolean {
  return driver === "e2b" || driver === "cubesandbox" || driver === "space";
}

export function supportsSessionCap(driver: string): boolean {
  return driver === "e2b" || driver === "cubesandbox" || driver === "space";
}

export type Driver = components["schemas"]["SandboxDriver"];
export type OptionSpec = components["schemas"]["SandboxDriverOption"];

export type SandboxInput = {
  driver: Driver["driver"] | "";
  hosting: "self-hosted" | "saas";
  endpoint: string;
  sandboxUrl: string;
  egressPolicy: "sandbox" | "cluster";
  platformEntry: PlatformEntry;
  maxConcurrency: string;
  region: string;
  dataProcessor: string;
  acknowledged: boolean;
  teamId: string;
  projectId: string;
  platformRegion: string;
  sessionCap: string;
  schema?: Driver["configuration_schema"];
  extraOptions: Record<string, string>;
  sandboxUrlManual?: boolean;
};

export const emptySandboxInput: SandboxInput = {
  driver: "",
  hosting: "self-hosted",
  endpoint: "",
  sandboxUrl: "",
  egressPolicy: "sandbox",
  platformEntry: "direct",
  maxConcurrency: "5",
  region: "",
  dataProcessor: "",
  acknowledged: false,
  teamId: "",
  projectId: "",
  platformRegion: "",
  sessionCap: "",
  extraOptions: {},
  sandboxUrlManual: false,
};

export function isSandboxInputDirty(v: SandboxInput): boolean {
  if (v === emptySandboxInput) return false;
  if (
    v.driver !== emptySandboxInput.driver ||
    v.hosting !== emptySandboxInput.hosting ||
    v.endpoint !== emptySandboxInput.endpoint ||
    v.sandboxUrl !== emptySandboxInput.sandboxUrl ||
    v.egressPolicy !== emptySandboxInput.egressPolicy ||
    v.platformEntry !== emptySandboxInput.platformEntry ||
    v.maxConcurrency !== emptySandboxInput.maxConcurrency ||
    v.region !== emptySandboxInput.region ||
    v.dataProcessor !== emptySandboxInput.dataProcessor ||
    v.acknowledged !== emptySandboxInput.acknowledged ||
    v.teamId !== emptySandboxInput.teamId ||
    v.projectId !== emptySandboxInput.projectId ||
    v.platformRegion !== emptySandboxInput.platformRegion ||
    v.sessionCap !== emptySandboxInput.sessionCap ||
    Boolean(v.sandboxUrlManual) !== Boolean(emptySandboxInput.sandboxUrlManual) ||
    !sameConfigurationSchema(v.schema, emptySandboxInput.schema)
  ) {
    return true;
  }
  return Object.keys(v.extraOptions).length > 0;
}

export const vercelDefaultEndpoint = "https://api.vercel.com";

export const optionPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$/;

export type VercelOptionsInput = {
  teamId: string;
  projectId: string;
  platformRegion: string;
};

export function vercelOptionsValid(v: VercelOptionsInput): boolean {
  return (
    optionPattern.test(v.teamId) &&
    optionPattern.test(v.projectId) &&
    (v.platformRegion === "" || optionPattern.test(v.platformRegion))
  );
}

export function vercelOptions(v: VercelOptionsInput): Record<string, string> {
  return {
    team_id: v.teamId,
    project_id: v.projectId,
    ...(v.platformRegion !== "" ? { region: v.platformRegion } : {}),
  };
}

export const sessionCapPattern = /^(0|\d+h(\d+m)?|\d+m)$/;

const MAX_SESSION_CAP_MINUTES = 720 * 60;

export function sessionCapValid(v: string): boolean {
  if (v === "" || v === "0") return true;
  if (!sessionCapPattern.test(v)) return false;
  const match = /^(?:(\d+)h)?(?:(\d+)m)?$/.exec(v);
  if (!match) return false;
  const hours = match[1] ? Number(match[1]) : 0;
  const minutes = match[2] ? Number(match[2]) : 0;
  const total = hours * 60 + minutes;
  return total >= 1 && total <= MAX_SESSION_CAP_MINUTES;
}

export const saasDefaults: Partial<
  Record<Driver["driver"], { endpoint: string; dataProcessor: string; region?: string }>
> = {
  e2b: { endpoint: "https://api.e2b.app", dataProcessor: "E2B", region: "us-east" },
  daytona: { endpoint: "https://app.daytona.io/api", dataProcessor: "Daytona Platforms Inc." },
  vercel: { endpoint: vercelDefaultEndpoint, dataProcessor: "Vercel Inc." },
};

const defaultEndpoints = new Set(
  Object.values(saasDefaults)
    .map((d) => d?.endpoint)
    .filter((x): x is string => Boolean(x)),
);

const defaultProcessors = new Set(
  Object.values(saasDefaults)
    .map((d) => d?.dataProcessor)
    .filter((x): x is string => Boolean(x)),
);

const defaultRegions = new Set(
  Object.values(saasDefaults)
    .map((d) => d?.region)
    .filter((x): x is string => Boolean(x)),
);

export type SandboxPlatformOption = {
  key: string;
  driver: Driver["driver"];
  hosting: "self-hosted" | "saas";
  choiceKey: string;
  meta: Driver;
};

function choiceKeyFor(driver: Driver["driver"], hosting: "self-hosted" | "saas"): string {
  return `${driver}_${hosting === "self-hosted" ? "self_hosted" : "saas"}`;
}

export function flattenSandboxOptions(drivers: Driver[]): SandboxPlatformOption[] {
  const out: SandboxPlatformOption[] = [];
  for (const d of drivers) {
    const hostings = [...d.hosting].sort((a, b) => (a === b ? 0 : a === "saas" ? -1 : 1));
    for (const hosting of hostings) {
      out.push({
        key: `${d.driver}:${hosting}`,
        driver: d.driver,
        hosting,
        choiceKey: choiceKeyFor(d.driver, hosting),
        meta: d,
      });
    }
  }
  return out;
}

export function applyDriverSwitch(
  value: SandboxInput,
  next: Pick<Driver, "driver" | "hosting" | "configuration_schema">,
): Partial<SandboxInput> {
  const nextHosting =
    next.driver === value.driver && next.hosting.includes(value.hosting)
      ? value.hosting
      : (next.hosting[0] ?? "self-hosted");
  const defaults = nextHosting === "saas" ? saasDefaults[next.driver] : undefined;
  const usesTrafficUrl =
    next.configuration_schema?.uses_traffic_url ?? usesSandboxTrafficUrl(next.driver);
  const supportsCap =
    next.configuration_schema?.supports_session_cap ?? supportsSessionCap(next.driver);
  return {
    driver: next.driver,
    schema: next.configuration_schema,
    ...(next.driver !== value.driver
      ? {
          teamId: "",
          projectId: "",
          platformRegion: "",
          sessionCap: "",
          egressPolicy: "sandbox" as const,
        }
      : {}),
    hosting: nextHosting,
    ...(nextHosting === "saas" || !usesTrafficUrl ? { sandboxUrl: "" } : {}),
    ...(!supportsCap ? { sessionCap: "" } : {}),
    ...(next.driver !== value.driver ? { extraOptions: {} } : {}),
    ...(value.endpoint === "" || defaultEndpoints.has(value.endpoint)
      ? { endpoint: defaults?.endpoint ?? "" }
      : {}),
    ...(value.dataProcessor === "" || defaultProcessors.has(value.dataProcessor)
      ? { dataProcessor: defaults?.dataProcessor ?? "" }
      : {}),
    ...(value.region === "" || defaultRegions.has(value.region)
      ? { region: defaults?.region ?? "" }
      : {}),
  };
}

export function applyPlatformChoice(
  value: SandboxInput,
  opt: Pick<SandboxPlatformOption, "driver" | "hosting"> &
    Partial<Pick<SandboxPlatformOption, "meta">>,
): SandboxInput {
  const defaults = opt.hosting === "saas" ? saasDefaults[opt.driver] : undefined;
  const sameChoice = value.driver === opt.driver && value.hosting === opt.hosting;
  if (sameChoice && sameConfigurationSchema(value.schema, opt.meta?.configuration_schema)) {
    return value;
  }
  const keepCustomEndpoint =
    opt.hosting === "self-hosted" &&
    value.hosting === "self-hosted" &&
    value.driver === opt.driver &&
    value.endpoint !== "" &&
    !defaultEndpoints.has(value.endpoint);
  return {
    ...value,
    driver: opt.driver,
    schema: opt.meta?.configuration_schema,
    hosting: opt.hosting,
    endpoint:
      opt.hosting === "saas"
        ? (defaults?.endpoint ?? "")
        : keepCustomEndpoint
          ? value.endpoint
          : "",
    sandboxUrl: "",
    sandboxUrlManual: false,
    region: opt.hosting === "saas" ? (defaults?.region ?? "") : "",
    dataProcessor: opt.hosting === "saas" ? (defaults?.dataProcessor ?? "") : "",
    acknowledged: false,
    sessionCap: "",
    egressPolicy: opt.driver === "opensandbox" ? value.egressPolicy : "sandbox",
    teamId: opt.driver === "vercel" ? value.teamId : "",
    projectId: opt.driver === "vercel" ? value.projectId : "",
    platformRegion: "",
    extraOptions: {},
  };
}

export function analyzeSandboxEndpoint(
  driver: SandboxInput["driver"],
  endpoint: string,
): { valid: boolean; simpleOrigin: boolean; suggestedSandboxUrl: string } {
  if (!/^https?:\/\/\S+$/.test(endpoint)) {
    return { valid: false, simpleOrigin: false, suggestedSandboxUrl: "" };
  }
  let u: URL;
  try {
    u = new URL(endpoint);
  } catch {
    return { valid: false, simpleOrigin: false, suggestedSandboxUrl: "" };
  }
  const simpleOrigin =
    (u.pathname === "" || u.pathname === "/") && u.search === "" && u.hash === "";
  if (driver === "cubesandbox") {
    return {
      valid: true,
      simpleOrigin,
      suggestedSandboxUrl: simpleOrigin ? endpoint.replace(/\/+$/, "") : "",
    };
  }
  if (driver === "e2b" && u.port === "3000") {
    return {
      valid: true,
      simpleOrigin,
      suggestedSandboxUrl: `${u.protocol}//${u.hostname}:3002`,
    };
  }
  if (driver === "space" && u.port === "8080") {
    return {
      valid: true,
      simpleOrigin,
      suggestedSandboxUrl: `${u.protocol}//${u.hostname}:8090`,
    };
  }
  return { valid: true, simpleOrigin, suggestedSandboxUrl: "" };
}

export function suggestSandboxName(
  driver: SandboxInput["driver"],
  hosting: SandboxInput["hosting"],
  existingNames: readonly string[],
): string {
  if (!driver) return "";
  const base = driver === "e2b" && hosting === "saas" ? "e2b-cloud" : driver;
  const taken = new Set(existingNames.map((n) => n.trim().toLowerCase()));
  if (!taken.has(base)) return base;
  for (let i = 2; i < 1000; i += 1) {
    const candidate = `${base}-${i}`;
    if (!taken.has(candidate)) return candidate;
  }
  return base;
}

function saasOnly(driver: SandboxInput["driver"]): boolean {
  return driver === "vercel" || driver === "daytona";
}

export function sandboxEndpointPlaceholder(
  driver: SandboxInput["driver"],
  hosting: SandboxInput["hosting"],
): string {
  if (hosting === "saas") {
    return saasDefaults[driver as Driver["driver"]]?.endpoint ?? "https://api.example.com";
  }
  switch (driver) {
    case "e2b":
      return "http://10.0.0.5:3000";
    case "cubesandbox":
      return "http://10.0.0.5:80";
    case "space":
      return "http://10.0.0.5:8080";
    default:
      return "http://10.0.0.5:8090";
  }
}

export function sandboxUrlPlaceholder(driver: SandboxInput["driver"]): string {
  switch (driver) {
    case "cubesandbox":
      return "http://10.0.0.5:80";
    case "space":
      return "http://10.0.0.5:8090";
    default:
      return "http://10.0.0.5:3002";
  }
}

export function sandboxUrlHelpKey(driver: SandboxInput["driver"]) {
  switch (driver) {
    case "cubesandbox":
      return "sandbox.sandboxUrlHelpByDriver.cubesandbox" as const;
    case "space":
      return "sandbox.sandboxUrlHelpByDriver.space" as const;
    default:
      return "sandbox.sandboxUrlHelpByDriver.e2b" as const;
  }
}

function sandboxUrlSyntaxValid(raw: string): boolean {
  if (!/^https?:\/\/\S+$/.test(raw) || raw.length > 500) return false;
  if (raw.includes("?") || raw.includes("#")) return false;
  try {
    const u = new URL(raw);
    return (
      (u.protocol === "http:" || u.protocol === "https:") &&
      u.hostname !== "" &&
      u.username === "" &&
      u.password === "" &&
      u.search === "" &&
      u.hash === ""
    );
  } catch {
    return false;
  }
}

function isPrivateOrLoopbackIPv4(host: string): boolean {
  const parts = host.split(".");
  if (parts.length !== 4) return false;
  const nums = parts.map((p) => (/^\d{1,3}$/.test(p) ? Number(p) : -1));
  if (nums.some((n) => n < 0 || n > 255)) return false;
  const [a, b] = nums;
  if (a === undefined || b === undefined) return false;
  return a === 10 || a === 127 || (a === 192 && b === 168) || (a === 172 && b >= 16 && b <= 31);
}

function isPrivateOrLoopbackIPv6(host: string): boolean {
  const bare = host.replace(/^\[|\]$/g, "").toLowerCase();
  if (!bare.includes(":")) return false;
  if (bare === "::1" || bare === "0:0:0:0:0:0:0:1") return true;
  return /^(fc|fd)[0-9a-f]{2}:/.test(bare);
}

export function secureOrPrivate(raw: string): boolean {
  if (raw === "") return true;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return false;
  }
  if (u.protocol === "https:") return true;
  return isPrivateOrLoopbackIPv4(u.hostname) || isPrivateOrLoopbackIPv6(u.hostname);
}

const optionFields = {
  team_id: "teamId",
  project_id: "projectId",
  region: "platformRegion",
  session_cap: "sessionCap",
} as const;

export function optionField(spec: OptionSpec) {
  if (spec.storage === "options" && Object.hasOwn(optionFields, spec.key)) {
    return optionFields[spec.key as keyof typeof optionFields];
  }
}

export function optionValue(v: SandboxInput, spec: OptionSpec) {
  const field = optionField(spec);
  return field
    ? v[field]
    : Object.hasOwn(v.extraOptions, spec.key)
      ? v.extraOptions[spec.key]!
      : "";
}

export function optionValid(spec: OptionSpec, raw: string) {
  if (!raw) return !spec.required;
  if (!raw.trim() || /\p{Cc}/u.test(raw) || [...raw].length > Math.min(100, spec.max_length)) {
    return false;
  }
  if (spec.format === "identifier") return optionPattern.test(raw);
  if (spec.format === "duration") return sessionCapValid(raw);
  return spec.format === "text";
}

export function sandboxOptions(v: SandboxInput, editing = false) {
  const options: components["schemas"]["SandboxTargetOptions"] = {};
  const extra: Record<string, string> = {};
  if (v.schema) {
    for (const spec of v.schema.option_specs) {
      const raw = optionValue(v, spec);
      if (
        spec.storage === "extra_options" &&
        (raw || (editing && Object.hasOwn(v.extraOptions, spec.key)))
      ) {
        extra[spec.key] = raw;
      }
      if (optionField(spec) && raw) Object.assign(options, { [spec.key]: raw });
    }
  } else if (v.driver === "vercel") {
    Object.assign(options, vercelOptions(v));
  } else if (v.driver === "daytona" && v.platformRegion) {
    options.region = v.platformRegion;
  }
  if ((v.schema?.supports_session_cap ?? supportsSessionCap(v.driver)) && v.sessionCap) {
    options.session_cap = v.sessionCap;
  }
  return {
    ...(editing || Object.keys(options).length ? { options } : {}),
    ...(Object.keys(extra).length ? { extra_options: extra } : {}),
  };
}

export function sandboxTransportError(v: SandboxInput) {
  const builtin = isBuiltinDriver(v.driver);
  if (!builtin && !v.schema) return "sandbox.schemaUnavailable";
  const httpsOnly = !builtin || (v.schema?.saas_requires_https ?? saasOnly(v.driver));
  if (v.hosting === "saas" && httpsOnly) {
    return v.endpoint.startsWith("https://") ? null : "sandbox.httpsOnly";
  }
  if (v.schema?.private_http_allowed ?? usesSandboxTrafficUrl(v.driver)) {
    return secureOrPrivate(v.endpoint) && secureOrPrivate(v.sandboxUrl)
      ? null
      : "sandbox.plainHttp";
  }
  if (
    !builtin &&
    (!v.endpoint.startsWith("https://") || (v.sandboxUrl && !v.sandboxUrl.startsWith("https://")))
  ) {
    return "sandbox.httpsOnly";
  }
  return null;
}

export function sandboxTransportValid(v: SandboxInput) {
  return sandboxTransportError(v) === null;
}

export function maxConcurrencyValid(raw: string): boolean {
  const n = Number(raw);
  return raw.trim() !== "" && Number.isInteger(n) && n >= 1 && n <= 10000;
}

export function sandboxInputValid(v: SandboxInput, driver?: Driver): boolean {
  if (
    v.driver === "" ||
    !sandboxUrlSyntaxValid(v.endpoint) ||
    (v.sandboxUrl !== "" && !sandboxUrlSyntaxValid(v.sandboxUrl)) ||
    !maxConcurrencyValid(v.maxConcurrency)
  ) {
    return false;
  }
  if (!sandboxTransportValid(v)) return false;
  if (driver && driver.driver !== v.driver) return false;
  if (v.schema?.option_specs.some((spec) => !optionValid(spec, optionValue(v, spec)))) return false;
  if (v.driver === "vercel" && !vercelOptionsValid(v)) return false;
  if (v.driver === "daytona" && v.platformRegion !== "" && !optionPattern.test(v.platformRegion)) {
    return false;
  }
  if (
    (v.schema?.supports_session_cap ?? supportsSessionCap(v.driver)) &&
    !sessionCapValid(v.sessionCap)
  ) {
    return false;
  }
  return (
    v.hosting !== "saas" ||
    (v.region.trim() !== "" &&
      v.region.trim().length <= 100 &&
      v.dataProcessor.trim() !== "" &&
      v.dataProcessor.trim().length <= 200 &&
      v.acknowledged)
  );
}

export function sandboxAdvancedHasErrors(v: SandboxInput): boolean {
  if (v.driver === "") return false;
  if (!maxConcurrencyValid(v.maxConcurrency)) return true;
  if (
    (v.schema?.supports_session_cap ?? supportsSessionCap(v.driver)) &&
    !sessionCapValid(v.sessionCap)
  ) {
    return true;
  }
  if (
    (v.driver === "vercel" || v.driver === "daytona") &&
    v.platformRegion !== "" &&
    !optionPattern.test(v.platformRegion)
  ) {
    return true;
  }
  return v.hosting === "saas" && (!sandboxUrlSyntaxValid(v.endpoint) || !sandboxTransportValid(v));
}

export function sandboxBody(v: SandboxInput): components["schemas"]["SandboxTargetInput"] {
  return {
    driver: v.driver as Driver["driver"],
    hosting: v.hosting,
    endpoint: v.endpoint.trim(),
    ...((v.schema?.uses_traffic_url ?? usesSandboxTrafficUrl(v.driver)) &&
    v.hosting !== "saas" &&
    v.sandboxUrl !== ""
      ? { sandbox_url: v.sandboxUrl.trim() }
      : {}),
    egress_policy:
      (v.schema?.allows_cluster_egress ?? v.driver === "opensandbox") && v.hosting === "self-hosted"
        ? v.egressPolicy
        : "sandbox",
    platform_entry: v.platformEntry,
    max_concurrency: Number(v.maxConcurrency),
    ...sandboxOptions(v),
    ...(v.hosting === "saas"
      ? {
          region: v.region.trim(),
          data_processor: v.dataProcessor.trim(),
          acknowledge_data_processing: v.acknowledged,
        }
      : {}),
  };
}
