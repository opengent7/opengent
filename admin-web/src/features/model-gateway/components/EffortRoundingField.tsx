import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export const EFFORT_ROUNDINGS = ["inherit", "up", "down"] as const;
export type EffortRounding = (typeof EFFORT_ROUNDINGS)[number];

type EffortRoundingFieldProps = {
  value: EffortRounding;
  onChange: (v: EffortRounding) => void;
};

/**
 * 连接的推理强度取舍方向（D-084 第 155 项）：上游模型不接受客户端的推理强度、两个最近的取值距离相同时取较高或较低的一个；
 * 默认跟随平台设置。
 */
export function EffortRoundingField({ value, onChange }: EffortRoundingFieldProps) {
  const { t } = useTranslation("gatewaySwitches");
  const label = t("connection.effortRounding");
  return (
    <Field>
      <div className="flex items-center gap-1.5">
        <FieldLabel>{label}</FieldLabel>
        <HelpTip content={t("connection.help")} />
      </div>
      <OptionSelect
        label={label}
        value={value}
        options={EFFORT_ROUNDINGS.map((v) => ({ value: v, label: t(`connection.${v}`) }))}
        onChange={(v) => {
          const next = EFFORT_ROUNDINGS.find((x) => x === v);
          if (next) onChange(next);
        }}
      />
    </Field>
  );
}
