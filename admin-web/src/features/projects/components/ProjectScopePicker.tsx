import { useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { FieldError } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { ProjectCheckboxList } from "~/features/projects/components/ProjectCheckboxList";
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
        <div className="flex flex-col gap-2">
          <ProjectCheckboxList
            projects={options}
            value={value}
            onChange={onChange}
            idPrefix={idPrefix}
            disabled={disabled}
            emptyText={t("scope.none")}
          />
          {invalid ? <FieldError>{t("scope.pickOne")}</FieldError> : null}
        </div>
      ) : null}
    </div>
  );
}
