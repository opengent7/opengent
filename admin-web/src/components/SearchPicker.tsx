import { CheckIcon, ChevronsUpDownIcon, SearchIcon } from "~/components/icons";
import { type KeyboardEvent, type RefObject, memo, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import { cn } from "~/lib/utils";

export type SearchPickerOption = { value: string; label: string; disabled?: boolean };

const DEFAULT_MAX_VISIBLE = 60;

type IndexedSearchPickerOption = {
  option: SearchPickerOption;
  labelLower: string;
  valueLower: string;
};

export type FilteredSearchPickerResult = {
  visibleOptions: readonly SearchPickerOption[];
  total: number;
  clientTruncated: boolean;
  enabledIndices: readonly number[];
  enabledIndexByKey: ReadonlyMap<string, number>;
};

const indexedOptionsCache = new WeakMap<
  readonly SearchPickerOption[],
  IndexedSearchPickerOption[]
>();

const EMPTY_FILTER_RESULT: FilteredSearchPickerResult = {
  visibleOptions: [],
  total: 0,
  clientTruncated: false,
  enabledIndices: [],
  enabledIndexByKey: new Map(),
};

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

export function indexSearchPickerOptions(
  options: readonly SearchPickerOption[],
): readonly IndexedSearchPickerOption[] {
  const cached = indexedOptionsCache.get(options);
  if (cached && cached.length === options.length) {
    return cached;
  }
  const indexed = new Array<IndexedSearchPickerOption>(options.length);
  for (let i = 0; i < options.length; i++) {
    const option = options[i]!;
    indexed[i] = {
      option,
      labelLower: option.label.toLowerCase(),
      valueLower: option.value.toLowerCase(),
    };
  }
  indexedOptionsCache.set(options, indexed);
  return indexed;
}

export function filterSearchPickerOptions(
  open: boolean,
  options: readonly SearchPickerOption[],
  search: string,
  selectedValue: string | undefined,
  clientFilter: boolean,
  batchSize: number,
  visibleLimit: number,
): FilteredSearchPickerResult {
  if (!open) return EMPTY_FILTER_RESULT;

  const needle = clientFilter || options.length > batchSize ? search.trim().toLowerCase() : "";
  let visibleOptions: SearchPickerOption[];
  let total = 0;

  if (!needle) {
    total = options.length;
    const count = Math.min(options.length, visibleLimit);
    visibleOptions = options.slice(0, count);
    if (selectedValue !== undefined && visibleOptions.length > 0) {
      let selected: SearchPickerOption | undefined;
      let alreadyVisible = false;
      for (let i = options.length - 1; i >= 0; i--) {
        const opt = options[i]!;
        if (opt.value === selectedValue) {
          selected = opt;
          alreadyVisible = i < count;
          break;
        }
      }
      if (selected && !alreadyVisible) {
        visibleOptions.pop();
        visibleOptions.unshift(selected);
      }
    }
  } else {
    const exact: SearchPickerOption[] = [];
    const partial: SearchPickerOption[] = [];
    let selected: SearchPickerOption | undefined;
    const indexed = indexSearchPickerOptions(options);
    for (let i = 0; i < indexed.length; i++) {
      const entry = indexed[i]!;
      const optLabel = entry.labelLower;
      const optId = entry.valueLower;
      if (!optLabel.includes(needle) && !optId.includes(needle)) continue;
      const option = entry.option;
      total++;
      if (option.value === selectedValue) selected = option;
      if (optId === needle || optLabel === needle) {
        if (exact.length < visibleLimit) {
          exact.push(option);
          if (exact.length + partial.length > visibleLimit) partial.pop();
        }
      } else if (exact.length + partial.length < visibleLimit) {
        partial.push(option);
      }
    }
    if (selected && partial.length && !partial.includes(selected) && !exact.includes(selected)) {
      partial.pop();
      partial.unshift(selected);
    }
    visibleOptions = exact.concat(partial);
  }

  const enabledIndices: number[] = [];
  const enabledIndexByKey = new Map<string, number>();
  for (let i = 0; i < visibleOptions.length; i++) {
    const opt = visibleOptions[i]!;
    if (opt.disabled) continue;
    enabledIndices.push(i);
    const key = optionKey(opt);
    if (!enabledIndexByKey.has(key)) {
      enabledIndexByKey.set(key, i);
    }
  }

  return {
    visibleOptions,
    total,
    clientTruncated: total > visibleLimit,
    enabledIndices,
    enabledIndexByKey,
  };
}

type SearchPickerOptionRowProps = {
  id: string;
  option: SearchPickerOption;
  optionKeyStr: string;
  isActive: boolean;
  isChecked: boolean;
  onRegisterEl: (key: string, el: HTMLDivElement | null) => void;
  onHighlight: (key: string) => void;
  onSelect: (option: SearchPickerOption) => void;
};

function SearchPickerOptionRowImpl({
  id,
  option,
  optionKeyStr,
  isActive,
  isChecked,
  onRegisterEl,
  onHighlight,
  onSelect,
}: SearchPickerOptionRowProps) {
  return (
    <div
      id={id}
      ref={(el) => {
        onRegisterEl(optionKeyStr, el);
      }}
      role="option"
      tabIndex={-1}
      aria-selected={isActive}
      aria-disabled={option.disabled ? true : undefined}
      data-selected={isActive ? "true" : undefined}
      data-checked={isChecked ? "true" : "false"}
      data-disabled={option.disabled ? "true" : undefined}
      className={cn(
        "group/picker-item relative flex min-h-9 cursor-default items-center gap-2 rounded-md px-2.5 py-2 text-sm outline-hidden select-none",
        "data-[disabled=true]:pointer-events-none data-[disabled=true]:opacity-50",
        "data-[selected=true]:bg-muted data-[selected=true]:text-foreground",
        "data-[checked=true]:bg-primary/10 data-[checked=true]:text-foreground",
        "[&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-3.5",
      )}
      onMouseDown={(e) => e.preventDefault()}
      onPointerMove={() => {
        if (!option.disabled) onHighlight(optionKeyStr);
      }}
      onClick={() => onSelect(option)}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          onSelect(option);
        }
      }}
    >
      <span className="truncate">{option.label}</span>
      <CheckIcon className="ml-auto opacity-0 group-data-[checked=true]/picker-item:opacity-100" />
    </div>
  );
}

