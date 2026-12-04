import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type ModelGatewayRestartChanges = NonNullable<
  components["schemas"]["TenantSecurityPolicy"]["model_gateway_restart_changes"]
>;

/** 缺省（旧版服务端不返回）时的取值，与服务端默认值一致。 */
export const MODEL_RESTART_CHANGES_DEFAULT: ModelGatewayRestartChanges = "on_next_start";

const VALUES: readonly ModelGatewayRestartChanges[] = ["on_next_start", "warn", "idle_restart"];

type ModelRestartChangesFieldProps = {
  value: ModelGatewayRestartChanges | undefined;
  onChange: (next: ModelGatewayRestartChanges) => void;
};

/**
 * 运行中实例的模型变更需要重启才能生效时（第 219、220、239 项）：下次启动时生效（默认）、提醒成员重启，或空闲时由平台重启。
 */
export function ModelRestartChangesField({ value, onChange }: ModelRestartChangesFieldProps) {
  const { t } = useTranslation("gatewaySwitches");
  return (
    <Field>
      <div className="flex items-center gap-1.5">
        <FieldLabel>{t("restartChanges.label")}</FieldLabel>
        <HelpTip content={t("restartChanges.help")} />
      </div>
      <OptionSelect
        label={t("restartChanges.label")}
        value={value ?? MODEL_RESTART_CHANGES_DEFAULT}
        options={[
          { value: "on_next_start", label: t("restartChanges.on_next_start") },
          { value: "warn", label: t("restartChanges.warn") },
          { value: "idle_restart", label: t("restartChanges.idle_restart") },
        ]}
        onChange={(x) => {
          const next = VALUES.find((v) => v === x);
          if (next) onChange(next);
        }}
      />
    </Field>
  );
}
