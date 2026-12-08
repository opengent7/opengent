import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldError, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { tenantProjectsQuery } from "~/features/tenants/api";

type ProjectScopePickerProps = {
  tenant: string;
  value: string[];
  onChange: (ids: string[]) => void;
  onValidChange?: (valid: boolean) => void;
  disabled?: boolean;
  idPrefix: string;
  label: string;
};

export function ProjectScopePicker({
  tenant,
  value,
  onChange,
  onValidChange,
  disabled,
  idPrefix,
  label,
}: ProjectScopePickerProps) {
  const { t } = useTranslation("projects");
  const projects = useQuery(tenantProjectsQuery(tenant));
  const [selected, setSelected] = useState(value.length > 0);
  const invalid = selected && value.length === 0;
  useEffect(() => {
    onValidChange?.(!invalid);
  }, [invalid, onValidChange]);
  useEffect(() => {
    return () => {
      onValidChange?.(true);
    };
  }, [onValidChange]);
  const options = (projects.data ?? []).filter(
    (p) => p.status === "active" || value.includes(p.id),
  );
  return (
    <div className="flex flex-col gap-2">
      <ToggleGroup
        variant="outline"
        size="sm"
        aria-label={label}
        disabled={disabled}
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
                disabled={disabled}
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
          {invalid ? <FieldError>{t("scope.pickOne")}</FieldError> : null}
        </div>
      ) : null}
    </div>
  );
}
