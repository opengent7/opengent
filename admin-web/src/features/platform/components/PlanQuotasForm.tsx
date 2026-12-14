import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";

export type PlanQuotas = components["schemas"]["Quotas"];
export const PLAN_QUOTA_KEYS = [
  "instances",
  "running_instances",
  "cpu_cores",
  "memory_gib",
  "storage_gib",
  "member_instances",
  "member_running_instances",
  "custom_images",
  "image_storage_gib",
  "image_build_minutes",
] as const satisfies (keyof PlanQuotas)[];

export function planQuotasValid(v: PlanQuotas): boolean {
  return PLAN_QUOTA_KEYS.every(
    (k) => v[k] === undefined || (Number.isInteger(v[k]) && (v[k] as number) >= 0),
  );
}

type PlanQuotasFormProps = {
  idPrefix: string;
  value: PlanQuotas;
  onChange: (value: PlanQuotas) => void;
  placeholders?: PlanQuotas;
};

export function PlanQuotasForm({ idPrefix, value, onChange, placeholders }: PlanQuotasFormProps) {
  const { t } = useTranslation("platform");
  return (
    <div className="grid gap-3 sm:grid-cols-4">
      {PLAN_QUOTA_KEYS.map((k) => {
        const v = value[k];
        const invalid = v !== undefined && (!Number.isInteger(v) || v < 0);
        return (
          <Field key={k} data-invalid={invalid}>
            <FieldLabel htmlFor={`${idPrefix}-${k}`}>{t(`quotaKeys.${k}`)}</FieldLabel>
            <Input
              id={`${idPrefix}-${k}`}
              type="number"
              min={0}
              value={v ?? ""}
              placeholder={
                placeholders?.[k] !== undefined ? String(placeholders[k]) : t("unlimited")
              }
              onChange={(e) => {
                const next = { ...value };
                if (e.target.value === "") delete next[k];
                else next[k] = Number(e.target.value);
                onChange(next);
              }}
            />
            {invalid ? <FieldError>{t("invalidNumber")}</FieldError> : null}
          </Field>
        );
      })}
    </div>
  );
}
