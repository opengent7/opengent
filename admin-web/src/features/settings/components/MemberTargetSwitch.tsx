import { useTranslation } from "react-i18next";

import { Field, FieldContent, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";

type MemberTargetSwitchProps = {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  minSandboxLevel: "standard" | "gvisor" | "kata";
};

/** 租户成员自助接入 SSH 机器的安全开关。 */
export function MemberTargetSwitch({
  checked,
  onCheckedChange,
  minSandboxLevel,
}: MemberTargetSwitchProps) {
  const { t } = useTranslation("settings");
  const strongerSandbox = minSandboxLevel === "gvisor" || minSandboxLevel === "kata";
  return (
    <Field orientation="horizontal">
      <Switch id="allow-member-ssh-targets" checked={checked} onCheckedChange={onCheckedChange} />
      <FieldContent>
        <FieldLabel htmlFor="allow-member-ssh-targets">{t("security.memberSSHTargets")}</FieldLabel>
        <FieldDescription>{t("security.memberSSHTargetsHelp")}</FieldDescription>
        {checked && strongerSandbox ? (
          <FieldDescription className="text-muted-foreground">
            {t("security.memberSSHTargetsSandboxWarning", { level: minSandboxLevel })}
          </FieldDescription>
        ) : null}
      </FieldContent>
    </Field>
  );
}
