import { ChevronsUpDownIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "~/components/ui/command";
import { Popover, PopoverContent, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";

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
  const [open, setOpen] = useState(false);
  const batchSize =
    Number.isFinite(maxVisible) && maxVisible >= 1 ? Math.floor(maxVisible) : DEFAULT_MAX_VISIBLE;
  const [expanded, setExpanded] = useState({ query: search, batches: 1 });
  const batches = expanded.query === search ? expanded.batches : 1;
  const visibleLimit = batchSize * batches;
  const [activeValue, setActiveValue] = useState("");
  const [listEl, setListEl] = useState<HTMLDivElement | null>(null);
  const listboxId = open ? listEl?.id || undefined : undefined;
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
      const label = needle ? option.label.toLowerCase() : "";
      const id = needle ? option.value.toLowerCase() : "";
      if (needle && !label.includes(needle) && !id.includes(needle)) continue;
      total++;
      if (option.value === value?.value) selected = option;
      if (needle && (id === needle || label === needle)) {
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
  const commandValue = (option: SearchPickerOption) => `option:${option.value}`;
  const activeOption =
    visibleOptions.find((o) => !o.disabled && commandValue(o) === activeValue) ??
    visibleOptions.find((o) => !o.disabled);
  const effectiveValue = activeOption ? commandValue(activeOption) : "";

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
      <PopoverContent align="start" className="w-(--anchor-width) min-w-64 gap-0 p-0">
        {open ? (
          <Command shouldFilter={false} value={effectiveValue} onValueChange={setActiveValue}>
            <CommandInput
              value={search}
              onValueChange={(query) => {
                setExpanded({ query, batches: 1 });
                setActiveValue("");
                onVisibleLimitChange?.(batchSize);
                onSearchChange(query);
              }}
              placeholder={inputPlaceholder}
              aria-label={inputPlaceholder}
            />
            <CommandList ref={setListEl}>
              {loading && visibleOptions.length > 0 ? (
                <div className="flex items-center justify-center py-1.5 text-muted-foreground">
                  <Spinner className="size-3.5" />
                </div>
              ) : null}
              {error && !loading ? (
                <div className="p-2">
                  <ErrorAlert error={error} onRetry={onRetry} />
                </div>
              ) : (
                <CommandEmpty>{loading ? <Spinner className="mx-auto" /> : emptyText}</CommandEmpty>
              )}
              {visibleOptions.length > 0 ? (
                <CommandGroup>
                  {visibleOptions.map((o) => (
                    <CommandItem
                      key={o.value}
                      disabled={o.disabled}
                      value={commandValue(o)}
                      data-checked={o.value === value?.value}
                      onSelect={() => {
                        if (o.disabled) return;
                        onChange(o);
                        handleOpenChange(false);
                      }}
                    >
                      <span className="truncate">{o.label}</span>
                    </CommandItem>
                  ))}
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
                </CommandGroup>
              ) : null}
            </CommandList>
          </Command>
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
