import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";

export type ContinuationModelMismatch = NonNullable<
  components["schemas"]["TenantSecurityPolicy"]["continuation_model_mismatch"]
>;

/** 缺省（旧版服务端不返回）时的取值，与服务端默认值一致。 */
export const CONTINUATION_MISMATCH_DEFAULT: ContinuationModelMismatch = "reject";

type ContinuationMismatchFieldProps = {
  value: ContinuationModelMismatch | undefined;
  onChange: (next: ContinuationModelMismatch) => void;
};

/** Responses continuation 的模型名与绑定的路由组不同时（第 191 项）：拒绝（默认）或忽略模型名、按绑定继续。 */
export function ContinuationMismatchField({ value, onChange }: ContinuationMismatchFieldProps) {
  const { t } = useTranslation("gatewaySwitches");
  return (
    <Field>
      <FieldLabel>{t("continuation.label")}</FieldLabel>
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
      <FieldDescription>{t("continuation.help")}</FieldDescription>
    </Field>
  );
}
