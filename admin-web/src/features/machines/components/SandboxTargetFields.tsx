import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { formatLimits, hasLimits } from "~/features/machines/sandboxCapabilities";
import {
  type PlatformEntry,
  PlatformEntryField,
} from "~/features/machines/components/PlatformEntryField";
import {
  VercelTargetOptions,
  vercelDefaultEndpoint,
  vercelOptions,
  vercelOptionsValid,
} from "~/features/machines/components/VercelTargetOptions";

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
  /** Vercel 的 team / project（M7-1 驱动选项）。 */
  teamId: string;
  projectId: string;
  /** 平台区域（可选）：Daytona 区域、Vercel 区域。 */
  platformRegion: string;
  /** E2B 的单次运行上限（可选，Go 时长如 24h / 90m，0 为不限；为空时按托管方式，第 136 项）。 */
  sessionCap: string;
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
};

/** 驱动选项值允许的字符（与服务端一致：1–100 个字母、数字、_ . -）。 */
export const optionPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$/;

/** E2B 单次运行上限的写法：0，或小时 / 分钟（24h、90m、1h30m）。范围与"长于重启窗口"由服务端校验。 */
export const sessionCapPattern = /^(0|\d+h(\d+m)?|\d+m)$/;

/** SaaS 驱动的平台 API 默认地址与数据处理方（选择驱动或切换到 SaaS 时自动填入或替换上一个驱动的默认值，管理员可以修改）。 */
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

/** 切换驱动时把仍处于空白或旧驱动默认值的字段更新为新驱动默认值，避免例如 Daytona 的默认地址残留到 E2B。 */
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
    ...(nextHosting === "saas" ? { sandboxUrl: "" } : {}),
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

/** 只能 SaaS 托管、且只接受 https 的驱动。 */
function saasOnly(driver: SandboxInput["driver"]): boolean {
  return driver === "vercel" || driver === "daytona";
}

/** E2B 平台的地址只允许 https，或私有 / 回环 IPv4 上的 http（与服务端一致；E2B Embed 只提供 HTTP）。 */
export function secureOrPrivate(raw: string): boolean {
  if (raw === "") return true;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return false;
  }
  if (u.protocol === "https:") return true;
  return /^(10\.|127\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)\d{1,3}\.\d{1,3}(\.\d{1,3})?$/.test(
    u.hostname,
  );
}

