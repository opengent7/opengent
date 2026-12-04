import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { OptionSelect } from "~/features/config/components/OptionSelect";

type Policy = components["schemas"]["TenantSecurityPolicy"];
type Issuers = NonNullable<Policy["model_virtual_key_issuers"]>;

/**
 * 模型 API Key 的签发人范围、每人上限（上限以文本保存，便于校验输入）与项目管理员能否放宽本项目的签发人范围（第 157 项）的表单值。
 */
export type ModelKeySwitches = {
  issuers: Issuers;
  memberLimit: string;
  projectAdminsLoosen: boolean;
};

/** 服务端缺省（旧版服务端不返回）时的取值，与服务端默认值一致。 */
export function modelKeySwitchesFrom(p: Policy): ModelKeySwitches {
  return {
    issuers: p.model_virtual_key_issuers ?? "all_members",
    memberLimit: String(p.model_virtual_key_member_limit ?? 20),
    projectAdminsLoosen: p.model_virtual_key_project_admins_loosen ?? false,
  };
}

export function memberLimitValid(v: ModelKeySwitches): boolean {
  return /^\d+$/.test(v.memberLimit) && Number(v.memberLimit) >= 1 && Number(v.memberLimit) <= 1000;
}

export function modelKeySwitchesDirty(v: ModelKeySwitches, p: Policy): boolean {
  const saved = modelKeySwitchesFrom(p);
  return (
    v.issuers !== saved.issuers ||
    Number(v.memberLimit) !== Number(saved.memberLimit) ||
    v.projectAdminsLoosen !== saved.projectAdminsLoosen
  );
}

/** 写入安全策略请求体的字段。 */
export function modelKeySwitchesBody(v: ModelKeySwitches) {
  return {
    model_virtual_key_issuers: v.issuers,
    model_virtual_key_member_limit: Number(v.memberLimit),
    model_virtual_key_project_admins_loosen: v.projectAdminsLoosen,
  };
}

/**
 * 模型 API Key 的签发人范围与每人上限（D-084 第 151 项，默认值保持原行为：项目的任何成员、每人 20 个）。项目可以覆盖签发人范围；
 * 租户策略只限项目管理员时，放宽本项目默认需要租户管理员，开关打开后项目管理员也可以（第 157 项，默认关）。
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
          <div className="flex items-center gap-1.5">
            <FieldLabel>{t("modelKeys.issuers")}</FieldLabel>
            <HelpTip content={t("modelKeys.issuersHelp")} />
          </div>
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
        </Field>
        <Field orientation="horizontal">
          <Switch
            id="model-key-project-admins-loosen"
            checked={value.projectAdminsLoosen}
            onCheckedChange={(c) => onChange({ ...value, projectAdminsLoosen: c })}
          />
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="model-key-project-admins-loosen">
              {t("modelKeys.projectAdminsLoosen")}
            </FieldLabel>
            <HelpTip content={t("modelKeys.projectAdminsLoosenHelp")} />
          </div>
        </Field>
        <Field data-invalid={!valid || undefined}>
          <div className="flex items-center gap-1.5">
            <FieldLabel htmlFor="model-key-member-limit">{t("modelKeys.memberLimit")}</FieldLabel>
            <HelpTip content={t("modelKeys.memberLimitHelp")} />
          </div>
          <Input
            id="model-key-member-limit"
            inputMode="numeric"
            className="w-32 tabular-nums"
            value={value.memberLimit}
            aria-invalid={!valid || undefined}
            onChange={(e) => onChange({ ...value, memberLimit: e.target.value.trim() })}
          />
          {!valid ? <FieldError>{t("modelKeys.memberLimitInvalid")}</FieldError> : null}
        </Field>
      </FieldGroup>
    </FieldSet>
  );
}
