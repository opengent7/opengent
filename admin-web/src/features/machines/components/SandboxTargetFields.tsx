import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  type PlatformEntry,
  PlatformEntryField,
} from "~/features/machines/components/PlatformEntryField";
import {
  vercelDefaultEndpoint,
  vercelOptions,
  vercelOptionsValid,
} from "~/features/machines/components/VercelTargetOptions";
import {
  enabledSandboxCapabilities,
  formatLimits,
  hasLimits,
} from "~/features/machines/sandboxCapabilities";

type Driver = components["schemas"]["SandboxDriver"];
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
  sandboxUrlManual: false,
};

export const optionPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$/;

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
  next: Pick<Driver, "driver" | "hosting">,
): Partial<SandboxInput> {
  const nextHosting =
    next.driver === value.driver && next.hosting.includes(value.hosting)
      ? value.hosting
      : (next.hosting[0] ?? "self-hosted");
  const defaults = nextHosting === "saas" ? saasDefaults[next.driver] : undefined;
  return {
    driver: next.driver,
    hosting: nextHosting,
    ...(nextHosting === "saas" || !usesSandboxTrafficUrl(next.driver) ? { sandboxUrl: "" } : {}),
    ...(!supportsSessionCap(next.driver) ? { sessionCap: "" } : {}),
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
  opt: Pick<SandboxPlatformOption, "driver" | "hosting">,
): SandboxInput {
  const defaults = opt.hosting === "saas" ? saasDefaults[opt.driver] : undefined;
  const sameChoice = value.driver === opt.driver && value.hosting === opt.hosting;
  if (sameChoice) return value;
  const keepCustomEndpoint =
    opt.hosting === "self-hosted" &&
    value.hosting === "self-hosted" &&
    value.driver === opt.driver &&
    value.endpoint !== "" &&
    !defaultEndpoints.has(value.endpoint);
  return {
    ...value,
    driver: opt.driver,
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
    sessionCap: supportsSessionCap(opt.driver) ? value.sessionCap : "",
    egressPolicy: opt.driver === "opensandbox" ? value.egressPolicy : "sandbox",
    teamId: opt.driver === "vercel" ? value.teamId : "",
    projectId: opt.driver === "vercel" ? value.projectId : "",
    platformRegion: opt.driver === "vercel" || opt.driver === "daytona" ? value.platformRegion : "",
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

export function usesSandboxTrafficUrl(driver: SandboxInput["driver"]): boolean {
  return driver === "e2b" || driver === "cubesandbox" || driver === "space";
}

export function supportsSessionCap(driver: SandboxInput["driver"]): boolean {
  return driver === "e2b" || driver === "cubesandbox" || driver === "space";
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

export function sandboxInputValid(v: SandboxInput): boolean {
  const n = Number(v.maxConcurrency);
  if (
    v.driver === "" ||
    !sandboxUrlSyntaxValid(v.endpoint) ||
    (v.sandboxUrl !== "" && !sandboxUrlSyntaxValid(v.sandboxUrl)) ||
    !Number.isInteger(n) ||
    n < 1 ||
    n > 10000
  ) {
    return false;
  }
  if (
    usesSandboxTrafficUrl(v.driver) &&
    (!secureOrPrivate(v.endpoint) || !secureOrPrivate(v.sandboxUrl))
  ) {
    return false;
  }
  if (saasOnly(v.driver) && !v.endpoint.startsWith("https://")) return false;
  if (v.driver === "vercel" && !vercelOptionsValid(v)) return false;
  if (v.driver === "daytona" && v.platformRegion !== "" && !optionPattern.test(v.platformRegion)) {
    return false;
  }
  if (supportsSessionCap(v.driver) && !sessionCapValid(v.sessionCap)) {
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
  const n = Number(v.maxConcurrency);
  if (!Number.isInteger(n) || n < 1 || n > 10000) return true;
  if (supportsSessionCap(v.driver) && !sessionCapValid(v.sessionCap)) {
    return true;
  }
  if (
    (v.driver === "vercel" || v.driver === "daytona") &&
    v.platformRegion !== "" &&
    !optionPattern.test(v.platformRegion)
  ) {
    return true;
  }
  if (v.hosting === "saas") {
    if (!sandboxUrlSyntaxValid(v.endpoint)) return true;
    if (saasOnly(v.driver) && !v.endpoint.startsWith("https://")) return true;
    if (usesSandboxTrafficUrl(v.driver) && !secureOrPrivate(v.endpoint)) return true;
  }
  return false;
}

export function sandboxBody(v: SandboxInput): components["schemas"]["SandboxTargetInput"] {
  return {
    driver: v.driver as Driver["driver"],
    hosting: v.hosting,
    endpoint: v.endpoint.trim(),
    ...(usesSandboxTrafficUrl(v.driver) && v.hosting !== "saas" && v.sandboxUrl !== ""
      ? { sandbox_url: v.sandboxUrl.trim() }
      : {}),
    egress_policy: v.driver === "opensandbox" ? v.egressPolicy : "sandbox",
    platform_entry: v.platformEntry,
    max_concurrency: Number(v.maxConcurrency),
    ...(v.driver === "vercel" ? { options: vercelOptions(v) } : {}),
    ...(v.driver === "daytona" && v.platformRegion !== ""
      ? { options: { region: v.platformRegion } }
      : {}),
    ...(supportsSessionCap(v.driver) && v.sessionCap !== ""
      ? { options: { session_cap: v.sessionCap } }
      : {}),
    ...(v.hosting === "saas"
      ? {
          region: v.region.trim(),
          data_processor: v.dataProcessor.trim(),
          acknowledge_data_processing: v.acknowledged,
        }
      : {}),
  };
}

type SandboxTargetFieldsProps = {
  drivers: Driver[];
  value: SandboxInput;
  apiKey: string;
  disabled?: boolean;
  onChange: (v: SandboxInput) => void;
  onApiKeyChange: (key: string) => void;
  onPlatformSelect?: (opt: SandboxPlatformOption) => void;
};

export function SandboxTargetFields({
  drivers,
  value,
  apiKey,
  disabled,
  onChange,
  onApiKeyChange,
  onPlatformSelect,
}: SandboxTargetFieldsProps) {
  const { t, i18n } = useTranslation("machines");
  const options = flattenSandboxOptions(drivers);
  const selectedKey = value.driver ? `${value.driver}:${value.hosting}` : "";
  const selectedOption = options.find((o) => o.key === selectedKey);
  const optionLabel = (opt: SandboxPlatformOption) => {
    const apiDisplayName = opt.meta.display_name?.trim();
    if (apiDisplayName) {
      return opt.meta.hosting.length > 1
        ? `${apiDisplayName} (${t(`sandbox.hostings.${opt.hosting}`)})`
        : apiDisplayName;
    }
    if (i18n.exists(`machines:sandbox.platformChoices.${opt.choiceKey}`)) {
      return t(`sandbox.platformChoices.${opt.choiceKey}` as never);
    }
    const base = i18n.exists(`machines:sandbox.drivers.${opt.driver}`)
      ? t(`sandbox.drivers.${opt.driver}` as never)
      : opt.driver;
    return opt.meta.hosting.length > 1 ? `${base} (${t(`sandbox.hostings.${opt.hosting}`)})` : base;
  };
  const selectedCapabilities = enabledSandboxCapabilities(selectedOption?.meta.capabilities);
  const [editingSaasMeta, setEditingSaasMeta] = useState(
    () =>
      value.hosting === "saas" && (value.region.trim() === "" || value.dataProcessor.trim() === ""),
  );

  const set = (patch: Partial<SandboxInput>) => onChange({ ...value, ...patch });

  const manualTraffic = Boolean(value.sandboxUrlManual);
  const endpointInfo = analyzeSandboxEndpoint(value.driver, value.endpoint);
  const cubeAutoTraffic =
    value.driver === "cubesandbox" &&
    value.hosting === "self-hosted" &&
    !manualTraffic &&
    (!endpointInfo.valid ||
      (endpointInfo.simpleOrigin &&
        (value.sandboxUrl === "" || value.sandboxUrl === endpointInfo.suggestedSandboxUrl)));

  const showTrafficInput =
    usesSandboxTrafficUrl(value.driver) &&
    value.hosting !== "saas" &&
    (value.driver !== "cubesandbox" || !cubeAutoTraffic);

  const plainHttp =
    usesSandboxTrafficUrl(value.driver) &&
    /^https?:\/\/\S+$/.test(value.endpoint) &&
    (!secureOrPrivate(value.endpoint) || !secureOrPrivate(value.sandboxUrl));

  const saasHasMeta = value.region.trim() !== "" && value.dataProcessor.trim() !== "";
  const showSaasMetaInputs = value.hosting === "saas" && (!saasHasMeta || editingSaasMeta);

  function handlePlatformChange(nextKey: string) {
    const opt = options.find((o) => o.key === nextKey);
    if (!opt) return;
    const next = applyPlatformChoice(value, opt);
    setEditingSaasMeta(
      next.hosting === "saas" && (next.region.trim() === "" || next.dataProcessor.trim() === ""),
    );
    onChange(next);
    onPlatformSelect?.(opt);
  }

  function handleEndpointChange(raw: string) {
    const endpoint = raw.trim();
    const info = analyzeSandboxEndpoint(value.driver, endpoint);
    if (value.driver === "cubesandbox" && !manualTraffic) {
      if (info.valid && info.simpleOrigin) {
        set({ endpoint, sandboxUrl: info.suggestedSandboxUrl, sandboxUrlManual: false });
      } else if (info.valid && !info.simpleOrigin) {
        set({ endpoint, sandboxUrl: "", sandboxUrlManual: true });
      } else {
        set({ endpoint, sandboxUrl: "" });
      }
      return;
    }
    if (
      (value.driver === "e2b" || value.driver === "space") &&
      value.hosting === "self-hosted" &&
      !manualTraffic
    ) {
      set({ endpoint, sandboxUrl: info.suggestedSandboxUrl });
      return;
    }
    set({ endpoint });
  }

  return (
    <FieldGroup>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("sandbox.platform")}</FieldLabel>
          <HelpTip content={t("sandbox.driverHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("sandbox.platform")}
          disabled={disabled}
          value={selectedKey ? [selectedKey] : []}
          onValueChange={(v) => {
            if (v[0]) handlePlatformChange(v[0]);
          }}
        >
          {options.map((opt) => (
            <ToggleGroupItem key={opt.key} value={opt.key}>
              {optionLabel(opt)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        {selectedOption && selectedCapabilities.length > 0 ? (
          <div className="flex flex-wrap gap-1 pt-1">
            {selectedCapabilities.map((flag) => (
              <Badge key={flag} variant="secondary">
                {t(`sandbox.capabilities.${flag}`)}
              </Badge>
            ))}
          </div>
        ) : null}
        {selectedOption?.meta.capabilities.hibernate === "stop" ? (
          <FieldDescription>{t("sandbox.hibernateStopHelp")}</FieldDescription>
        ) : null}
        {value.driver === "space" ? (
          <FieldDescription>{t("sandbox.spaceRequirements")}</FieldDescription>
        ) : null}
        {selectedOption && hasLimits(selectedOption.meta.limits) ? (
          <FieldDescription>
            {t("sandbox.driverLimits", { limits: formatLimits(selectedOption.meta.limits) })}
          </FieldDescription>
        ) : null}
      </Field>

      {selectedOption ? (
        <>
          {value.hosting === "self-hosted" ? (
            <Field data-invalid={plainHttp || undefined}>
              <FieldLabel htmlFor="sandbox-endpoint">{t("sandbox.endpoint")}</FieldLabel>
              <Input
                id="sandbox-endpoint"
                className="font-mono"
                maxLength={500}
                disabled={disabled}
                placeholder={sandboxEndpointPlaceholder(value.driver, value.hosting)}
                value={value.endpoint}
                onChange={(e) => handleEndpointChange(e.target.value)}
              />
              {plainHttp ? <FieldError>{t("sandbox.plainHttp")}</FieldError> : null}
              {value.driver === "cubesandbox" && cubeAutoTraffic && endpointInfo.valid ? (
                <div className="flex items-center gap-2 text-xs text-muted-foreground">
                  <span>{t("sandbox.sandboxUrlSameAsApi")}</span>
                  <Button
                    type="button"
                    variant="link"
                    size="sm"
                    className="h-auto p-0 text-xs"
                    disabled={disabled}
                    onClick={() => set({ sandboxUrlManual: true })}
                  >
                    {t("sandbox.sandboxUrlEdit")}
                  </Button>
                </div>
              ) : null}
            </Field>
          ) : null}

          {showTrafficInput ? (
            <Field>
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5">
                  <FieldLabel htmlFor="sandbox-url">{t("sandbox.sandboxUrl")}</FieldLabel>
                  <HelpTip content={t(sandboxUrlHelpKey(value.driver))} />
                </div>
                {endpointInfo.valid &&
                (value.driver !== "cubesandbox" || endpointInfo.simpleOrigin) &&
                value.sandboxUrl !== value.endpoint ? (
                  <Button
                    type="button"
                    variant="link"
                    size="sm"
                    className="h-auto p-0 text-xs"
                    disabled={disabled}
                    onClick={() => {
                      if (value.driver === "cubesandbox" && endpointInfo.simpleOrigin) {
                        set({
                          sandboxUrl: endpointInfo.suggestedSandboxUrl,
                          sandboxUrlManual: false,
                        });
                      } else {
                        set({ sandboxUrl: value.endpoint, sandboxUrlManual: true });
                      }
                    }}
                  >
                    {t("sandbox.sandboxUrlUseSame")}
                  </Button>
                ) : null}
              </div>
              <Input
                id="sandbox-url"
                className="font-mono"
                maxLength={500}
                disabled={disabled}
                placeholder={sandboxUrlPlaceholder(value.driver)}
                value={value.sandboxUrl}
                onChange={(e) => set({ sandboxUrl: e.target.value.trim(), sandboxUrlManual: true })}
              />
            </Field>
          ) : null}

          {value.driver === "vercel" ? (
            <>
              <FieldDescription>{t("sandbox.vercel.requirements")}</FieldDescription>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field>
                  <FieldLabel htmlFor="sandbox-team">{t("sandbox.options.team_id")}</FieldLabel>
                  <Input
                    id="sandbox-team"
                    className="font-mono"
                    placeholder="team_…"
                    disabled={disabled}
                    value={value.teamId}
                    onChange={(e) => set({ teamId: e.target.value.trim() })}
                  />
                </Field>
                <Field>
                  <div className="flex items-center gap-1.5">
                    <FieldLabel htmlFor="sandbox-project">
                      {t("sandbox.options.project_id")}
                    </FieldLabel>
                    <HelpTip content={t("sandbox.options.vercelHelp")} />
                  </div>
                  <Input
                    id="sandbox-project"
                    className="font-mono"
                    placeholder="prj_…"
                    disabled={disabled}
                    value={value.projectId}
                    onChange={(e) => set({ projectId: e.target.value.trim() })}
                  />
                </Field>
              </div>
            </>
          ) : null}

          <Field>
            <FieldLabel htmlFor="sandbox-api-key">
              {value.driver === "vercel" ? t("sandbox.accessToken") : t("sandbox.apiKey")}
            </FieldLabel>
            <Input
              id="sandbox-api-key"
              type="password"
              autoComplete="off"
              disabled={disabled}
              value={apiKey}
              onChange={(e) => onApiKeyChange(e.target.value)}
            />
            <FieldDescription>{t("sandbox.apiKeyHelp")}</FieldDescription>
          </Field>

          {value.hosting === "saas" ? (
            <div className="flex flex-col gap-3 rounded-md border bg-muted/20 p-3">
              {showSaasMetaInputs ? (
                <div className="flex flex-col gap-3">
                  <div className="grid gap-3 sm:grid-cols-2">
                    <Field>
                      <FieldLabel htmlFor="sandbox-region">
                        {t("sandbox.region")}
                        <span className="text-destructive" aria-hidden>
                          {" "}
                          *
                        </span>
                      </FieldLabel>
                      <Input
                        id="sandbox-region"
                        maxLength={100}
                        disabled={disabled}
                        placeholder="us-east"
                        value={value.region}
                        onChange={(e) => {
                          setEditingSaasMeta(true);
                          set({ region: e.target.value, acknowledged: false });
                        }}
                      />
                    </Field>
                    <Field>
                      <FieldLabel htmlFor="sandbox-processor">
                        {t("sandbox.dataProcessor")}
                        <span className="text-destructive" aria-hidden>
                          {" "}
                          *
                        </span>
                      </FieldLabel>
                      <Input
                        id="sandbox-processor"
                        maxLength={200}
                        disabled={disabled}
                        placeholder={
                          saasDefaults[value.driver as Driver["driver"]]?.dataProcessor ?? "E2B"
                        }
                        value={value.dataProcessor}
                        onChange={(e) => {
                          setEditingSaasMeta(true);
                          set({ dataProcessor: e.target.value, acknowledged: false });
                        }}
                      />
                    </Field>
                  </div>
                  {saasHasMeta ? (
                    <div>
                      <Button
                        type="button"
                        variant="link"
                        size="sm"
                        className="h-auto p-0 text-xs"
                        disabled={disabled}
                        onClick={() => setEditingSaasMeta(false)}
                      >
                        {t("sandbox.saasAckDone")}
                      </Button>
                    </div>
                  ) : null}
                </div>
              ) : null}
              <Field orientation="horizontal">
                <Checkbox
                  id="sandbox-ack"
                  checked={value.acknowledged}
                  disabled={disabled || !saasHasMeta}
                  onCheckedChange={(c) => set({ acknowledged: c === true })}
                />
                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                  <FieldLabel htmlFor="sandbox-ack" className="font-normal">
                    {saasHasMeta
                      ? t("sandbox.saasAckSummary", {
                          processor: value.dataProcessor.trim(),
                          region: value.region.trim(),
                        })
                      : t("sandbox.acknowledge")}
                  </FieldLabel>
                  {saasHasMeta && !showSaasMetaInputs ? (
                    <Button
                      type="button"
                      variant="link"
                      size="sm"
                      className="h-auto p-0 text-xs"
                      disabled={disabled}
                      onClick={() => setEditingSaasMeta(true)}
                    >
                      {t("sandbox.saasAckEdit")}
                    </Button>
                  ) : null}
                </div>
              </Field>
            </div>
          ) : null}
        </>
      ) : null}
    </FieldGroup>
  );
}

type SandboxAdvancedFieldsProps = {
  value: SandboxInput;
  relayAvailable: boolean;
  relaySelectable?: boolean;
  disabled?: boolean;
  onChange: (v: SandboxInput) => void;
};

export function SandboxAdvancedFields({
  value,
  relayAvailable,
  relaySelectable,
  disabled,
  onChange,
}: SandboxAdvancedFieldsProps) {
  const { t } = useTranslation("machines");
  if (!value.driver) return null;
  const set = (patch: Partial<SandboxInput>) => onChange({ ...value, ...patch });
  const plainHttp =
    value.hosting === "saas" &&
    usesSandboxTrafficUrl(value.driver) &&
    /^https?:\/\/\S+$/.test(value.endpoint) &&
    !secureOrPrivate(value.endpoint);
  return (
    <FieldGroup>
      {value.hosting === "saas" ? (
        <Field data-invalid={plainHttp || undefined}>
          <FieldLabel htmlFor="sandbox-endpoint-adv">{t("sandbox.endpoint")}</FieldLabel>
          <Input
            id="sandbox-endpoint-adv"
            className="font-mono"
            maxLength={500}
            disabled={disabled}
            placeholder={sandboxEndpointPlaceholder(value.driver, value.hosting)}
            value={value.endpoint}
            onChange={(e) => set({ endpoint: e.target.value.trim() })}
          />
          {plainHttp ? <FieldError>{t("sandbox.plainHttp")}</FieldError> : null}
        </Field>
      ) : null}
      {value.driver === "vercel" ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-platform-region">{t("sandbox.options.region")}</FieldLabel>
            <HelpTip content={t("sandbox.vercel.regionHelp")} />
          </div>
          <Input
            id="sandbox-platform-region"
            className="font-mono"
            placeholder="iad1"
            disabled={disabled}
            value={value.platformRegion}
            onChange={(e) => set({ platformRegion: e.target.value.trim() })}
          />
        </Field>
      ) : null}
      {value.driver === "daytona" ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-platform-region">{t("sandbox.options.region")}</FieldLabel>
            <HelpTip
              content={
                <div className="flex flex-col gap-1.5">
                  <p>{t("sandbox.options.daytonaHelp")}</p>
                  <p>{t("sandbox.options.daytonaRequirements")}</p>
                </div>
              }
            />
          </div>
          <Input
            id="sandbox-platform-region"
            className="font-mono"
            placeholder="us"
            disabled={disabled}
            value={value.platformRegion}
            onChange={(e) => set({ platformRegion: e.target.value.trim() })}
          />
        </Field>
      ) : null}
      {supportsSessionCap(value.driver) ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-session-cap">
              {t("sandbox.options.session_cap")}
            </FieldLabel>
            <HelpTip
              content={t(
                value.hosting === "saas"
                  ? "sandbox.options.sessionCapHelp.saas"
                  : "sandbox.options.sessionCapHelp.selfHosted",
              )}
            />
          </div>
          <Input
            id="sandbox-session-cap"
            className="w-32 font-mono"
            disabled={disabled}
            placeholder={value.hosting === "saas" ? "24h" : "0"}
            value={value.sessionCap}
            onChange={(e) => set({ sessionCap: e.target.value.trim() })}
          />
          {!sessionCapValid(value.sessionCap) ? (
            <FieldError>{t("sandbox.options.sessionCapInvalid")}</FieldError>
          ) : null}
        </Field>
      ) : null}
      {value.driver === "opensandbox" ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("sandbox.egressPolicy")}</FieldLabel>
            <HelpTip content={t(`sandbox.egressPolicyHelp.${value.egressPolicy}`)} />
          </div>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("sandbox.egressPolicy")}
            disabled={disabled}
            value={[value.egressPolicy]}
            onValueChange={(v) => {
              if (v[0] === "sandbox" || v[0] === "cluster") set({ egressPolicy: v[0] });
            }}
          >
            {(["sandbox", "cluster"] as const).map((p) => (
              <ToggleGroupItem key={p} value={p}>
                {t(`sandbox.egressPolicies.${p}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </Field>
      ) : null}
      {relayAvailable ? (
        <PlatformEntryField
          value={value.platformEntry}
          relayAvailable={relayAvailable}
          relaySelectable={relaySelectable}
          disabled={disabled}
          onChange={(platformEntry) => set({ platformEntry })}
        />
      ) : null}
      {(() => {
        const concurrencyNum = Number(value.maxConcurrency);
        const concurrencyInvalid =
          value.maxConcurrency.trim() === "" ||
          !Number.isInteger(concurrencyNum) ||
          concurrencyNum < 1 ||
          concurrencyNum > 10000;
        return (
          <Field data-invalid={concurrencyInvalid}>
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor="sandbox-concurrency">{t("sandbox.concurrency")}</FieldLabel>
              <HelpTip content={t("sandbox.concurrencyHelp")} />
            </div>
            <Input
              id="sandbox-concurrency"
              type="number"
              min={1}
              max={10000}
              disabled={disabled}
              aria-invalid={concurrencyInvalid}
              className="w-32 tabular-nums"
              value={value.maxConcurrency}
              onChange={(e) => set({ maxConcurrency: e.target.value })}
            />
            {concurrencyInvalid ? <FieldError>{t("sandbox.concurrencyInvalid")}</FieldError> : null}
          </Field>
        );
      })()}
    </FieldGroup>
  );
}
