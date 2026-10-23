import { useTranslation } from "react-i18next";

import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { QUOTA_KEYS, type QuotaKey, type QuotaLimits } from "~/features/config/quota";
import { cn } from "~/lib/utils";

type QuotaLimitsFormProps = {
  idPrefix: string;
  value: QuotaLimits;
  onChange: (v: QuotaLimits) => void;
  /** 留空时生效的值（例如套餐默认），显示为占位符。 */
  placeholders?: QuotaLimits;
  /** 编辑的配额项，缺省为五项通用配额（项目配额另有 custom_images）。 */
  keys?: QuotaKey[];
};

/** 配额的输入；留空表示该层不设置（继承或不限）。 */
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
