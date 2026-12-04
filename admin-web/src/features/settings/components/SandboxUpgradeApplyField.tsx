import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type SandboxUpgradeApply = NonNullable<
  components["schemas"]["TenantSecurityPolicy"]["sandbox_upgrade_apply"]
>;

/** 缺省（旧版服务端不返回）时的取值，与服务端默认值一致。 */
export const SANDBOX_UPGRADE_APPLY_DEFAULT: SandboxUpgradeApply = "on_rebuild";

type SandboxUpgradeApplyFieldProps = {
  value: SandboxUpgradeApply | undefined;
  onChange: (next: SandboxUpgradeApply) => void;
};

/** 沙箱目标上 :upgrade 的生效方式（D-084，确认事项 145）：重建后生效（默认）或下一次启动时自动重建。 */
export function SandboxUpgradeApplyField({ value, onChange }: SandboxUpgradeApplyFieldProps) {
  const { t } = useTranslation("sandboxSwitches");
  return (
    <Field>
      <div className="flex items-center gap-1.5">
        <FieldLabel>{t("upgradeApply.label")}</FieldLabel>
        <HelpTip content={t("upgradeApply.help")} />
      </div>
      <OptionSelect
        label={t("upgradeApply.label")}
        value={value ?? SANDBOX_UPGRADE_APPLY_DEFAULT}
        options={[
          { value: "on_rebuild", label: t("upgradeApply.onRebuild") },
          { value: "auto_rebuild", label: t("upgradeApply.autoRebuild") },
        ]}
        onChange={(x) => {
          if (x === "on_rebuild" || x === "auto_rebuild") onChange(x);
        }}
      />
    </Field>
  );
}
