import { flushSync } from "react-dom";
import { useRowWindow } from "~/hooks/useRowWindow";
import { SearchIcon, XIcon } from "~/components/icons";
import {
  type KeyboardEvent,
  memo,
  useDeferredValue,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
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

type ProjectCheckboxIndex = {
  haystacks?: string[];
  lastNeedle: string;
  lastVisible: readonly ProjectOption[];
};

const EMPTY_SELECTED_SET: ReadonlySet<string> = new Set();
const projectCheckboxIndexCache = new WeakMap<readonly ProjectOption[], ProjectCheckboxIndex>();
const selectedSetCache = new WeakMap<readonly string[], ReadonlySet<string>>();

function getSelectedSet(value: readonly string[]): ReadonlySet<string> {
  if (value.length === 0) return EMPTY_SELECTED_SET;
  let cached = selectedSetCache.get(value);
  if (!cached) {
    cached = new Set(value);
    selectedSetCache.set(value, cached);
  }
  return cached;
}

function getVisibleProjects(
  projects: readonly ProjectOption[],
  needle: string,
): readonly ProjectOption[] {
  if (!needle) return projects;
  let index = projectCheckboxIndexCache.get(projects);
  if (!index) {
    index = { lastNeedle: "", lastVisible: projects };
    projectCheckboxIndexCache.set(projects, index);
  }
  if (index.lastNeedle === needle) return index.lastVisible;
  let haystacks = index.haystacks;
  if (!haystacks) {
    haystacks = new Array<string>(projects.length);
    for (let i = 0; i < projects.length; i++) {
      const p = projects[i]!;
      haystacks[i] = p.slug ? `${p.name}\u0000${p.slug}`.toLowerCase() : p.name.toLowerCase();
    }
    index.haystacks = haystacks;
  }
  const matched: ProjectOption[] = [];
  for (let i = 0; i < projects.length; i++) {
    if (haystacks[i]!.includes(needle)) {
      matched.push(projects[i]!);
    }
  }
  index.lastNeedle = needle;
  index.lastVisible = matched;
  return matched;
}

const ProjectCheckboxRow = memo(function ProjectCheckboxRow({
  id,
  name,
  idPrefix,
  rowIndex,
  checked,
  disabled,
  invalid,
  onToggle,
  onRowKeyDown,
}: {
  id: string;
  name: string;
  idPrefix: string;
  rowIndex: number;
  checked: boolean;
  disabled?: boolean;
  invalid?: boolean;
  onToggle: (id: string, checked: boolean) => void;
  onRowKeyDown: (rowIndex: number, event: KeyboardEvent<HTMLElement>) => void;
}) {
  return (
    <Field orientation="horizontal" className="h-8">
      <Checkbox
        id={`${idPrefix}-${id}`}
        disabled={disabled}
        data-project-index={rowIndex}
        checked={checked}
        onKeyDown={(event) => onRowKeyDown(rowIndex, event)}
        aria-invalid={invalid || undefined}
        onCheckedChange={(c) => onToggle(id, Boolean(c))}
      />
      <FieldLabel htmlFor={`${idPrefix}-${id}`} className="min-w-0 font-normal">
        <span className="truncate">{name}</span>
      </FieldLabel>
    </Field>
  );
});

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
  const deferredQuery = useDeferredValue(query);
  const needle = deferredQuery.trim().toLowerCase();
  const visible = getVisibleProjects(projects, needle);

  const selected = getSelectedSet(value);
  const {
    range: rows,
    ref: scroller,
    scrollToRow,
  } = useRowWindow<HTMLDivElement>(visible.length, 32, 160, 20);
  const latestRef = useRef({ value, selected, onChange, visible, rows, scrollToRow });
  useLayoutEffect(() => {
    latestRef.current = { value, selected, onChange, visible, rows, scrollToRow };
  });
  const [handleToggle] = useState(() => (id: string, checked: boolean) => {
    const { value: cur, selected: curSet, onChange: emit } = latestRef.current;
    if (checked) {
      if (!curSet.has(id)) emit([...cur, id]);
    } else {
      emit(cur.filter((x) => x !== id));
    }
  });
  const [handleRowKeyDown] = useState(
    () => (current: number, event: KeyboardEvent<HTMLElement>) => {
      const { visible: curVisible, rows: curRows, scrollToRow: curScrollToRow } = latestRef.current;
      const targets: Record<string, number> = {
        ArrowDown: current + 1,
        ArrowUp: current - 1,
        Home: 0,
        End: curVisible.length - 1,
      };
      const target = targets[event.key];
      const list = scroller.current;
      if (target === undefined || !list || !curVisible[target]) return;
      event.preventDefault();
      if (target < curRows.startIndex || target >= curRows.endIndex) {
        flushSync(() => curScrollToRow(target));
      }
      list.querySelector<HTMLElement>(`[data-project-index="${target}"]`)?.focus();
    },
  );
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
            visible
              .slice(rows.startIndex, rows.endIndex)
              .map((p, index) => (
                <ProjectCheckboxRow
                  key={p.id}
                  id={p.id}
                  name={p.name}
                  idPrefix={idPrefix}
                  rowIndex={rows.startIndex + index}
                  checked={selected.has(p.id)}
                  disabled={disabled}
                  invalid={invalid}
                  onToggle={handleToggle}
                  onRowKeyDown={handleRowKeyDown}
                />
              ))
          )}
        </div>
      </div>
    </div>
  );
}
