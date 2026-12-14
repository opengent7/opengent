import { SearchIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Checkbox } from "~/components/ui/checkbox";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "~/components/ui/input-group";

type ProjectOption = {
  id: string;
  name: string;
  slug?: string;
};

type ProjectCheckboxListProps = {
  projects: readonly ProjectOption[];
  value: readonly string[];
  onChange: (ids: string[]) => void;
  idPrefix: string;
  disabled?: boolean;
  invalid?: boolean;
  emptyText?: string;
};

export function ProjectCheckboxList({
  projects,
  value,
  onChange,
  idPrefix,
  disabled,
  invalid,
  emptyText,
}: ProjectCheckboxListProps) {
  const { t } = useTranslation(["projects", "common"]);
  const [query, setQuery] = useState("");
  const needle = query.trim().toLowerCase();
  const visible = needle
    ? projects.filter(
        (p) =>
          p.name.toLowerCase().includes(needle) ||
          (p.slug ? p.slug.toLowerCase().includes(needle) : false),
      )
    : projects;

  return (
    <div className="flex flex-col gap-2">
      {projects.length > 1 ? (
        <InputGroup className="h-8">
          <InputGroupInput
            placeholder={t("projects:scope.searchPlaceholder")}
            aria-label={t("projects:scope.searchPlaceholder")}
            disabled={disabled}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              // 本组件常嵌在表单弹窗内：回车只用于筛选，不能触发外层表单的隐式提交。
              if (e.key === "Enter") e.preventDefault();
            }}
          />
          <InputGroupAddon>
            <SearchIcon />
          </InputGroupAddon>
          {query ? (
            <InputGroupAddon align="inline-end">
              <InputGroupButton
                size="icon-xs"
                aria-label={t("common:actions.clear")}
                onClick={() => setQuery("")}
              >
                <XIcon />
              </InputGroupButton>
            </InputGroupAddon>
          ) : null}
        </InputGroup>
      ) : null}
      <div className="flex max-h-40 flex-col gap-2 overflow-y-auto">
        {projects.length === 0 ? (
          emptyText ? (
            <FieldDescription>{emptyText}</FieldDescription>
          ) : null
        ) : visible.length === 0 ? (
          <FieldDescription>{t("common:table.noMatch")}</FieldDescription>
        ) : (
          visible.map((p) => (
            <Field key={p.id} orientation="horizontal">
              <Checkbox
                id={`${idPrefix}-${p.id}`}
                disabled={disabled}
                checked={value.includes(p.id)}
                aria-invalid={invalid || undefined}
                onCheckedChange={(c) =>
                  onChange(c ? [...value, p.id] : value.filter((x) => x !== p.id))
                }
              />
              <FieldLabel htmlFor={`${idPrefix}-${p.id}`} className="font-normal">
                {p.name}
              </FieldLabel>
            </Field>
          ))
        )}
      </div>
    </div>
  );
}
