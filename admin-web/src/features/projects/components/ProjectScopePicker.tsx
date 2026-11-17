import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { tenantProjectsQuery } from "~/features/tenants/api";

type ProjectScopePickerProps = {
  tenant: string;
  /** 空数组表示全部项目。 */
  value: string[];
  onChange: (ids: string[]) => void;
  idPrefix: string;
  label: string;
};

/** "全部项目 / 指定项目"选择（规格、模型供应商、租户级密钥的可用项目）。 */
export function ProjectScopePicker({
  tenant,
  value,
  onChange,
  idPrefix,
  label,
}: ProjectScopePickerProps) {
  const { t } = useTranslation("projects");
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [selected, setSelected] = useState(value.length > 0);
  const options = (projects.data ?? []).filter(
    (p) => p.status === "active" || value.includes(p.id),
  );
  return (
    <div className="flex flex-col gap-2">
      <ToggleGroup
        variant="outline"
        size="sm"
        aria-label={label}
        value={[selected ? "selected" : "all"]}
        onValueChange={(v) => {
          const next = v[0];
          if (!next) return;
          setSelected(next === "selected");
          if (next === "all") onChange([]);
        }}
      >
        <ToggleGroupItem value="all">{t("scope.all")}</ToggleGroupItem>
        <ToggleGroupItem value="selected">{t("scope.selected")}</ToggleGroupItem>
      </ToggleGroup>
      {selected && projects.isPending ? <Skeleton className="h-16" /> : null}
      {selected && projects.isError ? <ErrorAlert error={projects.error} /> : null}
      {selected && projects.isSuccess ? (
        <div className="flex max-h-40 flex-col gap-2 overflow-y-auto">
          {options.length === 0 ? <FieldDescription>{t("scope.none")}</FieldDescription> : null}
          {options.map((p) => (
            <Field key={p.id} orientation="horizontal">
              <Checkbox
                id={`${idPrefix}-${p.id}`}
                checked={value.includes(p.id)}
                onCheckedChange={(c) =>
                  onChange(c ? [...value, p.id] : value.filter((x) => x !== p.id))
                }
              />
              <FieldLabel htmlFor={`${idPrefix}-${p.id}`} className="font-normal">
                {p.name}
              </FieldLabel>
            </Field>
          ))}
          {value.length === 0 ? <FieldDescription>{t("scope.pickOne")}</FieldDescription> : null}
        </div>
      ) : null}
    </div>
  );
}
