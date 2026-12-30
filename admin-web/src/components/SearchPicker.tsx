import { CheckIcon, ChevronsUpDownIcon, SearchIcon } from "~/components/icons";
import { type KeyboardEvent, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import { cn } from "~/lib/utils";

export type SearchPickerOption = { value: string; label: string; disabled?: boolean };

const DEFAULT_MAX_VISIBLE = 60;

type SearchPickerProps = {
  id?: string;
  triggerClassName?: string;
  triggerLabel?: string;
  label: string;
  placeholder: string;
  searchPlaceholder?: string;
  value: SearchPickerOption | null;
  options: SearchPickerOption[];
  search: string;
  onSearchChange: (search: string) => void;
  onChange: (option: SearchPickerOption) => void;
  loading?: boolean;
  error?: unknown;
  onRetry?: () => void;
  truncated?: boolean;
  maxVisible?: number;
  emptyText: string;
  disabled?: boolean;
  clientFilter?: boolean;
  onOpenChange?: (open: boolean) => void;
  onVisibleLimitChange?: (limit: number) => void;
};

function optionKey(option: SearchPickerOption): string {
  return `option:${option.value}`;
}

export function SearchPicker({
  id,
  triggerClassName,
  triggerLabel,
  label,
  placeholder,
  searchPlaceholder,
  value,
  options,
  search,
  onSearchChange,
  onChange,
  loading = false,
  error,
  onRetry,
  truncated = false,
  maxVisible = DEFAULT_MAX_VISIBLE,
  emptyText,
  disabled = false,
  clientFilter = false,
  onOpenChange,
  onVisibleLimitChange,
}: SearchPickerProps) {
  const { t } = useTranslation("common");
  const baseId = useId();
  const listboxId = `${baseId}-listbox`;
  const optionId = (index: number) => `${baseId}-option-${index}`;
  const inputRef = useRef<HTMLInputElement>(null);
  const optionElsRef = useRef<Map<string, HTMLDivElement>>(new Map());
  const [open, setOpen] = useState(false);
  const batchSize =
    Number.isFinite(maxVisible) && maxVisible >= 1 ? Math.floor(maxVisible) : DEFAULT_MAX_VISIBLE;
  const [expanded, setExpanded] = useState({ query: search, batches: 1 });
  const batches = expanded.query === search ? expanded.batches : 1;
  const visibleLimit = batchSize * batches;
  const [activeValue, setActiveValue] = useState("");
  const inputPlaceholder = searchPlaceholder ?? t("search.placeholder");
  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    onOpenChange?.(next);
    if (!next) {
      setExpanded({ query: "", batches: 1 });
      setActiveValue("");
      onVisibleLimitChange?.(batchSize);
      if (search) onSearchChange("");
    }
  };

  const exact: SearchPickerOption[] = [];
  const partial: SearchPickerOption[] = [];
  let selected: SearchPickerOption | undefined;
  let total = 0;
  if (open) {
    const needle = clientFilter || options.length > batchSize ? search.trim().toLowerCase() : "";
    for (const option of options) {
      const optLabel = needle ? option.label.toLowerCase() : "";
      const optId = needle ? option.value.toLowerCase() : "";
      if (needle && !optLabel.includes(needle) && !optId.includes(needle)) continue;
      total++;
      if (option.value === value?.value) selected = option;
      if (needle && (optId === needle || optLabel === needle)) {
        if (exact.length < visibleLimit) {
          exact.push(option);
          if (exact.length + partial.length > visibleLimit) partial.pop();
        }
      } else if (exact.length + partial.length < visibleLimit) {
        partial.push(option);
      }
    }
  }
  if (selected && partial.length && !partial.includes(selected) && !exact.includes(selected)) {
    partial.pop();
    partial.unshift(selected);
  }
  const visibleOptions = exact.concat(partial);
  const clientTruncated = total > visibleLimit;

  const enabledIndices: number[] = [];
  let matchedActiveIndex = -1;
  for (let i = 0; i < visibleOptions.length; i++) {
    const opt = visibleOptions[i]!;
    if (opt.disabled) continue;
    enabledIndices.push(i);
    if (matchedActiveIndex === -1 && optionKey(opt) === activeValue) {
      matchedActiveIndex = i;
    }
  }
  const activeIndex = matchedActiveIndex !== -1 ? matchedActiveIndex : (enabledIndices[0] ?? -1);
  const activeOption = activeIndex >= 0 ? visibleOptions[activeIndex] : undefined;
  const activeOptionId = activeIndex >= 0 ? optionId(activeIndex) : undefined;

  const scrollOptionIntoView = (option: SearchPickerOption) => {
    const el = optionElsRef.current.get(optionKey(option));
    if (el && typeof el.scrollIntoView === "function") {
      el.scrollIntoView({ block: "nearest" });
    }
  };

  const selectOption = (option: SearchPickerOption) => {
    if (option.disabled) return;
    onChange(option);
    handleOpenChange(false);
  };

  const moveActive = (targetIndex: number) => {
    const target = visibleOptions[targetIndex];
    if (!target || target.disabled) return;
    setActiveValue(optionKey(target));
    scrollOptionIntoView(target);
  };

  const handleInputKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      if (enabledIndices.length === 0) return;
      const curPos = enabledIndices.indexOf(activeIndex);
      const nextPos = curPos === -1 ? 0 : (curPos + 1) % enabledIndices.length;
      moveActive(enabledIndices[nextPos]!);
      return;
    }
    if (e.key === "ArrowUp") {
      e.preventDefault();
      if (enabledIndices.length === 0) return;
      const curPos = enabledIndices.indexOf(activeIndex);
      const prevPos = curPos <= 0 ? enabledIndices.length - 1 : curPos - 1;
      moveActive(enabledIndices[prevPos]!);
      return;
    }
    if (e.key === "Home") {
      e.preventDefault();
      if (enabledIndices.length === 0) return;
      moveActive(enabledIndices[0]!);
      return;
    }
    if (e.key === "End") {
      e.preventDefault();
      if (enabledIndices.length === 0) return;
      moveActive(enabledIndices[enabledIndices.length - 1]!);
      return;
    }
    if (e.key === "Enter") {
      e.preventDefault();
      if (activeOption && !activeOption.disabled) {
        selectOption(activeOption);
      }
      return;
    }
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      handleOpenChange(false);
    }
  };

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger
        render={
          <Button
            id={id}
            type="button"
            variant="outline"
            role="combobox"
            aria-label={triggerLabel ?? (value ? `${label}: ${value.label}` : label)}
            aria-expanded={open}
            aria-controls={open ? listboxId : undefined}
            disabled={disabled}
            className={triggerClassName ?? "w-full justify-between font-normal"}
          />
        }
      >
        <span className={value ? "truncate" : "truncate text-muted-foreground"}>
          {value?.label ?? placeholder}
        </span>
        <ChevronsUpDownIcon data-icon="inline-end" className="text-muted-foreground" />
      </PopoverTrigger>
      <PopoverContent
        align="start"
        initialFocus={inputRef}
        className="w-(--anchor-width) min-w-64 gap-0 p-0"
      >
        {open ? (
          <div className="flex size-full flex-col overflow-hidden rounded-xl bg-popover p-1 text-popover-foreground">
            <div className="-mx-1 -mt-1 flex h-11 items-center gap-2 border-b px-3">
              <SearchIcon
                className="size-4 shrink-0 text-muted-foreground opacity-50"
                aria-hidden="true"
              />
              <input
                ref={inputRef}
                type="text"
                autoFocus
                value={search}
                onChange={(e) => {
                  const query = e.target.value;
                  setExpanded({ query, batches: 1 });
                  setActiveValue("");
                  onVisibleLimitChange?.(batchSize);
                  onSearchChange(query);
                }}
                onKeyDown={handleInputKeyDown}
                placeholder={inputPlaceholder}
                aria-label={inputPlaceholder}
                aria-autocomplete="list"
                aria-controls={listboxId}
                aria-activedescendant={activeOptionId}
                className="w-full bg-transparent text-sm outline-hidden placeholder:text-muted-foreground disabled:cursor-not-allowed disabled:opacity-50"
              />
            </div>
            <div
              id={listboxId}
              role="listbox"
              aria-label={label}
              className="no-scrollbar max-h-72 scroll-py-1 overflow-x-hidden overflow-y-auto p-1 outline-none"
            >
              {loading && visibleOptions.length > 0 ? (
                <div className="flex items-center justify-center py-1.5 text-muted-foreground">
                  <Spinner className="size-3.5" />
                </div>
              ) : null}
              {error && !loading ? (
                <div className="p-2">
                  <ErrorAlert error={error} onRetry={onRetry} />
                </div>
              ) : visibleOptions.length === 0 ? (
                <div className="py-6 text-center text-xs/relaxed">
                  {loading ? <Spinner className="mx-auto" /> : emptyText}
                </div>
              ) : (
                <>
                  {visibleOptions.map((o, index) => {
                    const key = optionKey(o);
                    const isActive = index === activeIndex;
                    const isChecked = o.value === value?.value;
                    return (
                      <div
                        key={o.value}
                        id={optionId(index)}
                        ref={(el) => {
                          if (el) optionElsRef.current.set(key, el);
                          else optionElsRef.current.delete(key);
                        }}
                        role="option"
                        tabIndex={-1}
                        aria-selected={isActive}
                        aria-disabled={o.disabled ? true : undefined}
                        data-selected={isActive ? "true" : undefined}
                        data-checked={isChecked ? "true" : "false"}
                        data-disabled={o.disabled ? "true" : undefined}
                        className={cn(
                          "group/picker-item relative flex min-h-9 cursor-default items-center gap-2 rounded-md px-2.5 py-2 text-sm outline-hidden select-none",
                          "data-[disabled=true]:pointer-events-none data-[disabled=true]:opacity-50",
                          "data-[selected=true]:bg-muted data-[selected=true]:text-foreground",
                          "data-[checked=true]:bg-primary/10 data-[checked=true]:text-foreground",
                          "[&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-3.5",
                        )}
                        onMouseDown={(e) => e.preventDefault()}
                        onPointerMove={() => {
                          if (!o.disabled && activeValue !== key) setActiveValue(key);
                        }}
                        onClick={() => selectOption(o)}
                        onKeyDown={(e) => {
                          if (e.key === "Enter" || e.key === " ") {
                            e.preventDefault();
                            selectOption(o);
                          }
                        }}
                      >
                        <span className="truncate">{o.label}</span>
                        <CheckIcon className="ml-auto opacity-0 group-data-[checked=true]/picker-item:opacity-100" />
                      </div>
                    );
                  })}
                  {clientTruncated ? (
                    <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                      {t("search.refineCount", {
                        count: visibleOptions.length,
                        total,
                      })}
                    </p>
                  ) : truncated ? (
                    <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                      {t("search.refine")}
                    </p>
                  ) : null}
                </>
              )}
            </div>
          </div>
        ) : null}
        {open && clientTruncated ? (
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => {
              const nextBatches = batches + 1;
              setExpanded({ query: search, batches: nextBatches });
              onVisibleLimitChange?.(batchSize * nextBatches);
            }}
          >
            {t("actions.showMore")}
          </Button>
        ) : null}
      </PopoverContent>
    </Popover>
  );
}

export function SearchableSelect({
  label,
  options,
  value,
  onChange,
  placeholder,
  disabled,
  className,
  onOpenChange,
  loading,
}: {
  label: string;
  options: SearchPickerOption[];
  value?: string;
  onChange: (value: string) => void;
  placeholder?: string;
  disabled?: boolean;
  className: string;
  onOpenChange?: (open: boolean) => void;
  loading?: boolean;
}) {
  const { t } = useTranslation("common");
  const [search, setSearch] = useState("");
  const selected =
    value === undefined || (value === "" && placeholder !== undefined)
      ? null
      : (options.find((o) => o.value === value) ?? { value, label: value });
  return (
    <SearchPicker
      label={label}
      triggerLabel={label}
      triggerClassName={`${className} justify-between font-normal`}
      options={options}
      value={selected}
      searchPlaceholder={t("search.placeholderGeneric")}
      placeholder={placeholder ?? ""}
      disabled={disabled}
      clientFilter
      loading={loading}
      onOpenChange={onOpenChange}
      emptyText={t("table.noMatch")}
      search={search}
      onSearchChange={setSearch}
      onChange={(option) => onChange(option.value)}
    />
  );
}
