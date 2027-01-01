import { useTranslation } from "react-i18next";

import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  allowedRuntimeModesForCeiling,
  getT3ManagedSettingSpec,
  parseT3ManagedSettingDraft,
} from "~/features/agents/t3ManagedSettings";

const UNSET_SENTINEL = "__unset__";

type T3ManagedSettingValueInputProps = {
  settingKey: string;
  valueText: string;
  onChangeText: (nextText: string) => void;
  disabled?: boolean;
  maxRuntimeMode?: string;
  id?: string;
  ariaLabel?: string;
  invalid?: boolean;
};

export function T3ManagedSettingValueInput({
  settingKey,
  valueText,
  onChangeText,
  disabled,
  maxRuntimeMode,
  id,
  ariaLabel,
  invalid,
}: T3ManagedSettingValueInputProps) {
  const { t } = useTranslation("agents");
  const spec = getT3ManagedSettingSpec(settingKey);
  const parsed = parseT3ManagedSettingDraft(settingKey, valueText, maxRuntimeMode);

  if (spec?.kind === "boolean") {
    const checked = parsed.ok && typeof parsed.value === "boolean" ? parsed.value : false;
    return (
      <div className="flex h-9 items-center gap-2.5">
        <Switch
          id={id}
          aria-label={ariaLabel}
          checked={checked}
          disabled={disabled}
          onCheckedChange={(v) => onChangeText(JSON.stringify(v))}
        />
        <span className="text-xs text-muted-foreground">
          {checked ? t("t3ManagedSettings.boolEnabled") : t("t3ManagedSettings.boolDisabled")}
        </span>
      </div>
    );
  }

  if (spec?.kind === "enum") {
    const allowedOptions =
      settingKey === "defaultRuntimeMode"
        ? allowedRuntimeModesForCeiling(maxRuntimeMode)
        : (spec.options ?? []);
    const options = [
      ...(spec.nullable ? [{ value: UNSET_SENTINEL, label: t("t3ManagedSettings.unset") }] : []),
      ...allowedOptions.map((opt) => ({
        value: opt,
        label: t(`t3ManagedSettings.keys.${settingKey}.options.${opt}` as never, {
          defaultValue: opt,
        }),
      })),
    ];
    const currentValue =
      parsed.ok && parsed.value === null
        ? UNSET_SENTINEL
        : parsed.ok && typeof parsed.value === "string"
          ? parsed.value
          : undefined;
    return (
      <OptionSelect
        label={ariaLabel ?? settingKey}
        value={currentValue}
        disabled={disabled}
        onChange={(next) => onChangeText(next === UNSET_SENTINEL ? "null" : JSON.stringify(next))}
        options={options}
        className="w-full"
      />
    );
  }

  if (spec?.kind === "string") {
    const textValue = parsed.ok && typeof parsed.value === "string" ? parsed.value : "";
    return (
      <Input
        id={id}
        aria-label={ariaLabel}
        aria-invalid={invalid}
        value={textValue}
        disabled={disabled}
        maxLength={spec.maxLength}
        placeholder={t(`t3ManagedSettings.keys.${settingKey}.placeholder` as never, {
          defaultValue: "",
        })}
        onChange={(e) => onChangeText(JSON.stringify(e.target.value))}
      />
    );
  }

  return (
    <Input
      id={id}
      aria-label={ariaLabel}
      aria-invalid={invalid}
      className="font-mono text-xs"
      value={valueText}
      disabled={disabled}
      placeholder={t("t3ManagedSettings.jsonPlaceholder")}
      onChange={(e) => onChangeText(e.target.value)}
    />
  );
}
