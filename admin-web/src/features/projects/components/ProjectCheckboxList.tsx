import { flushSync } from "react-dom";
import { useRowWindow } from "~/hooks/useRowWindow";
import { SearchIcon, XIcon } from "~/components/icons";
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

  const selected = new Set(value);
  const {
    range: rows,
    ref: scroller,
    scrollToRow,
  } = useRowWindow<HTMLDivElement>(visible.length, 32, 160, 20);
  const changeQuery = (next: string) => {
    scrollToRow(0);
    setQuery(next);
  };
  return (
    <div className="flex flex-col gap-2">
      {projects.length > 1 ? (
        <InputGroup className="h-8">
          <InputGroupInput
            placeholder={t("projects:scope.searchPlaceholder")}
            aria-label={t("projects:scope.searchPlaceholder")}
            disabled={disabled}
            value={query}
            onChange={(e) => changeQuery(e.target.value)}
            onKeyDown={(e) => {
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
                onClick={() => changeQuery("")}
              >
                <XIcon />
              </InputGroupButton>
            </InputGroupAddon>
          ) : null}
        </InputGroup>
      ) : null}
      <div ref={scroller} className="max-h-40 overflow-y-auto">
        <div style={{ paddingTop: rows.topSpacer, paddingBottom: rows.bottomSpacer }}>
          {projects.length === 0 ? (
            emptyText ? (
              <FieldDescription>{emptyText}</FieldDescription>
            ) : null
          ) : visible.length === 0 ? (
            <FieldDescription>{t("common:table.noMatch")}</FieldDescription>
          ) : (
            visible.slice(rows.startIndex, rows.endIndex).map((p, index) => (
              <Field key={p.id} orientation="horizontal" className="h-8">
                <Checkbox
                  id={`${idPrefix}-${p.id}`}
                  disabled={disabled}
                  data-project-index={rows.startIndex + index}
                  checked={selected.has(p.id)}
                  onKeyDown={(event) => {
                    const current = rows.startIndex + index;
                    const targets: Record<string, number> = {
                      ArrowDown: current + 1,
                      ArrowUp: current - 1,
                      Home: 0,
                      End: visible.length - 1,
                    };
                    const target = targets[event.key];
                    const list = scroller.current;
                    if (target === undefined || !list || !visible[target]) return;
                    event.preventDefault();
                    if (target < rows.startIndex || target >= rows.endIndex) {
                      flushSync(() => scrollToRow(target));
                    }
                    list.querySelector<HTMLElement>(`[data-project-index="${target}"]`)?.focus();
                  }}
                  aria-invalid={invalid || undefined}
                  onCheckedChange={(c) =>
                    onChange(c ? [...value, p.id] : value.filter((x) => x !== p.id))
                  }
                />
                <FieldLabel htmlFor={`${idPrefix}-${p.id}`} className="min-w-0 font-normal">
                  <span className="truncate">{p.name}</span>
                </FieldLabel>
              </Field>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
