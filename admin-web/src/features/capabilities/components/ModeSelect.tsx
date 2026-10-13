import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import type { CapabilityKind } from "~/features/capabilities/api";
import { capKeys } from "~/features/capabilities/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";

export type Mode = "default" | "optional" | "disabled" | "inherit";

type ModeSelectProps = {
  tenant: string;
  kind: CapabilityKind;
  id: string;
  name: string;
  value: Mode;
  /** 可选的下发方式：租户层为 default / optional；项目覆盖还有 disabled 与 inherit。 */
  options: Mode[];
  projectId?: string;
};

/** 下发方式（需求文档 §9.8）：租户层或项目覆盖。 */
export function ModeSelect({ tenant, kind, id, name, value, options, projectId }: ModeSelectProps) {
  const { t } = useTranslation("capabilities");
  const set = useApiMutation({
    mutationFn: (mode: Mode) =>
      api.capabilities.setAssignment({
        body: { capability_type: kind, capability_id: id, mode, project_id: projectId },
      }),
    invalidate: [capKeys.all(tenant)],
    success: t("modeSaved"),
  });
  return (
    <OptionSelect
      className="w-36"
      label={t("modeFor", { name })}
      value={value}
      options={options.map((m) => ({ value: m, label: t(`modes.${m}`) }))}
      onChange={(m) => {
        if (m !== value) set.mutate(m as Mode);
      }}
    />
  );
}