const SearchPickerOptionRow = memo(SearchPickerOptionRowImpl);

type SearchPickerPanelProps = {
  baseId: string;
  listboxId: string;
  label: string;
  inputRef: RefObject<HTMLInputElement | null>;
  inputPlaceholder: string;
  search: string;
  selectedValue: string | undefined;
  filtered: FilteredSearchPickerResult;
  loading: boolean;
  error: unknown;
  onRetry?: () => void;
  truncated: boolean;
  emptyText: string;
  onSearchInputChange: (query: string) => void;
  onSelectOption: (option: SearchPickerOption) => void;
  onClose: () => void;
};

function SearchPickerPanel({
  baseId,
  listboxId,
  label,
  inputRef,
  inputPlaceholder,
  search,
  selectedValue,
  filtered,
  loading,
  error,
  onRetry,
  truncated,
  emptyText,
  onSearchInputChange,
  onSelectOption,
  onClose,
}: SearchPickerPanelProps) {
  const { t } = useTranslation("common");
  const optionElsRef = useRef<Map<string, HTMLDivElement> | null>(null);
  const [activeValue, setActiveValue] = useState("");
  const { visibleOptions, total, clientTruncated, enabledIndices, enabledIndexByKey } = filtered;

  const matchedActiveIndex = activeValue ? (enabledIndexByKey.get(activeValue) ?? -1) : -1;
  const activeIndex = matchedActiveIndex !== -1 ? matchedActiveIndex : (enabledIndices[0] ?? -1);
  const activeOption = activeIndex >= 0 ? visibleOptions[activeIndex] : undefined;
  const activeOptionId = activeIndex >= 0 ? `${baseId}-option-${activeIndex}` : undefined;

  const registerOptionEl = (key: string, el: HTMLDivElement | null) => {
    let map = optionElsRef.current;
    if (!map) {
      if (!el) return;
      map = new Map();
      optionElsRef.current = map;
    }
    if (el) map.set(key, el);
    else map.delete(key);
  };

  const highlightOption = (key: string) => {
    setActiveValue((prev) => (prev === key ? prev : key));
  };

  const scrollOptionIntoView = (option: SearchPickerOption) => {
    const el = optionElsRef.current?.get(optionKey(option));
    if (el && typeof el.scrollIntoView === "function") {
      el.scrollIntoView({ block: "nearest" });
    }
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
        onSelectOption(activeOption);
      }
      return;
    }
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
    }
  };

  return (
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
            setActiveValue("");
            onSearchInputChange(query);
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
              return (
                <SearchPickerOptionRow
                  key={o.value}
                  id={`${baseId}-option-${index}`}
                  option={o}
                  optionKeyStr={key}
                  isActive={index === activeIndex}
                  isChecked={o.value === selectedValue}
                  onRegisterEl={registerOptionEl}
                  onHighlight={highlightOption}
                  onSelect={onSelectOption}
                />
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
              <p className="px-2.5 py-1.5 text-xs text-muted-foreground">{t("search.refine")}</p>
            ) : null}
          </>
        )}
      </div>
    </div>
  );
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
  const inputRef = useRef<HTMLInputElement>(null);
  const [open, setOpen] = useState(false);
  const batchSize =
    Number.isFinite(maxVisible) && maxVisible >= 1 ? Math.floor(maxVisible) : DEFAULT_MAX_VISIBLE;
  const [expanded, setExpanded] = useState({ query: search, batches: 1 });
  const batches = expanded.query === search ? expanded.batches : 1;
  const visibleLimit = batchSize * batches;
  const inputPlaceholder = searchPlaceholder ?? t("search.placeholder");
  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    onOpenChange?.(next);
    if (!next) {
      setExpanded({ query: "", batches: 1 });
      onVisibleLimitChange?.(batchSize);
      if (search) onSearchChange("");
    }
  };

  const selectedValue = value?.value;
  const filtered = filterSearchPickerOptions(
    open,
    options,
    search,
    selectedValue,
    clientFilter,
    batchSize,
    visibleLimit,
  );

  const selectOption = (option: SearchPickerOption) => {
    if (option.disabled) return;
    onChange(option);
    handleOpenChange(false);
  };

  const handleSearchInputChange = (query: string) => {
    setExpanded({ query, batches: 1 });
    onVisibleLimitChange?.(batchSize);
    onSearchChange(query);
  };

  const handleClose = () => {
    handleOpenChange(false);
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
          <SearchPickerPanel
            baseId={baseId}
            listboxId={listboxId}
            label={label}
            inputRef={inputRef}
            inputPlaceholder={inputPlaceholder}
            search={search}
            selectedValue={selectedValue}
            filtered={filtered}
            loading={loading}
            error={error}
            onRetry={onRetry}
            truncated={truncated}
            emptyText={emptyText}
            onSearchInputChange={handleSearchInputChange}
            onSelectOption={selectOption}
            onClose={handleClose}
          />
        ) : null}
        {open && filtered.clientTruncated ? (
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
