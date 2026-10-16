import { useTranslation } from "react-i18next";

import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel, FieldLegend, FieldSet } from "~/components/ui/field";

export const AGENT_KINDS = ["claude-code", "codex", "opencode", "cursor"] as const;
export type AgentKind = (typeof AGENT_KINDS)[number];
type AgentPickerProps = {
  value: AgentKind[];
  onChange: (value: AgentKind[]) => void;
  idPrefix: string;
};

/** 适用的 Agent；不选表示全部。 */
export function AgentPicker({ value, onChange, idPrefix }: AgentPickerProps) {
  const { t } = useTranslation("capabilities");
  return (
    <FieldSet>
      <FieldLegend variant="label">{t("fields.agents")}</FieldLegend>
      <div className="flex flex-wrap gap-4">
        {AGENT_KINDS.map((a) => (
          <Field key={a} orientation="horizontal" className="w-auto">
            <Checkbox
              id={`${idPrefix}-${a}`}
              checked={value.includes(a)}
              onCheckedChange={(c) => onChange(c ? [...value, a] : value.filter((x) => x !== a))}
            />
            <FieldLabel htmlFor={`${idPrefix}-${a}`} className="font-normal">
              {t(`agents.${a}`)}
            </FieldLabel>
          </Field>
        ))}
      </div>
      <FieldDescription>{t("agentsHelp")}</FieldDescription>
    </FieldSet>
  );
}
