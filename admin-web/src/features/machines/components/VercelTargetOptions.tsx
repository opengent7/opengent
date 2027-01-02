import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  vercelDefaultEndpoint,
  vercelOptions,
  type VercelOptionsInput,
  vercelOptionsValid,
} from "~/features/machines/sandboxInput";

export { vercelDefaultEndpoint, vercelOptions, type VercelOptionsInput, vercelOptionsValid };

type VercelTargetOptionsProps = {
  value: VercelOptionsInput;
  onChange: (patch: Partial<VercelOptionsInput>) => void;
  disabled?: boolean;
};

export function VercelTargetOptions({ value, onChange, disabled }: VercelTargetOptionsProps) {
  const { t } = useTranslation("machines");
  return (
    <>
      <Field>
        <FieldDescription>{t("sandbox.vercel.requirements")}</FieldDescription>
      </Field>
      <Field>
        <FieldLabel htmlFor="sandbox-team">{t("sandbox.options.team_id")}</FieldLabel>
        <Input
          id="sandbox-team"
          className="font-mono"
          placeholder="team_…"
          disabled={disabled}
          value={value.teamId}
          onChange={(e) => onChange({ teamId: e.target.value.trim() })}
        />
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="sandbox-project">{t("sandbox.options.project_id")}</FieldLabel>
          <HelpTip content={t("sandbox.options.vercelHelp")} />
        </div>
        <Input
          id="sandbox-project"
          className="font-mono"
          placeholder="prj_…"
          disabled={disabled}
          value={value.projectId}
          onChange={(e) => onChange({ projectId: e.target.value.trim() })}
        />
      </Field>
      <Field>
        <div className="flex items-center gap-1.5">
          <FieldLabel htmlFor="sandbox-platform-region">{t("sandbox.options.region")}</FieldLabel>
          <HelpTip content={t("sandbox.vercel.regionHelp")} />
        </div>
        <Input
          id="sandbox-platform-region"
          className="font-mono"
          placeholder="iad1"
          disabled={disabled}
          value={value.platformRegion}
          onChange={(e) => onChange({ platformRegion: e.target.value.trim() })}
        />
      </Field>
    </>
  );
}
