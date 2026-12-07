import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";

export type PlatformEntry = "direct" | "relay";

type PlatformEntryFieldProps = {
  value: PlatformEntry;
  relayAvailable: boolean;
  relaySelectable?: boolean;
  locked?: boolean;
  onChange: (v: PlatformEntry) => void;
  disabled?: boolean;
};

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
