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
  emptyText,
  disabled = false,
  onOpenChange,
}: SearchPickerProps) {
  const { t } = useTranslation("common");
  const [open, setOpen] = useState(false);
  const [listEl, setListEl] = useState<HTMLDivElement | null>(null);
  const listboxId = open ? listEl?.id || undefined : undefined;
  const inputPlaceholder = searchPlaceholder ?? t("search.placeholder");
  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        onOpenChange?.(next);
        if (!next && search) onSearchChange("");
      }}
    >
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
        <Command shouldFilter={false}>
          <CommandInput
            value={search}
            onValueChange={onSearchChange}
            placeholder={inputPlaceholder}
            aria-label={inputPlaceholder}
          />
          <CommandList ref={setListEl}>
            {loading && options.length > 0 ? (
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
            {options.length > 0 ? (
              <CommandGroup>
                {options.map((o) => (
                  <CommandItem
                    key={o.value}
                    value={o.value}
                    data-checked={o.value === value?.value}
                    onSelect={() => {
                      onChange(o);
                      setOpen(false);
                    }}
                  >
                    <span className="truncate">{o.label}</span>
                  </CommandItem>
                ))}
                {truncated ? (
                  <p className="px-2.5 py-1.5 text-xs text-muted-foreground">
                    {t("search.refine")}
                  </p>
                ) : null}
              </CommandGroup>
            ) : null}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
