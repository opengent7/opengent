import type { components } from "@opengent/sdk";
import { type ReactNode, useState } from "react";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import {
  Field,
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

export type ModelKeySwitches = {
  issuers: Issuers;
  memberLimit: string;
  projectAdminsLoosen: boolean;
};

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

export function modelKeySwitchesBody(v: ModelKeySwitches) {
  return {
    model_virtual_key_issuers: v.issuers,
    model_virtual_key_member_limit: Number(v.memberLimit),
    model_virtual_key_project_admins_loosen: v.projectAdminsLoosen,
  };
}

export function ModelKeySwitchesFields({
  value,
  onChange,
  maxTTLField,
  hideLegend = false,
}: {
  value: ModelKeySwitches;
  onChange: (next: ModelKeySwitches) => void;
  maxTTLField?: ReactNode;
  hideLegend?: boolean;
}) {
  const { t } = useTranslation("gatewaySwitches");
  const [limitTouched, setLimitTouched] = useState(false);
  const valid = memberLimitValid(value);
  const showLimitError = !valid && (limitTouched || value.memberLimit.trim() !== "");

  const memberLimitField = (
    <Field data-invalid={showLimitError || undefined}>
      <div className="flex items-center gap-1.5">
        <FieldLabel htmlFor="model-key-member-limit">{t("modelKeys.memberLimit")}</FieldLabel>
        <HelpTip content={t("modelKeys.memberLimitHelp")} />
      </div>
      <Input
        id="model-key-member-limit"
        inputMode="numeric"
        className="w-32 tabular-nums"
        value={value.memberLimit}
        aria-invalid={showLimitError || undefined}
        onChange={(e) => onChange({ ...value, memberLimit: e.target.value.trim() })}
        onBlur={() => setLimitTouched(true)}
      />
      {showLimitError ? <FieldError>{t("modelKeys.memberLimitInvalid")}</FieldError> : null}
    </Field>
  );

  return (
    <FieldSet>
      {!hideLegend ? <FieldLegend>{t("modelKeys.legend")}</FieldLegend> : null}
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
        {value.issuers === "project_admins" ? (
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
        ) : null}
        {maxTTLField ? (
          <div className="grid gap-4 sm:grid-cols-2">
            {maxTTLField}
            {memberLimitField}
          </div>
        ) : (
          memberLimitField
        )}
      </FieldGroup>
    </FieldSet>
  );
}
