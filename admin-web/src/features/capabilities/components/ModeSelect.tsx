import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import type { CapabilityKind } from "~/features/capabilities/api";
import { modeKeys } from "~/features/capabilities/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { instanceCapabilityFilter } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export type Mode = "default" | "optional" | "disabled" | "inherit";

type ModeSelectProps = {
  tenant: string;
  kind: CapabilityKind;
  id: string;
  name: string;
  value: Mode;
  options: Mode[];
  projectId?: string;
};

export function ModeSelect({ tenant, kind, id, name, value, options, projectId }: ModeSelectProps) {
  const { t } = useTranslation("capabilities");
  const set = useApiMutation({
    mutationFn: (mode: Mode) =>
      api.capabilities.setAssignment({
        headers: { "X-OpenGent-Tenant": tenant },
        body: { capability_type: kind, capability_id: id, mode, project_id: projectId },
      }),
    invalidateFilters: () => [instanceCapabilityFilter(tenant)],
    invalidate: modeKeys(tenant, kind, projectId),
    success: t("modeSaved"),
  });
  return (
    <OptionSelect
      className="w-36"
      label={t("modeFor", { name })}
      value={value}
      disabled={set.isPending}
      options={options.map((m) => ({ value: m, label: t(`modes.${m}`) }))}
      onChange={(m) => {
        if (m !== value) set.mutate(m as Mode);
      }}
    />
  );
}
