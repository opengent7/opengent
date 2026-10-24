import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { OptionSelect } from "~/features/config/components/OptionSelect";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type Issuers = NonNullable<Policy["model_virtual_key_issuers"]>;

/** 模型 API Key 的签发人范围与每人上限的表单值（上限以文本保存，便于校验输入）。 */
export type ModelKeySwitches = { issuers: Issuers; memberLimit: string };

/** 服务端缺省（旧版服务端不返回）时的取值，与服务端默认值一致。 */
export function modelKeySwitchesFrom(p: Policy): ModelKeySwitches {
  return {
    issuers: p.model_virtual_key_issuers ?? "all_members",
    memberLimit: String(p.model_virtual_key_member_limit ?? 20),
  };
}

export function memberLimitValid(v: ModelKeySwitches): boolean {
  return /^\d+$/.test(v.memberLimit) && Number(v.memberLimit) >= 1 && Number(v.memberLimit) <= 1000;
}

export function modelKeySwitchesDirty(v: ModelKeySwitches, p: Policy): boolean {
  const saved = modelKeySwitchesFrom(p);
  return v.issuers !== saved.issuers || Number(v.memberLimit) !== Number(saved.memberLimit);
}

/** 写入安全策略请求体的字段。 */
export function modelKeySwitchesBody(v: ModelKeySwitches) {
  return {
    model_virtual_key_issuers: v.issuers,
    model_virtual_key_member_limit: Number(v.memberLimit),
  };
}

/**
 * 模型 API Key 的签发人范围与每人上限（D-084 第 151 项，默认值保持原行为：项目的任何成员、每人 20 个）。项目可以覆盖签发人范围。
 */
export function ModelKeySwitchesFields({
  value,
  onChange,
}: {
  value: ModelKeySwitches;
  onChange: (next: ModelKeySwitches) => void;
}) {
  const { t } = useTranslation("gatewaySwitches");
  const valid = memberLimitValid(value);
  return (
    <FieldSet>
      <FieldLegend>{t("modelKeys.legend")}</FieldLegend>
      <FieldDescription>{t("modelKeys.description")}</FieldDescription>
      <FieldGroup>
        <Field>
          <FieldLabel>{t("modelKeys.issuers")}</FieldLabel>
          <OptionSelect
            label={t("modelKeys.issuers")}
            value={value.issuers}
            options={[
              { value: "all_members", label: t("modelKeys.allMembers") },
              { value: "project_admins", label: t("modelKeys.projectAdmins") },
            ]}
            onChange={(x) => {
              if (x === "all_members" || x === "project_admins") onChange({ ...value, issuers: x });
            }}
          />
          <FieldDescription>{t("modelKeys.issuersHelp")}</FieldDescription>
        </Field>
        <Field data-invalid={!valid || undefined}>
          <FieldLabel htmlFor="model-key-member-limit">{t("modelKeys.memberLimit")}</FieldLabel>
          <Input
            id="model-key-member-limit"
            inputMode="numeric"
            className="w-32 tabular-nums"
            value={value.memberLimit}
            aria-invalid={!valid || undefined}
            onChange={(e) => onChange({ ...value, memberLimit: e.target.value.trim() })}
          />
          <FieldDescription>
            {valid ? t("modelKeys.memberLimitHelp") : t("modelKeys.memberLimitInvalid")}
          </FieldDescription>
        </Field>
      </FieldGroup>
    </FieldSet>
  );
}
