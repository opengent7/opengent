import type { components } from "@opengent/sdk";
import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldLabel } from "~/components/ui/field";
import { Switch } from "~/components/ui/switch";

type Policy = components["schemas"]["TenantSecurityPolicy"];

export type VisibilitySwitches = Required<
  Pick<Policy, "hide_tenant_egress_rules" | "targets_require_project_membership">
>;

export function visibilitySwitchesFrom(p: Policy): VisibilitySwitches {
  return {
    hide_tenant_egress_rules: p.hide_tenant_egress_rules ?? false,
    targets_require_project_membership: p.targets_require_project_membership ?? false,
  };
}

export function visibilitySwitchesDirty(v: VisibilitySwitches, saved: Policy): boolean {
  const s = visibilitySwitchesFrom(saved);
  return (
    v.hide_tenant_egress_rules !== s.hide_tenant_egress_rules ||
    v.targets_require_project_membership !== s.targets_require_project_membership
  );
}

type VisibilitySwitchesFieldsProps = {
  value: VisibilitySwitches;
  onChange: (next: VisibilitySwitches) => void;
};

export function VisibilitySwitchesFields({ value, onChange }: VisibilitySwitchesFieldsProps) {
  const { t } = useTranslation("visibilitySwitches");
  const items = [
    { key: "hide_tenant_egress_rules", label: "hideTenantEgressRules" },
    { key: "targets_require_project_membership", label: "targetsRequireProjectMembership" },
  ] as const;
  return (
    <>
      {items.map(({ key, label }) => {
        const id = `visibility-${key}`;
        return (
          <Field key={key} orientation="horizontal">
            <Switch
              id={id}
              checked={value[key]}
              onCheckedChange={(c) => onChange({ ...value, [key]: c })}
            />
            <div className="flex items-center gap-1.5">
              <FieldLabel htmlFor={id}>{t(`visibility.${label}`)}</FieldLabel>
              <HelpTip content={t(`visibility.${label}Help`)} />
            </div>
          </Field>
        );
      })}
    </>
  );
}
