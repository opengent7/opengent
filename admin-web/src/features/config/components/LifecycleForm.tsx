import { useState } from "react";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldError, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import {
  fieldError,
  LIFECYCLE_FIELDS,
  type LifecycleField,
  type LifecycleSettings,
  parseDays,
  PLATFORM_LIFECYCLE_DEFAULTS,
} from "~/features/config/lifecycle";

type LifecycleFormProps = {
  idPrefix: string;
  value: LifecycleSettings;
  onChange: (settings: LifecycleSettings, valid: boolean) => void;
  fields?: LifecycleField[];
  inherited?: Partial<Record<LifecycleField, unknown>>;
  boundedByInherited?: boolean;
  disabled?: boolean;
};

export function LifecycleForm({
  idPrefix,
  value,
  onChange,
  fields,
  inherited,
  boundedByInherited = false,
  disabled = false,
}: LifecycleFormProps) {
  const { t } = useTranslation("config");
  const [daysText, setDaysText] = useState((value.reclaim_notice_days ?? []).join(", "));
  const shown = LIFECYCLE_FIELDS.filter((f) => !fields || fields.includes(f.key));
  const bounds = boundedByInherited ? inherited : undefined;

  const emit = (next: LifecycleSettings) => {
    const valid = shown.every(
      (f) => next[f.key] === undefined || fieldError(f, next[f.key], bounds) === null,
    );
    onChange(next, valid);
  };
  const set = (key: LifecycleField, v: unknown) => {
    const next = { ...value } as Record<string, unknown>;
    if (v === undefined) delete next[key];
    else next[key] = v;
    emit(next as LifecycleSettings);
  };
  const inheritedText = (key: LifecycleField) => {
    const v = inherited?.[key];
    if (v === undefined) return t("lifecycle.inherit");
    return t("lifecycle.inheritValue", { value: display(key, v) });
  };
  const display = (key: LifecycleField, v: unknown) => {
    if (typeof v === "boolean") return v ? t("lifecycle.yes") : t("lifecycle.no");
    if (Array.isArray(v)) return v.join(", ");
    if (key === "idle_timeout_minutes" && v === 0) return t("lifecycle.never");
    if (key === "snapshot_interval_hours" && v === 0) return t("lifecycle.off");
    return String(v);
  };

  return (
    <div className="flex flex-col divide-y">
      {shown.map((f) => {
        const isSet = value[f.key] !== undefined;
        const id = `${idPrefix}-${f.key}`;
        const err = isSet ? fieldError(f, value[f.key], bounds) : null;
        const upperLimit =
          boundedByInherited && typeof inherited?.[f.key] === "number"
            ? (inherited[f.key] as number)
            : undefined;
        const neverBlockedByUpper =
          f.key === "idle_timeout_minutes" && upperLimit !== undefined && upperLimit > 0;
        return (
          <div key={f.key} className="grid gap-3 py-3 sm:grid-cols-[1fr_16rem] sm:items-center">
            <Field orientation="horizontal">
              <Checkbox
                id={`${id}-override`}
                checked={isSet}
                disabled={disabled}
                aria-label={t("lifecycle.override", { field: t(`lifecycle.fields.${f.key}`) })}
                onCheckedChange={(c) => {
                  if (!c) return set(f.key, undefined);
                  const base = inherited?.[f.key] ?? PLATFORM_LIFECYCLE_DEFAULTS[f.key];
                  set(f.key, Array.isArray(base) ? [...base] : base);
                  if (f.kind === "days") setDaysText(Array.isArray(base) ? base.join(", ") : "");
                }}
              />
              <div className="flex items-center gap-1.5">
                <FieldLabel htmlFor={`${id}-override`}>{t(`lifecycle.fields.${f.key}`)}</FieldLabel>
                <HelpTip content={t(`lifecycle.help.${f.key}`)} />
              </div>
            </Field>
            {!isSet ? (
              <span className="text-xs text-muted-foreground">{inheritedText(f.key)}</span>
            ) : f.kind === "bool" ? (
              <Field data-invalid={err !== null}>
                <div className="flex items-center">
                  <Switch
                    id={id}
                    disabled={disabled}
                    checked={Boolean(value[f.key])}
                    onCheckedChange={(c) => set(f.key, c)}
                    aria-label={t(`lifecycle.fields.${f.key}`)}
                  />
                </div>
                {err === "aboveUpper" ? (
                  <FieldError>{t("lifecycle.aboveUpperBool")}</FieldError>
                ) : null}
              </Field>
            ) : f.kind === "days" ? (
              <Field data-invalid={err !== null}>
                <Input
                  id={id}
                  disabled={disabled}
                  aria-label={t(`lifecycle.fields.${f.key}`)}
                  value={daysText}
                  placeholder="7, 1"
                  onChange={(e) => {
                    setDaysText(e.target.value);
                    set(f.key, parseDays(e.target.value) ?? "invalid");
                  }}
                />
                {err ? <FieldError>{t("lifecycle.daysInvalid")}</FieldError> : null}
              </Field>
            ) : (
              <Field data-invalid={err !== null}>
                <div className="flex items-center gap-2">
                  <Input
                    id={id}
                    type="number"
                    aria-label={t(`lifecycle.fields.${f.key}`)}
                    disabled={
                      disabled || ((f.kind === "idle" || f.kind === "off") && value[f.key] === 0)
                    }
                    value={Number.isNaN(value[f.key]) ? "" : String(value[f.key])}
                    onChange={(e) =>
                      set(f.key, e.target.value === "" ? Number.NaN : Number(e.target.value))
                    }
                  />
                  {f.kind === "idle" ? (
                    <Field orientation="horizontal" className="w-auto shrink-0">
                      <Switch
                        id={`${id}-never`}
                        disabled={disabled || (neverBlockedByUpper && value[f.key] !== 0)}
                        checked={value[f.key] === 0}
                        onCheckedChange={(c) =>
                          set(
                            f.key,
                            c ? 0 : upperLimit && upperLimit > 0 ? Math.min(120, upperLimit) : 120,
                          )
                        }
                      />
                      <FieldLabel htmlFor={`${id}-never`} className="font-normal">
                        {t("lifecycle.never")}
                      </FieldLabel>
                    </Field>
                  ) : f.kind === "off" ? (
                    <Field orientation="horizontal" className="w-auto shrink-0">
                      <Switch
                        id={`${id}-off`}
                        disabled={disabled}
                        checked={value[f.key] === 0}
                        onCheckedChange={(c) => set(f.key, c ? 0 : 24)}
                      />
                      <FieldLabel htmlFor={`${id}-off`} className="font-normal">
                        {t("lifecycle.off")}
                      </FieldLabel>
                    </Field>
                  ) : null}
                </div>
                {err === "aboveUpper" ? (
                  <FieldError>
                    {value[f.key] === 0
                      ? t("lifecycle.aboveUpperNever", { max: upperLimit })
                      : t("lifecycle.aboveUpper", { max: upperLimit })}
                  </FieldError>
                ) : err ? (
                  <FieldError>{t("lifecycle.range", { min: f.min, max: f.max })}</FieldError>
                ) : null}
              </Field>
            )}
          </div>
        );
      })}
    </div>
  );
}
