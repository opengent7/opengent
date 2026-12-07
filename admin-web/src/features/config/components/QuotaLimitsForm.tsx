import { useTranslation } from "react-i18next";

import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { QUOTA_KEYS, type QuotaKey, type QuotaLimits } from "~/features/config/quota";
import { cn } from "~/lib/utils";

type QuotaLimitsFormProps = {
  idPrefix: string;
  value: QuotaLimits;
  onChange: (v: QuotaLimits) => void;
  placeholders?: QuotaLimits;
  keys?: QuotaKey[];
};

export function QuotaLimitsForm({
  idPrefix,
  value,
  onChange,
  placeholders,
  keys = QUOTA_KEYS,
}: QuotaLimitsFormProps) {
  const { t } = useTranslation("config");
  return (
    <div className={cn("grid gap-3", keys.length > 5 ? "sm:grid-cols-3" : "sm:grid-cols-5")}>
      {keys.map((k) => {
        const v = value[k];
        const invalid = v !== undefined && (!Number.isInteger(v) || v < 0);
        return (
          <Field key={k} data-invalid={invalid}>
            <FieldLabel htmlFor={`${idPrefix}-${k}`}>{t(`quotas.keys.${k}`)}</FieldLabel>
            <Input
              id={`${idPrefix}-${k}`}
              type="number"
              min={0}
              value={v ?? ""}
              placeholder={
                placeholders?.[k] !== undefined ? String(placeholders[k]) : t("quotas.unlimited")
              }
              onChange={(e) => {
                const next = { ...value };
                if (e.target.value === "") delete next[k];
                else next[k] = Number(e.target.value);
                onChange(next);
              }}
            />
            {invalid ? <FieldError>{t("quotas.invalid")}</FieldError> : null}
          </Field>
        );
      })}
    </div>
  );
}

export function quotaValid(v: QuotaLimits, keys: QuotaKey[] = QUOTA_KEYS): boolean {
  return keys.every((k) => v[k] === undefined || (Number.isInteger(v[k]) && (v[k] as number) >= 0));
}
