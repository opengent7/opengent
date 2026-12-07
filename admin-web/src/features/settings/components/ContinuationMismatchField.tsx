import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type ContinuationModelMismatch = NonNullable<
  components["schemas"]["TenantSecurityPolicy"]["continuation_model_mismatch"]
>;

export const CONTINUATION_MISMATCH_DEFAULT: ContinuationModelMismatch = "reject";

type ContinuationMismatchFieldProps = {
  value: ContinuationModelMismatch | undefined;
  onChange: (next: ContinuationModelMismatch) => void;
};

export function ContinuationMismatchField({ value, onChange }: ContinuationMismatchFieldProps) {
  const { t } = useTranslation("gatewaySwitches");
  return (
    <Field>
      <div className="flex items-center gap-1.5">
        <FieldLabel>{t("continuation.label")}</FieldLabel>
        <HelpTip content={t("continuation.help")} />
      </div>
      <OptionSelect
        label={t("continuation.label")}
        value={value ?? CONTINUATION_MISMATCH_DEFAULT}
        options={[
          { value: "reject", label: t("continuation.reject") },
          { value: "ignore", label: t("continuation.ignore") },
        ]}
        onChange={(x) => {
          if (x === "reject" || x === "ignore") onChange(x);
        }}
      />
    </Field>
  );
}
