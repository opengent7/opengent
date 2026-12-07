import { useTranslation } from "react-i18next";

import { HelpTip } from "~/components/HelpTip";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";

export const vercelDefaultEndpoint = "https://api.vercel.com";

const optionPattern = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$/;

export type VercelOptionsInput = {
  teamId: string;
  projectId: string;
  platformRegion: string;
};

export function vercelOptionsValid(v: VercelOptionsInput): boolean {
  return (
    optionPattern.test(v.teamId) &&
    optionPattern.test(v.projectId) &&
    (v.platformRegion === "" || optionPattern.test(v.platformRegion))
  );
}

export function vercelOptions(v: VercelOptionsInput): Record<string, string> {
  return {
    team_id: v.teamId,
    project_id: v.projectId,
    ...(v.platformRegion !== "" ? { region: v.platformRegion } : {}),
  };
}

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
