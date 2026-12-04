import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";

export type PlatformEntry = "direct" | "relay";

type PlatformEntryFieldProps = {
  value: PlatformEntry;
  relayAvailable: boolean;
  /** 当前用户能否选择中继（中继设置 platform_entry_chooser，确认事项 34/53）；省略时同 relayAvailable。 */
  relaySelectable?: boolean;
  /** 当前用户不能修改入口（platform_entry_chooser=super_admin_only）：只读并说明原因。 */
  locked?: boolean;
  onChange: (v: PlatformEntry) => void;
  disabled?: boolean;
};

/**
 * 沙箱目标的平台入口（D-080）：实例直连平台公布的地址，或经部署配置的公网中继。部署没有中继、或平台设置不允许当前用户选择
 * 中继时 relay 不可选（当前已是 relay 时仍可切回 direct）；只有超级管理员可以修改时整体只读。
 */
export function PlatformEntryField({
  value,
  relayAvailable,
  relaySelectable = relayAvailable,
  locked = false,
  onChange,
  disabled,
}: PlatformEntryFieldProps) {
  const { t } = useTranslation("machines");
  return (
    <Field>
      <div className="flex items-center gap-1.5">
        <FieldLabel>{t("sandbox.platformEntry")}</FieldLabel>
        <HelpTip content={t(`sandbox.platformEntryHelp.${value}`)} />
      </div>
      <ToggleGroup
        variant="outline"
        size="sm"
        aria-label={t("sandbox.platformEntry")}
        value={[value]}
        disabled={disabled || locked}
        onValueChange={(v) => {
          if (v[0] === "direct" || v[0] === "relay") onChange(v[0]);
        }}
      >
        <ToggleGroupItem value="direct">{t("sandbox.platformEntries.direct")}</ToggleGroupItem>
        <ToggleGroupItem value="relay" disabled={!relayAvailable || !relaySelectable}>
          {t("sandbox.platformEntries.relay")}
        </ToggleGroupItem>
      </ToggleGroup>
      {locked ? (
        <FieldDescription>{t("sandbox.platformEntryLocked")}</FieldDescription>
      ) : !relayAvailable ? (
        <FieldDescription>{t("sandbox.relayNotConfigured")}</FieldDescription>
      ) : !relaySelectable ? (
        <FieldDescription>{t("sandbox.relayNotAllowed")}</FieldDescription>
      ) : null}
    </Field>
  );
}
