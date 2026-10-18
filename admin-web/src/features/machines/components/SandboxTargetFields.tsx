import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";

type Driver = components["schemas"]["SandboxDriver"];
export type SandboxInput = {
  driver: Driver["driver"] | "";
  hosting: "self-hosted" | "saas";
  endpoint: string;
  maxConcurrency: string;
  region: string;
  dataProcessor: string;
  acknowledged: boolean;
};

export const emptySandboxInput: SandboxInput = {
  driver: "",
  hosting: "self-hosted",
  endpoint: "",
  maxConcurrency: "5",
  region: "",
  dataProcessor: "",
  acknowledged: false,
};

/** 沙箱配置是否可以提交（与服务端的校验一致，需求文档 §8.8.3、§8.8.4）。 */
export function sandboxInputValid(v: SandboxInput): boolean {
  const n = Number(v.maxConcurrency);
  if (
    v.driver === "" ||
    !/^https?:\/\/\S+$/.test(v.endpoint) ||
    !Number.isInteger(n) ||
    n < 1 ||
    n > 10000
  ) {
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
  value: SandboxInput;
  onChange: (v: SandboxInput) => void;
};

/** 接入向导中的沙箱平台配置：驱动、托管方式、Endpoint、并发限额；SaaS 需要标注地域与数据处理方并确认。 */
export function SandboxTargetFields({ drivers, value, onChange }: SandboxTargetFieldsProps) {
  const { t } = useTranslation("machines");
  const driver = drivers.find((d) => d.driver === value.driver);
  const set = (patch: Partial<SandboxInput>) => onChange({ ...value, ...patch });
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
      </Field>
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
