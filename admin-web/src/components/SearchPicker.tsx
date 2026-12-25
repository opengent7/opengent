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

export type SearchPickerOption = { value: string; label: string };

const DEFAULT_MAX_VISIBLE = 60;

type SearchPickerProps = {
  id?: string;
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
  onOpenChange?: (open: boolean) => void;
};

export function SearchPicker({
  id,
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
  onOpenChange,
}: SearchPickerProps) {
  const { t } = useTranslation("common");
  const [open, setOpen] = useState(false);
  const [activeValue, setActiveValue] = useState("");
  const [listEl, setListEl] = useState<HTMLDivElement | null>(null);
  const listboxId = open ? listEl?.id || undefined : undefined;
  const inputPlaceholder = searchPlaceholder ?? t("search.placeholder");
  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    onOpenChange?.(next);
    if (!next) {
      setActiveValue("");
      if (search) onSearchChange("");
    }
  };

  let matchedOptions: SearchPickerOption[] = [];
  let visibleOptions: SearchPickerOption[] = [];
  let clientTruncated = false;

  if (open) {
    const needle = search.trim().toLowerCase();
    matchedOptions =
      needle && options.length > maxVisible
        ? options.filter(
            (o) => o.label.toLowerCase().includes(needle) || o.value.toLowerCase().includes(needle),
          )
        : options;

    if (matchedOptions.length > maxVisible) {
      clientTruncated = true;
      const selectedIdx = value ? matchedOptions.findIndex((o) => o.value === value.value) : -1;
      if (selectedIdx >= maxVisible) {
        visibleOptions = [matchedOptions[selectedIdx]!, ...matchedOptions.slice(0, maxVisible - 1)];
      } else {
        visibleOptions = matchedOptions.slice(0, maxVisible);
      }
    } else {
      visibleOptions = matchedOptions;
    }
  }

  const effectiveValue =
    activeValue && visibleOptions.some((o) => o.value === activeValue)
      ? activeValue
      : (visibleOptions[0]?.value ?? "");

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger
        render={
          <Button
            id={id}
            type="button"
            variant="outline"
            role="combobox"
            aria-label={value ? `${label}: ${value.label}` : label}
            aria-expanded={open}
            aria-controls={open ? listboxId : undefined}
            disabled={disabled}
            className="w-full justify-between font-normal"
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
              onValueChange={onSearchChange}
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
                      value={o.value}
                      data-checked={o.value === value?.value}
                      onSelect={() => {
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
                        total: matchedOptions.length,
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
      </PopoverContent>
    </Popover>
  );
}
