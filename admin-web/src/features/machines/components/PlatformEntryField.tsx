import { useTranslation } from "react-i18next";

import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";

export type PlatformEntry = "direct" | "relay";

type PlatformEntryFieldProps = {
  value: PlatformEntry;
  relayAvailable: boolean;
  onChange: (v: PlatformEntry) => void;
  disabled?: boolean;
};

/**
 * 沙箱目标的平台入口（D-080）：实例直连平台公布的地址，或经部署配置的公网中继。部署没有中继时 relay 不可选
 * （当前已是 relay 时仍可切回 direct）。
 */
export function PlatformEntryField({
  value,
  relayAvailable,
  onChange,
  disabled,
}: PlatformEntryFieldProps) {
  const { t } = useTranslation("machines");
  return (
    <Field>
      <FieldLabel>{t("sandbox.platformEntry")}</FieldLabel>
      <ToggleGroup
        variant="outline"
        size="sm"
        aria-label={t("sandbox.platformEntry")}
        value={[value]}
        disabled={disabled}
        onValueChange={(v) => {
          if (v[0] === "direct" || v[0] === "relay") onChange(v[0]);
        }}
      >
        <ToggleGroupItem value="direct">{t("sandbox.platformEntries.direct")}</ToggleGroupItem>
        <ToggleGroupItem value="relay" disabled={!relayAvailable}>
          {t("sandbox.platformEntries.relay")}
        </ToggleGroupItem>
      </ToggleGroup>
      <FieldDescription>{t(`sandbox.platformEntryHelp.${value}`)}</FieldDescription>
      {relayAvailable ? null : (
        <FieldDescription>{t("sandbox.relayNotConfigured")}</FieldDescription>
      )}
    </Field>
  );
}