/** 沙箱配置是否可以提交（与服务端的校验一致，需求文档 §8.8.3、§8.8.4）。 */
export function sandboxInputValid(v: SandboxInput): boolean {
  const n = Number(v.maxConcurrency);
  if (
    v.driver === "" ||
    !/^https?:\/\/\S+$/.test(v.endpoint) ||
    v.endpoint.length > 500 ||
    (v.sandboxUrl !== "" && !/^https?:\/\/\S+$/.test(v.sandboxUrl)) ||
    v.sandboxUrl.length > 500 ||
    !Number.isInteger(n) ||
    n < 1 ||
    n > 10000
  ) {
    return false;
  }
  if (v.driver === "e2b" && (!secureOrPrivate(v.endpoint) || !secureOrPrivate(v.sandboxUrl))) {
    return false;
  }
  if (saasOnly(v.driver) && !v.endpoint.startsWith("https://")) return false;
  if (v.driver === "vercel" && !vercelOptionsValid(v)) return false;
  if (v.driver === "daytona" && v.platformRegion !== "" && !optionPattern.test(v.platformRegion)) {
    return false;
  }
  if (v.driver === "e2b" && v.sessionCap !== "" && !sessionCapPattern.test(v.sessionCap)) {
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

/** 转换为创建请求中的 sandbox 配置。 */
export function sandboxBody(v: SandboxInput): components["schemas"]["SandboxTargetInput"] {
  return {
    driver: v.driver as Driver["driver"],
    hosting: v.hosting,
    endpoint: v.endpoint.trim(),
    ...(v.driver === "e2b" && v.sandboxUrl !== "" ? { sandbox_url: v.sandboxUrl } : {}),
    egress_policy: v.driver === "opensandbox" ? v.egressPolicy : "sandbox",
    platform_entry: v.platformEntry,
    max_concurrency: Number(v.maxConcurrency),
    ...(v.driver === "vercel" ? { options: vercelOptions(v) } : {}),
    ...(v.driver === "daytona" && v.platformRegion !== ""
      ? { options: { region: v.platformRegion } }
      : {}),
    ...(v.driver === "e2b" && v.sessionCap !== ""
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
  /** 部署是否配置了公网中继（D-080）。 */
  relayAvailable: boolean;
  /** 当前用户能否选择中继（中继设置 platform_entry_chooser）；省略时同 relayAvailable。 */
  relaySelectable?: boolean;
  value: SandboxInput;
  onChange: (v: SandboxInput) => void;
};

/** 接入向导中的沙箱平台配置：驱动、托管方式、Endpoint、并发限额；SaaS 需要标注地域与数据处理方并确认。 */
export function SandboxTargetFields({
  drivers,
  relayAvailable,
  relaySelectable,
  value,
  onChange,
}: SandboxTargetFieldsProps) {
  const { t } = useTranslation("machines");
  const driver = drivers.find((d) => d.driver === value.driver);
  const set = (patch: Partial<SandboxInput>) => onChange({ ...value, ...patch });
  const plainHttp =
    value.driver === "e2b" &&
    /^https?:\/\/\S+$/.test(value.endpoint) &&
    (!secureOrPrivate(value.endpoint) || !secureOrPrivate(value.sandboxUrl));
  return (
    <FieldGroup>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel>{t("sandbox.driver")}</FieldLabel>
          <HelpTip content={t("sandbox.driverHelp")} />
        </div>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("sandbox.driver")}
          value={value.driver ? [value.driver] : []}
          onValueChange={(v) => {
            const next = drivers.find((d) => d.driver === v[0]);
            if (next) set(applyDriverSwitch(value, next));
          }}
        >
          {drivers.map((d) => (
            <ToggleGroupItem key={d.driver} value={d.driver}>
              {t(`sandbox.drivers.${d.driver}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        {driver?.capabilities.hibernate === "stop" ? (
          <FieldDescription>{t("sandbox.hibernateStopHelp")}</FieldDescription>
        ) : null}
        {driver && hasLimits(driver.limits) ? (
          <FieldDescription>
            {t("sandbox.driverLimits", { limits: formatLimits(driver.limits) })}
          </FieldDescription>
        ) : null}
      </Field>
      {driver && driver.hosting.length > 1 ? (
        <Field>
          <FieldLabel>{t("sandbox.hosting")}</FieldLabel>
          <ToggleGroup
            variant="outline"
            size="sm"
            aria-label={t("sandbox.hosting")}
            value={[value.hosting]}
            onValueChange={(v) => {
              if (v[0] === "self-hosted" || v[0] === "saas") {
                const defaults =
                  v[0] === "saas" ? saasDefaults[value.driver as Driver["driver"]] : undefined;
                set({
                  hosting: v[0],
                  ...(v[0] === "saas" ? { sandboxUrl: "" } : {}),
                  ...(defaults
                    ? {
                        endpoint: value.endpoint || defaults.endpoint,
                        dataProcessor: value.dataProcessor || defaults.dataProcessor,
                        region: value.region || defaults.region || "",
                      }
                    : {}),
                });
              }
            }}
          >
            {driver.hosting.map((h) => (
              <ToggleGroupItem key={h} value={h}>
                {t(`sandbox.hostings.${h}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </Field>
      ) : driver && value.driver === "e2b" && !driver.hosting.includes("saas") ? (
        <FieldDescription>{t("sandbox.saasPlanDisabled")}</FieldDescription>
      ) : null}
      <Field>
        <FieldLabel htmlFor="sandbox-endpoint">{t("sandbox.endpoint")}</FieldLabel>
        <Input
          id="sandbox-endpoint"
          className="font-mono"
          maxLength={500}
          placeholder={
            (value.hosting === "saas"
              ? saasDefaults[value.driver as Driver["driver"]]?.endpoint
              : undefined) ?? "http://10.0.0.5:8090"
          }
          value={value.endpoint}
          onChange={(e) => set({ endpoint: e.target.value.trim() })}
        />
        {plainHttp ? <FieldError>{t("sandbox.plainHttp")}</FieldError> : null}
      </Field>
      {value.driver === "e2b" && value.hosting !== "saas" ? (
        <Field>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="sandbox-url">{t("sandbox.sandboxUrl")}</FieldLabel>
            <HelpTip content={t("sandbox.sandboxUrlHelp")} />
          </div>
          <Input
            id="sandbox-url"
            className="font-mono"
            maxLength={500}
            placeholder="http://10.0.0.5:3002"
            value={value.sandboxUrl}
            onChange={(e) => set({ sandboxUrl: e.target.value.trim() })}
          />
        </Field>
      ) : null}
      {value.driver === "e2b" ? (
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
            placeholder={value.hosting === "saas" ? "24h" : "0"}
            value={value.sessionCap}
            onChange={(e) => set({ sessionCap: e.target.value.trim() })}
          />
          {value.sessionCap !== "" && !sessionCapPattern.test(value.sessionCap) ? (
            <FieldError>{t("sandbox.options.sessionCapInvalid")}</FieldError>
          ) : null}
        </Field>
      ) : null}
      {value.driver === "vercel" ? <VercelTargetOptions value={value} onChange={set} /> : null}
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
            value={value.platformRegion}
            onChange={(e) => set({ platformRegion: e.target.value.trim() })}
          />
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
      <PlatformEntryField
        value={value.platformEntry}
        relayAvailable={relayAvailable}
        relaySelectable={relaySelectable}
        onChange={(platformEntry) => set({ platformEntry })}
      />
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="sandbox-concurrency">{t("sandbox.concurrency")}</FieldLabel>
          <HelpTip content={t("sandbox.concurrencyHelp")} />
        </div>
        <Input
          id="sandbox-concurrency"
          type="number"
          min={1}
          max={10000}
          className="w-32 tabular-nums"
          value={value.maxConcurrency}
          onChange={(e) => set({ maxConcurrency: e.target.value })}
        />
      </Field>
      {value.hosting === "saas" ? (
        <>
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
              placeholder="us-east"
              value={value.region}
              onChange={(e) => set({ region: e.target.value })}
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
              placeholder={saasDefaults[value.driver as Driver["driver"]]?.dataProcessor ?? "E2B"}
              value={value.dataProcessor}
              onChange={(e) => set({ dataProcessor: e.target.value })}
            />
          </Field>
          <Field orientation="horizontal">
            <Checkbox
              id="sandbox-ack"
              checked={value.acknowledged}
              onCheckedChange={(c) => set({ acknowledged: c === true })}
            />
            <FieldLabel htmlFor="sandbox-ack" className="font-normal">
              {t("sandbox.acknowledge")}
            </FieldLabel>
          </Field>
          {value.region.trim() === "" ||
          value.dataProcessor.trim() === "" ||
          !value.acknowledged ? (
            <FieldDescription>{t("sandbox.saasRequiredHint")}</FieldDescription>
          ) : null}
        </>
      ) : null}
    </FieldGroup>
  );
}
