import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  type PlatformEntry,
  PlatformEntryField,
} from "~/features/machines/components/PlatformEntryField";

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
};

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
    (v.sandboxUrl !== "" && !/^https?:\/\/\S+$/.test(v.sandboxUrl)) ||
    !Number.isInteger(n) ||
    n < 1 ||
    n > 10000
  ) {
    return false;
  }
  if (v.driver === "e2b" && (!secureOrPrivate(v.endpoint) || !secureOrPrivate(v.sandboxUrl))) {
    return false;
  }
  return (
    v.hosting !== "saas" ||
    (v.region.trim() !== "" && v.dataProcessor.trim() !== "" && v.acknowledged)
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
  value: SandboxInput;
  onChange: (v: SandboxInput) => void;
};

/** 接入向导中的沙箱平台配置：驱动、托管方式、Endpoint、并发限额；SaaS 需要标注地域与数据处理方并确认。 */
export function SandboxTargetFields({
  drivers,
  relayAvailable,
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
        <FieldLabel>{t("sandbox.driver")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          aria-label={t("sandbox.driver")}
          value={value.driver ? [value.driver] : []}
          onValueChange={(v) => {
            const next = drivers.find((d) => d.driver === v[0]);
            if (next)
              set({
                driver: next.driver,
                hosting: next.hosting.includes(value.hosting) ? value.hosting : "self-hosted",
              });
          }}
        >
          {drivers.map((d) => (
            <ToggleGroupItem key={d.driver} value={d.driver}>
              {t(`sandbox.drivers.${d.driver}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        <FieldDescription>{t("sandbox.driverHelp")}</FieldDescription>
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
              if (v[0] === "self-hosted" || v[0] === "saas") set({ hosting: v[0] });
            }}
          >
            {driver.hosting.map((h) => (
              <ToggleGroupItem key={h} value={h}>
                {t(`sandbox.hostings.${h}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </Field>
      ) : null}
      <Field>
        <FieldLabel htmlFor="sandbox-endpoint">{t("sandbox.endpoint")}</FieldLabel>
        <Input
          id="sandbox-endpoint"
          className="font-mono"
          placeholder="http://10.0.0.5:8090"
          value={value.endpoint}
          onChange={(e) => set({ endpoint: e.target.value.trim() })}
        />
        {plainHttp ? <FieldError>{t("sandbox.plainHttp")}</FieldError> : null}
      </Field>
      {value.driver === "e2b" ? (
        <Field>
          <FieldLabel htmlFor="sandbox-url">{t("sandbox.sandboxUrl")}</FieldLabel>
          <Input
            id="sandbox-url"
            className="font-mono"
            placeholder="http://10.0.0.5:3002"
            value={value.sandboxUrl}
            onChange={(e) => set({ sandboxUrl: e.target.value.trim() })}
          />
          <FieldDescription>{t("sandbox.sandboxUrlHelp")}</FieldDescription>
        </Field>
      ) : null}
      {value.driver === "opensandbox" ? (
        <Field>
          <FieldLabel>{t("sandbox.egressPolicy")}</FieldLabel>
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
          <FieldDescription>{t(`sandbox.egressPolicyHelp.${value.egressPolicy}`)}</FieldDescription>
        </Field>
      ) : null}
      <PlatformEntryField
        value={value.platformEntry}
        relayAvailable={relayAvailable}
        onChange={(platformEntry) => set({ platformEntry })}
      />
      <Field>
        <FieldLabel htmlFor="sandbox-concurrency">{t("sandbox.concurrency")}</FieldLabel>
        <Input
          id="sandbox-concurrency"
          type="number"
          min={1}
          max={10000}
          className="w-32 tabular-nums"
          value={value.maxConcurrency}
          onChange={(e) => set({ maxConcurrency: e.target.value })}
        />
        <FieldDescription>{t("sandbox.concurrencyHelp")}</FieldDescription>
      </Field>
      {value.hosting === "saas" ? (
        <>
          <Field>
            <FieldLabel htmlFor="sandbox-region">{t("sandbox.region")}</FieldLabel>
            <Input
              id="sandbox-region"
              value={value.region}
              onChange={(e) => set({ region: e.target.value })}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="sandbox-processor">{t("sandbox.dataProcessor")}</FieldLabel>
            <Input
              id="sandbox-processor"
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
        </>
      ) : null}
    </FieldGroup>
  );
}
