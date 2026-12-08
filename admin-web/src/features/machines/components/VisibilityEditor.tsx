import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { tenantProjectsQuery } from "~/features/tenants/api";

export type Visibility = { mode: "tenant" | "projects"; project_ids: string[] };

type VisibilityEditorProps = {
  tenant: string;
  value: Visibility;
  disabled?: boolean;
  onChange: (v: Visibility) => void;
};

export function VisibilityEditor({ tenant, value, disabled, onChange }: VisibilityEditorProps) {
  const { t } = useTranslation("machines");
  const projects = useQuery(tenantProjectsQuery(tenant));
  const active = (projects.data ?? []).filter(
    (p) => p.status === "active" || value.project_ids.includes(p.id),
  );
  return (
    <div className="flex flex-col gap-3">
      <ToggleGroup
        variant="outline"
        aria-label={t("visibility.label")}
        disabled={disabled}
        value={[value.mode]}
        onValueChange={(v) => {
          const mode = v[0] as Visibility["mode"] | undefined;
          if (mode) onChange({ ...value, mode });
        }}
      >
        <ToggleGroupItem value="tenant">{t("visibility.tenant")}</ToggleGroupItem>
        <ToggleGroupItem value="projects">{t("visibility.projects")}</ToggleGroupItem>
      </ToggleGroup>
      <FieldDescription>{t(`visibility.${value.mode}Help`)}</FieldDescription>
      {value.mode === "projects" && projects.isPending ? <Skeleton className="h-16" /> : null}
      {value.mode === "projects" && projects.isError ? <ErrorAlert error={projects.error} /> : null}
      {value.mode === "projects" && projects.isSuccess ? (
        <div className="flex max-h-48 flex-col gap-2 overflow-y-auto">
          {active.length === 0 ? (
            <FieldDescription>{t("visibility.noProjects")}</FieldDescription>
          ) : null}
          {active.map((p) => (
            <Field key={p.id} orientation="horizontal">
              <Checkbox
                id={`vis-${p.id}`}
                disabled={disabled}
                checked={value.project_ids.includes(p.id)}
                onCheckedChange={(checked) =>
                  onChange({
                    ...value,
                    project_ids: checked
                      ? [...value.project_ids, p.id]
                      : value.project_ids.filter((x) => x !== p.id),
                  })
                }
              />
              <FieldLabel htmlFor={`vis-${p.id}`} className="font-normal">
                {p.name}
              </FieldLabel>
            </Field>
          ))}
        </div>
      ) : null}
    </div>
  );
}
